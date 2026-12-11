package stationtask

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

type slotControlEvidence struct {
	IssuedAt float64                   `json:"issued_at"`
	Baseline []flashTarget             `json:"baseline"`
	Reader   string                    `json:"reader,omitempty"`
	USB      *controlDownloadCandidate `json:"usb,omitempty"`
}

func (e slotControlEvidence) valid() bool {
	return e.IssuedAt > 0 && e.Baseline != nil && len(e.Baseline) <= maxFlashObservations &&
		(e.Reader == "" && e.USB == nil || taskReceiptID.MatchString(e.Reader)) &&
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
	return control, validateControlDownloadHolds(ctx, tx, id, "", control.Connection, *binding)
}

func prepareSlotEEPROM(ctx context.Context, tx *sql.Tx, req flashPrepareRequest) error {
	parent, err := readIssuedSlotControl(ctx, tx, req.ParentTaskID)
	if err != nil {
		return err
	}
	proof := parent.Binding.SlotEvidence
	if proof.Reader != "" || parent.ClientID != req.ClientID || req.RequestID != "identify-usb-"+parent.ID {
		return controlDownloadStale
	}
	if err := parent.Binding.SlotControl.validateTarget(ctx, tx, parent.Connection, parent.ID); err != nil {
		return err
	}
	baseline := controlDownloadBinding{Ports: []string{}, Baseline: proof.Baseline, IssuedAt: proof.IssuedAt}
	row, _, err := matchingDownloadTarget(ctx, tx, baseline, true)
	if err != nil {
		return err
	}
	if row == nil || row.ID != req.TargetID || row.Generation != req.Generation || row.Serial != nil && *row.Serial != "" {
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
	proof := parent.Binding.SlotEvidence
	if proof.Reader != d.Attempt || proof.USB != nil || !validRegistrySerial(serial) {
		return controlDownloadIdentity
	}
	if err := permitKnownDownloadBoard(ctx, tx, serial, d.Target); err != nil {
		return err
	}
	var link slotUARTObservation
	if json.Unmarshal(evidence, &link) != nil || link.Connection != parent.Connection || link.Serial != serial {
		return controlDownloadIdentity
	}
	finalGeneration, fingerprint := d.attachment()
	device, digest, err := flashEEPROMSelector(string(link.Device))
	if err != nil || digest != fingerprint || device.Endpoint != d.Endpoint {
		return controlDownloadStale
	}
	proof.USB = &controlDownloadCandidate{TargetID: d.Target, Generation: finalGeneration, Endpoint: d.Endpoint,
		Fingerprint: fingerprint, RequireUART: true}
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
	if serial != req.Serial {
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
		OR EXISTS(SELECT 1 FROM board_input_owners WHERE serial=? AND state!='released')
		OR EXISTS(SELECT 1 FROM flash_resource_holds WHERE resource=? AND task_id<>?)
		OR EXISTS(SELECT 1 FROM tasks t WHERE t.id<>? AND t.state IN ('queued','running')
			AND (EXISTS(SELECT 1 FROM task_board_targets b WHERE b.task_id=t.id AND b.serial=?)
				OR EXISTS(SELECT 1 FROM task_targets x WHERE x.task_id=t.id AND x.serial=?)))`,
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
	// Carry diagnosis from the running task result into the final receipt so
	// it survives bindSlotControl overwriting the result row.
	if diag := parent.Result["diagnosis"]; diag != nil {
		if _, ok := decodeWiringDiagnosis(diag); ok {
			finalResult["diagnosis"] = json.RawMessage(diag)
		}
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
