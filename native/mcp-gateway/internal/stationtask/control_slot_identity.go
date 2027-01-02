package stationtask

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
)

type slotControlEvidence struct {
	IssuedAt float64                   `json:"issued_at"`
	Baseline []flashTarget             `json:"baseline"`
	Reader   string                    `json:"reader,omitempty"`
	USB      *controlDownloadCandidate `json:"usb,omitempty"`
	// UART is the connection that uniquely echoed the link nonce of a task
	// admitted without a preselected UART (bind-uart).
	UART string `json:"uart_connection_id,omitempty"`
}

func (e slotControlEvidence) valid() bool {
	return e.IssuedAt > 0 && e.Baseline != nil && len(e.Baseline) <= maxFlashObservations &&
		(e.Reader == "" && e.USB == nil || taskReceiptID.MatchString(e.Reader)) &&
		(e.UART == "" || e.Reader != "" && taskReceiptID.MatchString(e.UART)) &&
		(e.USB == nil || taskReceiptID.MatchString(e.USB.TargetID) && taskReceiptID.MatchString(e.USB.Generation) &&
			validFlashPrepareEndpoint(e.USB.Endpoint) && desktopDigest.MatchString(e.USB.Fingerprint))
}

func saveSlotControlEvidence(ctx context.Context, tx *sql.Tx, id string, evidence *slotControlEvidence) error {
	if evidence == nil || !evidence.valid() {
		return controlDownloadStale
	}
	encoded, err := json.Marshal(evidence)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE flash_details SET document=json_set(document,'$.slot_evidence',json(?)) WHERE task_id=?",
		string(encoded), id)
	return err
}

type pendingSlotControl struct {
	ID, ClientID, Connection string
	Binding                  boardTaskBinding
	Result                   map[string]json.RawMessage
}

func readIssuedSlotControl(ctx context.Context, tx *sql.Tx, id string) (pendingSlotControl, error) {
	control := pendingSlotControl{ID: id}
	var document string
	var result sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT t.client_id,x.connection_id,d.document,t.result FROM tasks t
		JOIN `+boardSingleTarget+` JOIN flash_details d ON d.task_id=t.id
		WHERE t.kind=? AND t.id=? AND x.serial='' AND t.actor='web' AND t.state='running' AND t.cancel_requested=0`,
		controlDownloadKind, id).Scan(&control.ClientID, &control.Connection, &document, &result)
	if errors.Is(err, sql.ErrNoRows) {
		return control, controlDownloadStale
	}
	if err != nil {
		return control, err
	}
	binding := &control.Binding
	if !taskReceiptID.MatchString(control.Connection) || json.Unmarshal([]byte(document), binding) != nil ||
		!binding.valid("", controlDownloadKind) || binding.SlotControl == nil || binding.SlotEvidence == nil ||
		!binding.Issued || binding.ControlCleanupFailed {
		return control, controlDownloadStale
	}
	control.Result, err = readJournalResult(result)
	if err != nil {
		return control, err
	}
	if journalOutcome(control.Result) != "acknowledged" {
		return control, controlDownloadStale
	}
	if err := validateControlDownloadHolds(ctx, tx, id, "", control.Connection, *binding); err != nil {
		return control, err
	}
	// Without a preselected UART the task's connection_id is only an
	// admission key. Once bind-uart recorded the echoing UART, every later
	// check compares with that UART.
	if binding.SlotEvidence.UART != "" {
		control.Connection = binding.SlotEvidence.UART
	}
	return control, nil
}

var slotUARTLockRequired = &QueueFailure{409,
	"slot identification without a preselected UART requires the exclusive USB enumeration lock"}

// requireExclusiveSlotEnumeration checks that the task still holds the
// exclusive station USB enumeration lock. Without it another reset could
// produce the echo, so the task may not skip the preselected UART.
func requireExclusiveSlotEnumeration(ctx context.Context, tx *sql.Tx, taskID string) error {
	if err := ensureUSBEnumeration(ctx, tx); err != nil {
		return err
	}
	var mode string
	err := tx.QueryRowContext(ctx, "SELECT mode FROM station_usb_enumeration WHERE task_id=?", taskID).Scan(&mode)
	if errors.Is(err, sql.ErrNoRows) || err == nil && mode != usbEnumerationExclusive {
		return slotUARTLockRequired
	}
	return err
}

// bindSlotUART records the one UART that echoed the loader's link nonce for
// a slot task admitted without a preselected UART. It runs after the child
// EEPROM reader was admitted and before it finishes. The task must still
// hold the exclusive station USB enumeration lock, so no other reset or
// identification on this station could have produced the echo. The UART
// reservation of the admission key moves to the echoing UART; the number of
// holds stays the same.
func bindSlotUART(ctx context.Context, tx *sql.Tx, req controlDownloadRequest) error {
	parent, err := readIssuedSlotControl(ctx, tx, req.TaskID)
	if err != nil {
		return err
	}
	slot, proof := parent.Binding.SlotControl, parent.Binding.SlotEvidence
	if !slot.AnyUART || proof.UART != "" || proof.Reader == "" || proof.USB != nil || req.Actor != "web" ||
		!taskReceiptID.MatchString(req.Connection) || req.Connection == parent.Connection {
		return controlDownloadStale
	}
	if err := requireExclusiveSlotEnumeration(ctx, tx, parent.ID); err != nil {
		return err
	}
	if slot.Verify {
		// A verification only accepts the bound board's own UART.
		var owner string
		err := tx.QueryRowContext(ctx, "SELECT serial FROM connection_identities WHERE connection_id=?", req.Connection).
			Scan(&owner)
		if errors.Is(err, sql.ErrNoRows) || err == nil && owner != slot.PriorSerial {
			return controlDownloadIdentity
		}
		if err != nil {
			return err
		}
	} else if err := validateUnboundUART(ctx, tx, req.Connection, parent.ID); err != nil {
		return err
	}
	var held bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM flash_resource_holds WHERE resource=? AND task_id<>?)",
		"control-uart:"+req.Connection, parent.ID).Scan(&held); err != nil {
		return err
	}
	if held {
		return &QueueFailure{423, "pending UART is reserved for slot identification"}
	}
	moved, err := tx.ExecContext(ctx, `UPDATE flash_resource_holds SET resource=? WHERE task_id=? AND resource=? AND state='active'`,
		"control-uart:"+req.Connection, parent.ID, "control-uart:"+parent.Connection)
	if err != nil {
		return err
	}
	if count, err := moved.RowsAffected(); err != nil || count != 1 {
		if err != nil {
			return err
		}
		return controlDownloadHeld
	}
	// The task target follows the reservation. A registry that does not know
	// slot_evidence.uart_connection_id (v1.19.184 after a rollback) derives
	// the task's holds from task_targets, so its recovery still finds and
	// releases control-uart on the echoing UART.
	retargeted, err := tx.ExecContext(ctx, "UPDATE task_targets SET connection_id=? WHERE task_id=? AND connection_id=?",
		req.Connection, parent.ID, parent.Connection)
	if err != nil {
		return err
	}
	if count, err := retargeted.RowsAffected(); err != nil || count != 1 {
		if err != nil {
			return err
		}
		return controlDownloadStale
	}
	proof.UART = req.Connection
	return saveSlotControlEvidence(ctx, tx, parent.ID, proof)
}

func prepareSlotEEPROM(ctx context.Context, tx *sql.Tx, req flashPrepareRequest) error {
	parent, err := readIssuedSlotControl(ctx, tx, req.ParentTaskID)
	if err != nil {
		return err
	}
	proof := parent.Binding.SlotEvidence
	if proof.Reader != "" || proof.UART != "" || parent.ClientID != req.ClientID || req.RequestID != "identify-usb-"+parent.ID {
		return controlDownloadStale
	}
	if err := parent.Binding.SlotControl.validateTarget(ctx, tx, parent.Connection, parent.ID); err != nil {
		return err
	}
	baseline := controlDownloadBinding{Ports: []string{}, Baseline: proof.Baseline, IssuedAt: proof.IssuedAt}
	row, _, err := matchingDownloadTarget(ctx, tx, baseline, true, "")
	if err != nil {
		return err
	}
	// A verified board's USB target may keep the serial of its last read.
	known := ""
	if slot := parent.Binding.SlotControl; slot.Verify || slot.Provider == "esphome-board" {
		known = parent.Binding.SlotControl.PriorSerial
	}
	if row == nil || row.ID != req.TargetID || row.Generation != req.Generation ||
		row.Serial != nil && *row.Serial != "" && *row.Serial != known {
		return controlDownloadStale
	}
	proof.Reader = req.TaskID
	if err := saveSlotControlEvidence(ctx, tx, parent.ID, proof); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE tasks SET result=json_set(result,'$.identity_task_id',?) WHERE id=?", req.TaskID, parent.ID)
	return err
}

type slotUARTObservation struct {
	Connection string          `json:"connection_id"`
	Serial     string          `json:"serial"`
	Device     json.RawMessage `json:"device"`
}

func finishSlotEEPROM(ctx context.Context, tx *sql.Tx, d flashEEPROMBinding, evidence json.RawMessage, serial string) error {
	parent, err := readIssuedSlotControl(ctx, tx, d.Parent)
	if err != nil {
		return err
	}
	proof, slot := parent.Binding.SlotEvidence, parent.Binding.SlotControl
	if proof.Reader != d.Attempt || proof.USB != nil || !validRegistrySerial(serial) ||
		slot.AnyUART && !slot.Verify && proof.UART == "" {
		// An identification without a preselected UART must have recorded
		// its echoing UART first.
		return controlDownloadIdentity
	}
	if err := permitKnownDownloadBoard(ctx, tx, serial, d.Target); err != nil {
		return err
	}
	// Only a verification may finish without any UART echo; the bound
	// board's own serial read over USB then has to verify it, which
	// verifySlotControl checks. A read of another serial still finishes
	// here so the collector can report the mismatch.
	requireUART := !slot.Verify || proof.UART != ""
	connection := ""
	if requireUART {
		connection = parent.Connection
	}
	var link slotUARTObservation
	if json.Unmarshal(evidence, &link) != nil || link.Connection != connection || link.Serial != serial {
		return controlDownloadIdentity
	}
	finalGeneration, fingerprint := d.attachment()
	device, digest, err := flashEEPROMSelector(string(link.Device))
	if err != nil || digest != fingerprint || device.Endpoint != d.Endpoint {
		return controlDownloadStale
	}
	proof.USB = &controlDownloadCandidate{TargetID: d.Target, Generation: finalGeneration, Endpoint: d.Endpoint,
		Fingerprint: fingerprint, RequireUART: requireUART}
	result, err := tx.ExecContext(ctx, "UPDATE flash_resource_holds SET task_id=? WHERE task_id=? AND state='active'", parent.ID, d.Attempt)
	if err != nil {
		return err
	}
	if count, err := result.RowsAffected(); err != nil || count != int64(len(d.resources())) {
		if err != nil {
			return err
		}
		return controlDownloadHeld
	}
	return saveSlotControlEvidence(ctx, tx, parent.ID, proof)
}

func bindSlotControl(ctx context.Context, tx *sql.Tx, req boardIdentityRequest, now float64) (*boardRegistryRecord, error) {
	parent, err := readIssuedSlotControl(ctx, tx, req.SlotTaskID)
	if err != nil {
		return nil, err
	}
	proof := parent.Binding.SlotEvidence
	if parent.Binding.SlotControl.Verify {
		// A verification never binds; it ends with slot-verified.
		return nil, controlDownloadStale
	}
	if proof.USB == nil || req.ConnectionID == nil || *req.ConnectionID != parent.Connection {
		return nil, controlDownloadIdentity
	}
	d, state, _, err := readFlashEEPROM(ctx, tx, proof.Reader, "web")
	if err != nil {
		return nil, err
	}
	if d.Parent != parent.ID || state != "completed" || d.Target != proof.USB.TargetID || !d.Cleanup {
		return nil, controlDownloadStale
	}
	var serial string
	err = tx.QueryRowContext(ctx, "SELECT json_extract(result,'$.serial') FROM tasks WHERE id=?", proof.Reader).Scan(&serial)
	if err != nil {
		return nil, err
	}
	slot := parent.Binding.SlotControl
	if serial != req.Serial || slot.Provider == "esphome-board" && slot.PriorSerial != "" && serial != slot.PriorSerial {
		return nil, controlDownloadIdentity
	}
	target, _, endpoint, digest, err := readFlashEEPROMTarget(ctx, tx, d.Target)
	if err != nil {
		return nil, err
	}
	if !target.Present || target.Generation != proof.USB.Generation || endpoint != proof.USB.Endpoint ||
		digest != proof.USB.Fingerprint || target.Serial != nil && *target.Serial != "" && *target.Serial != serial {
		return nil, controlDownloadStale
	}
	if err := permitKnownDownloadBoard(ctx, tx, serial, target.ID); err != nil {
		return nil, err
	}
	var busy bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM connection_identities WHERE connection_id=?)
		OR EXISTS(SELECT 1 FROM `+executionOwners+` WHERE serial=? AND state!='released')
		OR EXISTS(SELECT 1 FROM flash_resource_holds WHERE resource=? AND task_id<>?)
		OR EXISTS(SELECT 1 FROM tasks t WHERE t.id<>? AND t.state IN ('queued','running')
			AND (EXISTS(SELECT 1 FROM task_board_targets b WHERE b.task_id=t.id AND b.serial=?)
				OR EXISTS(SELECT 1 FROM task_targets x WHERE x.task_id=t.id AND x.serial=? AND `+boardTaskTarget+`)))`,
		parent.Connection, serial, "board:"+serial, parent.ID, parent.ID, serial, serial).Scan(&busy)
	if err != nil {
		return nil, err
	}
	if busy {
		return nil, controlDownloadHeld
	}
	board, err := upsertBoardIdentity(ctx, tx, req, now)
	if err != nil {
		return nil, err
	}
	var receipt controlReceipt
	if json.Unmarshal(parent.Result["control"], &receipt) != nil || !receipt.Acknowledged ||
		!parent.Binding.SlotControl.matchesReceipt(receipt) {
		return nil, controlDownloadStale
	}
	receipt.Observation = "usb-identity-verified"
	finalResult := map[string]any{
		"_task_outcome": "observed", "cleanup_confirmed": true,
		"serial": serial, "key": board.Label, "control_result": "acknowledged", "control": receipt,
		"flash_usb":        endpoint,
		"identity_task_id": proof.Reader,
		"flash_target":     controlDownloadTarget{Serial: serial, TargetID: target.ID, Generation: target.Generation},
	}
	carrySlotDiagnosis(parent, finalResult)
	if parent.Binding.SlotControl.Provider == "" {
		// The collector saves the Home Assistant slot right after this
		// transaction and records the outcome with slot-binding. Until
		// then the receipt says the slot is not saved yet.
		finalResult["slot_binding"] = map[string]string{"state": slotBindingPending}
	}
	result, err := json.Marshal(finalResult)
	if err != nil {
		return nil, err
	}
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{`UPDATE flash_targets SET serial=?,document=json_set(document,'$.uart_link',
			json_object('state','linked','serial',?,'connection_id',?,'by_path',?,'seen',?)) WHERE id=?`,
			[]any{serial, serial, parent.Connection, req.Path, now, target.ID}},
		{"INSERT INTO task_flash_targets VALUES(?,?,?)", []any{parent.ID, target.ID, target.Generation}},
		{"INSERT INTO task_board_targets VALUES(?,?)", []any{parent.ID, serial}},
		{`INSERT INTO events(serial,ts,actor,action,detail) VALUES(?,?,'web','identified-usb-link',?)`,
			[]any{serial, now, req.Path}},
		{`UPDATE tasks SET state='completed',updated=?,error='',
			progress=json_set(progress,'$.phase','board-usb-identity-verified','$.done',1,'$.total',1),
			result=? WHERE id=?`, []any{now, string(result), parent.ID}},
	} {
		if _, err := tx.ExecContext(ctx, statement.query, statement.args...); err != nil {
			return nil, err
		}
	}
	return board, finishBoardHolds(ctx, tx, parent.ID, now, true)
}

// carrySlotDiagnosis keeps the diagnosis of the running task in the final
// receipt that overwrites the result row. Without a preselected UART the
// receipt also names the UART that echoed (bind-uart).
func carrySlotDiagnosis(parent pendingSlotControl, finalResult map[string]any) {
	if proof := parent.Binding.SlotEvidence; proof != nil && proof.UART != "" {
		finalResult["uart_connection_id"] = proof.UART
	}
	if diag := parent.Result["diagnosis"]; diag != nil {
		if _, ok := decodeWiringDiagnosis(diag); ok {
			finalResult["diagnosis"] = json.RawMessage(diag)
		}
	}
}

// verifySlotControl completes a slot verification. The controller reset the
// board of a saved slot, the USB reader read the bound board's own serial,
// and either that board's own UART echoed (uart-echo) or no UART echoed
// (usb-serial). No identity, connection or slot changes: the slot-verified
// event is written, and the task completes and releases its holds and its
// enumeration lock in the same transaction.
func verifySlotControl(ctx context.Context, tx *sql.Tx, req boardIdentityRequest, now float64) error {
	parent, err := readIssuedSlotControl(ctx, tx, req.SlotTaskID)
	if err != nil {
		return err
	}
	slot, proof := parent.Binding.SlotControl, parent.Binding.SlotEvidence
	if !slot.Verify || proof.USB == nil || req.Serial != slot.PriorSerial {
		return controlDownloadIdentity
	}
	verifiedBy := "usb-serial"
	if proof.UART != "" {
		verifiedBy = "uart-echo"
		if req.ConnectionID == nil || *req.ConnectionID != proof.UART {
			return controlDownloadIdentity
		}
		if err := boardValidateTarget(ctx, tx, slot.PriorSerial, proof.UART); err != nil {
			return err
		}
	} else if req.ConnectionID != nil {
		return controlDownloadIdentity
	}
	d, state, _, err := readFlashEEPROM(ctx, tx, proof.Reader, "web")
	if err != nil {
		return err
	}
	if d.Parent != parent.ID || state != "completed" || d.Target != proof.USB.TargetID || !d.Cleanup {
		return controlDownloadStale
	}
	var serial string
	if err := tx.QueryRowContext(ctx, "SELECT json_extract(result,'$.serial') FROM tasks WHERE id=?", proof.Reader).
		Scan(&serial); err != nil {
		return err
	}
	if serial != slot.PriorSerial {
		return controlDownloadIdentity
	}
	target, _, endpoint, digest, err := readFlashEEPROMTarget(ctx, tx, d.Target)
	if err != nil {
		return err
	}
	if !target.Present || target.Generation != proof.USB.Generation || endpoint != proof.USB.Endpoint ||
		digest != proof.USB.Fingerprint || target.Serial != nil && *target.Serial != "" && *target.Serial != serial {
		return controlDownloadStale
	}
	if err := permitKnownDownloadBoard(ctx, tx, serial, target.ID); err != nil {
		return err
	}
	var label string
	err = tx.QueryRowContext(ctx, "SELECT coalesce(label,'') FROM boards WHERE serial=?", serial).Scan(&label)
	if errors.Is(err, sql.ErrNoRows) {
		return controlDownloadIdentity
	}
	if err != nil {
		return err
	}
	var receipt controlReceipt
	if json.Unmarshal(parent.Result["control"], &receipt) != nil || !receipt.Acknowledged || !slot.matchesReceipt(receipt) {
		return controlDownloadStale
	}
	receipt.Observation = "usb-identity-verified"
	finalResult := map[string]any{
		"_task_outcome": "observed", "cleanup_confirmed": true,
		"serial": serial, "key": label, "control_result": "acknowledged", "control": receipt,
		"flash_usb": endpoint, "identity_task_id": proof.Reader, "verified_by": verifiedBy,
		"flash_target": controlDownloadTarget{Serial: serial, TargetID: target.ID, Generation: target.Generation},
	}
	carrySlotDiagnosis(parent, finalResult)
	result, err := json.Marshal(finalResult)
	if err != nil {
		return err
	}
	detail := []rune(req.Path)
	if len(detail) > 2048 {
		detail = detail[:2048]
	}
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{"UPDATE flash_targets SET serial=? WHERE id=?", []any{serial, target.ID}},
		{"INSERT INTO task_flash_targets VALUES(?,?,?)", []any{parent.ID, target.ID, target.Generation}},
		{"INSERT INTO task_board_targets VALUES(?,?)", []any{parent.ID, serial}},
		{`INSERT INTO events(serial,ts,actor,action,detail) VALUES(?,?,'web','slot-verified',?)`,
			[]any{serial, now, string(detail)}},
		{`UPDATE tasks SET state='completed',updated=?,error='',
			progress=json_set(progress,'$.phase','board-usb-identity-verified','$.done',1,'$.total',1),
			result=? WHERE id=?`, []any{now, string(result), parent.ID}},
	} {
		if _, err := tx.ExecContext(ctx, statement.query, statement.args...); err != nil {
			return err
		}
	}
	return finishBoardHolds(ctx, tx, parent.ID, now, true)
}

const slotBindingPending = "pending-save"

// slotBindingRecord is the collector's report of the automatic slot save
// after an identification. It never changes the identity binding.
type slotBindingRecord struct {
	State    string `json:"state"`
	Reason   string `json:"reason,omitempty"`
	Revision string `json:"revision,omitempty"`
	Message  string `json:"message,omitempty"`
}

var slotBindingReasons = []string{"revision-conflict", "wiring-changed", "board-busy", "bound-elsewhere",
	"token-not-saved", "legacy-slot", "rejected", "unavailable"}

func (r slotBindingRecord) valid() bool {
	if !wiringText(r.Message, 200) {
		return false
	}
	switch r.State {
	case "saved":
		return r.Reason == "" && (r.Revision == "" || desktopDigest.MatchString(r.Revision))
	case "identity-bound-slot-unsaved":
		return r.Revision == "" && slices.Contains(slotBindingReasons, r.Reason)
	}
	return false
}

// recordSlotBinding replaces the pending-save marker of a completed slot
// identification exactly once.
func recordSlotBinding(ctx context.Context, tx *sql.Tx, req controlDownloadRequest) error {
	var record slotBindingRecord
	decoder := json.NewDecoder(bytes.NewReader(req.Observation))
	decoder.DisallowUnknownFields()
	if len(req.Observation) > 1024 || decoder.Decode(&record) != nil || decoder.More() || !record.valid() ||
		req.Actor != "web" || !validRegistrySerial(req.Serial) {
		return controlDownloadInvalid
	}
	var document string
	var pending bool
	err := tx.QueryRowContext(ctx, `SELECT d.document,
		coalesce(json_extract(t.result,'$.serial')=? AND json_extract(t.result,'$.slot_binding.state')=?,0)
		FROM tasks t JOIN flash_details d ON d.task_id=t.id
		WHERE t.id=? AND t.kind=? AND t.actor='web' AND t.state='completed'`,
		req.Serial, slotBindingPending, req.TaskID, controlDownloadKind).Scan(&document, &pending)
	if errors.Is(err, sql.ErrNoRows) {
		return controlDownloadStale
	}
	if err != nil {
		return err
	}
	var binding boardTaskBinding
	if json.Unmarshal([]byte(document), &binding) != nil || binding.SlotControl == nil ||
		binding.SlotControl.Provider != "" || binding.SlotControl.Verify || !pending {
		return controlDownloadStale
	}
	encoded, err := json.Marshal(record)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE tasks SET result=json_set(result,'$.slot_binding',json(?)),updated=? WHERE id=?",
		string(encoded), desktopJournalTime(), req.TaskID)
	return err
}
