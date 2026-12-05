package stationtask

import (
	"context"
	"database/sql"
	"strings"
	"unicode"
)

// slotControlAdmission identifies a controller slot and the previous board,
// if any. The pending UART generation is the task's connection_id. It is
// deliberately not treated as an enrolled board.
type slotControlAdmission struct {
	SlotDigest  string `json:"slot_digest"`
	PriorSerial string `json:"prior_serial"`
	Controller  string `json:"controller"`
	SlotNumber  int    `json:"slot_number"`
	Provider    string `json:"provider,omitempty"`
}

type slotControlConflict struct {
	*QueueFailure
	TaskID string
}

func (e *slotControlConflict) Unwrap() error { return e.QueueFailure }

const slotUSBObservationStopped = "slot-usb-observation-stopped"

func (slot slotControlAdmission) valid() bool {
	if slot.Provider != "" {
		return slot.Provider == "esphome-board" && desktopDigest.MatchString(slot.SlotDigest) &&
			slot.PriorSerial == "" && controlIdentifier.MatchString(slot.Controller) &&
			slot.SlotNumber >= 0 && slot.SlotNumber <= 3
	}
	return desktopDigest.MatchString(slot.SlotDigest) &&
		(slot.PriorSerial == "" || validRegistrySerial(slot.PriorSerial)) &&
		slot.Controller != "" && len(slot.Controller) <= 2048 && !strings.ContainsFunc(slot.Controller, unicode.IsControl) &&
		slot.SlotNumber >= 0 && slot.SlotNumber <= 4
}

func (slot slotControlAdmission) resources(connection string) []string {
	resources := []string{"control-uart:" + connection, "control-slot:" + slot.SlotDigest}
	if slot.PriorSerial != "" {
		resources = append(resources, "board:"+slot.PriorSerial)
	}
	return resources
}

func (slot slotControlAdmission) matchesReceipt(receipt controlReceipt) bool {
	if slot.Provider != "" {
		return receipt.Provider == slot.Provider && receipt.Controller == slot.Controller &&
			receipt.Slot != nil && *receipt.Slot == slot.SlotNumber &&
			(receipt.Transport == "serial" || receipt.Transport == "" && !receipt.Acknowledged) &&
			(!receipt.Acknowledged || receipt.SerialWritten)
	}
	return receipt.Provider == "home-assistant" && receipt.Controller == slot.Controller &&
		receipt.Slot != nil && *receipt.Slot == slot.SlotNumber
}

// A child reader can only start after its ID is journaled on the parent.
// A registered reader needs its own terminal cleanup before the slot is reusable.
func stoppedSlotIdentification(ctx context.Context, tx *sql.Tx, id string, proof *slotControlEvidence) (bool, error) {
	if proof == nil || !proof.valid() {
		return false, nil
	}
	var stopped bool
	if proof.Reader == "" {
		err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tasks WHERE id=?
			AND json_extract(progress,'$.phase')=?)`, id, slotUSBObservationStopped).Scan(&stopped)
		return stopped, err
	}
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tasks t JOIN flash_details d ON d.task_id=t.id
		WHERE t.id=? AND t.kind=? AND t.state IN ('completed','failed','cancelled')
		AND json_extract(d.document,'$.parent_task_id')=? AND json_extract(d.document,'$.operation')=?
		AND json_type(d.document,'$.cleanup_confirmed')='true' AND json_type(t.result,'$.cleanup_confirmed')='true'
		AND NOT EXISTS(SELECT 1 FROM flash_resource_holds h WHERE h.task_id=t.id))`,
		proof.Reader, flashProbeKind, id, flashEEPROMRead).Scan(&stopped)
	return stopped, err
}

func validateUnboundUART(ctx context.Context, tx *sql.Tx, connection, taskID string) error {
	changed := &QueueFailure{409, "pending UART or previous slot identity changed"}
	if !taskReceiptID.MatchString(connection) {
		return changed
	}
	var bound bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM connection_identities WHERE connection_id=?)
		OR EXISTS(SELECT 1 FROM events WHERE action='serial-attachment-retired' AND detail=?)`, connection, connection).
		Scan(&bound)
	if err != nil {
		return err
	}
	if bound {
		return changed
	}
	var busy bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM task_targets x JOIN tasks t ON t.id=x.task_id
		WHERE x.connection_id=? AND t.id<>? AND t.state IN ('queued','running'))`, connection, taskID).Scan(&busy)
	if err != nil {
		return err
	}
	if busy {
		return &QueueFailure{423, "pending UART already has an active task"}
	}
	return nil
}

func (slot slotControlAdmission) validateTarget(ctx context.Context, tx *sql.Tx, connection, taskID string) error {
	if err := validateUnboundUART(ctx, tx, connection, taskID); err != nil {
		return err
	}
	if slot.PriorSerial == "" {
		return nil
	}
	var known, leased bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM boards WHERE serial=?
		AND NOT EXISTS(SELECT 1 FROM identity_conflicts WHERE serial=?)),
		EXISTS(SELECT 1 FROM board_input_owners WHERE serial=? AND state!='released')`,
		slot.PriorSerial, slot.PriorSerial, slot.PriorSerial).Scan(&known, &leased)
	if err != nil {
		return err
	}
	if !known {
		return &QueueFailure{409, "pending UART or previous slot identity changed"}
	}
	if leased {
		return &QueueFailure{423, "previous board still has an execution lease"}
	}
	if taskID == "" {
		return boardLeaseIdle(ctx, tx, slot.PriorSerial)
	}
	return checkBoardHoldsExcept(ctx, tx, slot.PriorSerial, taskID, connection)
}

// Reads are allowed for observers. A writer to this UART must be the
// running task that reserved this exact pending attachment.
func checkPendingSlotUART(ctx context.Context, tx *sql.Tx, connection, taskID, uartPath string) error {
	if connection == "" {
		return nil
	}
	pathResource := ""
	if uartPath != "" {
		pathResource = (uartIdentifyAttachment{Path: uartPath}).pathResource()
	}
	var held bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM flash_resource_holds h
		WHERE (h.resource=? OR h.resource=? AND EXISTS(
			SELECT 1 FROM tasks owner WHERE owner.id=h.task_id AND
				(owner.kind=? OR owner.kind=? AND EXISTS(SELECT 1 FROM flash_details d
					WHERE d.task_id=owner.id AND json_type(d.document,'$.identify_attachment.boot_marker')='text'))))
		AND NOT (h.task_id=? AND h.state='active' AND EXISTS(
			SELECT 1 FROM tasks t JOIN flash_details d ON d.task_id=t.id
			WHERE t.id=h.task_id AND t.state='running' AND
			((t.kind=? AND json_type(d.document,'$.slot_control')='object') OR
			 (t.kind IN (?,?) AND json_type(d.document,'$.identify_attachment')='object' AND
				(json_type(d.document,'$.identify_attachment.boot_marker') IS NULL OR
					((?='' OR json_extract(d.document,'$.identify_attachment.path')=?) AND
						EXISTS(SELECT 1 FROM task_targets x WHERE x.task_id=t.id AND x.connection_id=?)))) OR
			 (t.kind=? AND json_type(d.document,'$.serial_rescue')='object' AND
				(?='' OR json_extract(d.document,'$.serial_rescue.path')=?) AND
				EXISTS(SELECT 1 FROM task_targets x WHERE x.task_id=t.id AND x.connection_id=?)))
		)))`, "control-uart:"+connection, pathResource, serialRescueKind, uartIdentifyKind, taskID, controlDownloadKind,
		uartIdentifyKind, sshOpenTask, uartPath, uartPath, connection, serialRescueKind, uartPath, uartPath, connection).Scan(&held)
	if err != nil {
		return err
	}
	if held {
		return &QueueFailure{423, "pending UART is reserved for slot identification"}
	}
	return nil
}
