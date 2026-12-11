package stationtask

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
)

// Pair-only slot identification.
//
// A community executor cannot read the board EEPROM, so the slot task proves
// only that the controller reset one board, that exactly one new USB download
// target appeared and that exactly one UART echoed the link nonce on it. The
// record keeps the slot digest, the interface path and the echoing UART on the
// current flash target generation. It creates no board identity: the serial
// is learned later through a serial-login identification, which closes the
// pairing and saves the slot.

// slotPairEntities is the Home Assistant entity pair the slot was scanned
// with. The later serial-login save needs it while the slot is still empty.
type slotPairEntities struct {
	Reset         string `json:"reset"`
	EnterDownload string `json:"enter-download"`
}

type slotPairEvidence struct {
	TargetID   string            `json:"target_id"`
	Generation string            `json:"target_generation"`
	Selector   string            `json:"selector"`
	Endpoint   string            `json:"endpoint"`
	Evidence   json.RawMessage   `json:"evidence"`
	Origin     string            `json:"origin,omitempty"`
	SlotKey    string            `json:"slot_key,omitempty"`
	SlotName   string            `json:"name,omitempty"`
	SlotArea   string            `json:"area,omitempty"`
	Entities   *slotPairEntities `json:"entities,omitempty"`
}

func (p slotPairEvidence) valid() bool {
	if !taskReceiptID.MatchString(p.TargetID) || !taskReceiptID.MatchString(p.Generation) ||
		len(p.Selector) == 0 || len(p.Selector) > 2048 || !validFlashPrepareEndpoint(p.Endpoint) ||
		len(p.Evidence) == 0 || len(p.Evidence) > maxWiringEvidenceBytes ||
		!wiringText(p.Origin, 500) || !wiringText(p.SlotKey, 256) || !wiringText(p.SlotName, 256) ||
		!wiringText(p.SlotArea, 256) {
		return false
	}
	if p.Entities == nil {
		return p.Origin == "" && p.SlotKey == "" && p.SlotName == "" && p.SlotArea == ""
	}
	return p.Origin != "" && p.SlotKey != "" &&
		wiringText(p.Entities.Reset, maxWiringPathBytes) && wiringText(p.Entities.EnterDownload, maxWiringPathBytes) &&
		(p.Entities.Reset != "" || p.Entities.EnterDownload != "")
}

// slotPairingReply is the pending paired-slot record. The collector resolves
// the origin and key once more before it saves the slot, so a later wiring
// change cannot move the pairing to another slot.
type slotPairingReply struct {
	SlotDigest string            `json:"slot_digest"`
	Origin     string            `json:"origin,omitempty"`
	SlotKey    string            `json:"key,omitempty"`
	Controller string            `json:"controller,omitempty"`
	SlotNumber int               `json:"slot_number"`
	ByPath     string            `json:"by_path"`
	Name       string            `json:"name,omitempty"`
	Area       string            `json:"area,omitempty"`
	Entities   *slotPairEntities `json:"entities,omitempty"`
}

func pairSlotControl(ctx context.Context, tx *sql.Tx, req boardIdentityRequest, now float64) (*slotPairingReply, error) {
	parent, err := readIssuedSlotControl(ctx, tx, req.SlotTaskID)
	if err != nil {
		return nil, err
	}
	slot, proof, pair := parent.Binding.SlotControl, parent.Binding.SlotEvidence, req.Pair
	if slot == nil || proof == nil || pair == nil || slot.Verify || proof.Reader != "" || proof.USB != nil ||
		req.ConnectionID == nil {
		return nil, controlDownloadStale
	}
	echo := *req.ConnectionID
	if echo == "" {
		return nil, controlDownloadIdentity
	}
	if slot.AnyUART {
		// The admission key is not a UART. Only the exclusive station USB
		// enumeration lock proves no other reset could have produced the echo.
		if echo == parent.Connection {
			return nil, controlDownloadIdentity
		}
		if err := requireExclusiveSlotEnumeration(ctx, tx, parent.ID); err != nil {
			return nil, err
		}
		if err := validateUnboundUART(ctx, tx, echo, parent.ID); err != nil {
			return nil, err
		}
		if err := moveSlotUARTHold(ctx, tx, parent.ID, parent.Connection, echo); err != nil {
			return nil, err
		}
		proof.UART = echo
	} else if echo != parent.Connection {
		return nil, controlDownloadIdentity
	}

	// The evidence is the collector's; the owner only accepts the exact
	// pair-only chain that ends in a pending serial.
	evidence, err := decodeWiringEvidence(pair.Evidence)
	if err != nil {
		return nil, controlDownloadInvalid
	}
	diagnosis, err := classifyWiringDiagnosis(evidence)
	if err != nil || diagnosis.Code != "pair-only-pending-serial" || diagnosis.Mode != wiringDiagnosisModePairOnly ||
		diagnosis.TargetID != pair.TargetID || diagnosis.TargetGeneration != pair.Generation ||
		diagnosis.USBPath != pair.Endpoint {
		return nil, controlDownloadIdentity
	}

	row, _, endpoint, digest, err := readFlashEEPROMTarget(ctx, tx, pair.TargetID)
	if err != nil {
		if errors.Is(err, flashEEPROMStale) {
			return nil, controlDownloadStale
		}
		return nil, err
	}
	if !row.Present || row.Generation != pair.Generation || endpoint != pair.Endpoint ||
		row.Serial != nil && *row.Serial != "" ||
		proof.IssuedAt <= 0 || row.Seen < proof.IssuedAt ||
		slices.Contains(proof.Baseline, flashTarget{TargetID: row.ID, Generation: row.Generation}) {
		// A re-enumerated target has a new generation and no baseline match.
		return nil, controlDownloadStale
	}
	fingerprint, err := flashExecuteFingerprint(pair.Selector)
	if err != nil || fingerprint != digest {
		return nil, controlDownloadStale
	}
	if err := flashEndpointAvailable(ctx, tx, endpoint, parent.ID); err != nil {
		return nil, err
	}
	var busy bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM connection_identities WHERE connection_id=?)
		OR EXISTS(SELECT 1 FROM flash_resource_holds WHERE resource=? AND task_id<>?)
		OR EXISTS(SELECT 1 FROM tasks t WHERE t.id<>? AND t.state IN ('queued','running')
			AND (EXISTS(SELECT 1 FROM task_targets x WHERE x.task_id=t.id AND x.connection_id=?)
				OR EXISTS(SELECT 1 FROM task_flash_targets x WHERE x.task_id=t.id AND x.target_id=?)))`,
		echo, "flash-target:"+row.ID, parent.ID, parent.ID, echo, row.ID).Scan(&busy)
	if err != nil {
		return nil, err
	}
	if busy {
		return nil, controlDownloadHeld
	}
	var receipt controlReceipt
	if json.Unmarshal(parent.Result["control"], &receipt) != nil || !receipt.Acknowledged ||
		!slot.matchesReceipt(receipt) {
		return nil, controlDownloadStale
	}

	// One console carries one current pairing. Moving the cable to another
	// board leaves the old target present, so its paired record must be
	// cleared; otherwise a later serial-login identification sees two records
	// for the same console and refuses to bind.
	if _, err := tx.ExecContext(ctx, `UPDATE flash_targets SET document=json_remove(document,'$.uart_link')
		WHERE id<>? AND present=1 AND json_extract(document,'$.uart_link.state')='paired'
		AND (json_extract(document,'$.uart_link.connection_id')=?
			OR (?<>'' AND json_extract(document,'$.uart_link.by_path')=?))`,
		row.ID, echo, req.Path, req.Path); err != nil {
		return nil, err
	}
	link := map[string]any{"state": "paired", "connection_id": echo, "by_path": req.Path, "seen": now,
		"target_generation": row.Generation,
		"slot_digest":       slot.SlotDigest, "controller": slot.Controller, "slot_number": slot.SlotNumber}
	if pair.Entities != nil {
		addPairingSlot(link, pair)
	}
	encodedLink, err := json.Marshal(link)
	if err != nil {
		return nil, err
	}
	paired := map[string]any{"connection_id": echo, "by_path": req.Path, "usb_endpoint": endpoint,
		"target_id": row.ID, "target_generation": row.Generation, "slot_digest": slot.SlotDigest}
	finalResult := map[string]any{
		"_task_outcome": "observed", "cleanup_confirmed": true, "serial": "", "flash_usb": endpoint,
		"paired": paired, "control_result": "acknowledged", "control": receipt,
		"diagnosis": diagnosis, "identity_status": "pending",
		"message": "已配对串口和 USB，板号待定：请登录串口识别板号",
	}
	if slot.AnyUART {
		finalResult["uart_connection_id"] = echo
	}
	result, err := json.Marshal(finalResult)
	if err != nil {
		return nil, err
	}
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{`UPDATE flash_targets SET document=json_set(document,'$.uart_link',json(?)),seen=? WHERE id=? AND generation=?`,
			[]any{string(encodedLink), now, row.ID, row.Generation}},
		{`UPDATE tasks SET state='completed',updated=?,error='',
			progress=json_set(progress,'$.phase','wiring-paired-pending-serial','$.done',1,'$.total',1),
			result=? WHERE id=?`, []any{now, string(result), parent.ID}},
	} {
		if _, err := tx.ExecContext(ctx, statement.query, statement.args...); err != nil {
			return nil, err
		}
	}
	if err := finishBoardHolds(ctx, tx, parent.ID, now, true); err != nil {
		return nil, err
	}
	return &slotPairingReply{SlotDigest: slot.SlotDigest, Controller: slot.Controller,
		SlotNumber: slot.SlotNumber, ByPath: req.Path, Origin: pair.Origin, SlotKey: pair.SlotKey,
		Name: pair.SlotName, Area: pair.SlotArea, Entities: pair.Entities}, nil
}

// moveSlotUARTHold moves a slot task's UART reservation from the admission
// key to the echoing UART. bind-uart does the same before an EEPROM read; a
// pair-only task has no reader, so it records the move itself.
func moveSlotUARTHold(ctx context.Context, tx *sql.Tx, taskID, admissionKey, echo string) error {
	var held bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM flash_resource_holds
		WHERE resource=? AND task_id<>?)`, "control-uart:"+echo, taskID).Scan(&held); err != nil {
		return err
	}
	if held {
		return &QueueFailure{423, "pending UART is reserved for slot identification"}
	}
	moved, err := tx.ExecContext(ctx, `UPDATE flash_resource_holds SET resource=?
		WHERE task_id=? AND resource=? AND state='active'`,
		"control-uart:"+echo, taskID, "control-uart:"+admissionKey)
	if err != nil {
		return err
	}
	if count, err := moved.RowsAffected(); err != nil || count != 1 {
		if err != nil {
			return err
		}
		return controlDownloadHeld
	}
	retargeted, err := tx.ExecContext(ctx, `UPDATE task_targets SET connection_id=?
		WHERE task_id=? AND connection_id=?`, echo, taskID, admissionKey)
	if err != nil {
		return err
	}
	if count, err := retargeted.RowsAffected(); err != nil || count != 1 {
		if err != nil {
			return err
		}
		return controlDownloadStale
	}
	return nil
}

// addPairingSlot adds the slot details a later serial-login save needs.
// They are only written when the collector scanned the slot and sent them.
func addPairingSlot(link map[string]any, pair *slotPairEvidence) {
	link["origin"] = pair.Origin
	link["slot_key"] = pair.SlotKey
	link["name"] = pair.SlotName
	link["area"] = pair.SlotArea
	link["entities"] = pair.Entities
}
