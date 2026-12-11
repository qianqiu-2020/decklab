package stationtask

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

const flashCalibrationMarker = "native-usb-calibration-v1"

var flashCalibrationInvalid = &QueueFailure{400, "invalid USB calibration request or receipt"}
var flashCalibrationStale = &QueueFailure{409, "USB calibration task or attachment changed"}

type flashCalibrationOptions struct {
	Storage      string `json:"system_storage"`
	MeasureWrite bool   `json:"measure_write"`
	Forget       bool   `json:"forget"`
}

type flashCalibrationBinding struct {
	flashPreviewBinding
	flashCalibrationOptions
	Calibration   string              `json:"native_calibration"`
	Operation     string              `json:"operation"`
	Write         string              `json:"write_result"`
	Measuring     bool                `json:"calibration_issued"`
	Workspace     string              `json:"workspace,omitempty"`
	Configuration json.RawMessage     `json:"configuration,omitempty"`
	Recovered     *flashProbeRecovery `json:"recovery_confirmation,omitempty"`
}

func (b flashCalibrationBinding) valid(id string) bool {
	return b.Calibration == flashCalibrationMarker && b.Operation == "calibrate" && b.Chip == "k3" &&
		b.Storage != "active" && flashStreamStorage.MatchString(b.Storage) &&
		(!b.Measuring || !b.Forget && b.Issued && (!b.BootROM || b.ObservedLoader)) &&
		validFlashPreviewWorkspace(b.Workspace) && b.flashPreviewBinding.valid(id)
}

func validFlashCalibrationQueueRow(id, document string) bool {
	var b flashCalibrationBinding
	return json.Unmarshal([]byte(document), &b) == nil && b.valid(id)
}

func (b flashCalibrationBinding) resources() []string {
	return b.holds().resources()
}

func calibrationAttachment(req flashPrepareRequest) flashPreviewRequest {
	return flashPreviewRequest{Actor: req.Actor, Serial: req.Serial, TargetID: req.TargetID, Generation: req.Generation,
		Proof: req.Proof, Selector: req.Selector, Observation: req.Observation}
}

func findFlashCalibration(ctx context.Context, tx *sql.Tx, req flashPrepareRequest) (*string, error) {
	if !requestIDPattern.MatchString(req.RequestID) || !desktopDigest.MatchString(req.InputDigest) {
		return nil, flashCalibrationInvalid
	}
	var id, digest, kind, operation string
	err := tx.QueryRowContext(ctx, `SELECT r.task_id,r.input_digest,t.kind,
		coalesce(json_extract(d.document,'$.operation'),'') FROM flash_requests r JOIN tasks t ON r.task_id=t.id
		LEFT JOIN flash_details d ON d.task_id=t.id WHERE r.actor=? AND r.request_id=?`,
		req.Actor, req.RequestID).Scan(&id, &digest, &kind, &operation)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if digest != req.InputDigest || kind != flashPrepareKind || operation != "calibrate" {
		return nil, boardRequestConflict()
	}
	return &id, nil
}

func acceptFlashCalibration(ctx context.Context, tx *sql.Tx, req flashPrepareRequest, now float64) (flashPrepareReply, error) {
	original, err := findFlashCalibration(ctx, tx, req)
	if err != nil {
		return flashPrepareReply{}, err
	}
	replayed := original != nil
	if replayed {
		return flashPrepareReply{TaskID: original, Replayed: &replayed}, nil
	}
	if len(req.ClientID) > 80 || req.ClientID != "" && !desktopToken.MatchString(req.ClientID) {
		return flashPrepareReply{}, flashCalibrationInvalid
	}
	b := flashCalibrationBinding{Calibration: flashCalibrationMarker, Operation: "calibrate", Write: "not-started"}
	if !mergeFlashExecuteFields(req.Details, make(map[string]json.RawMessage), "system_storage measure_write forget") ||
		json.Unmarshal(req.Details, &b.flashCalibrationOptions) != nil {
		return flashPrepareReply{}, flashCalibrationInvalid
	}
	probe := flashProbeRequest{Actor: req.Actor, ClientID: req.ClientID, Serial: req.Serial, TargetID: req.TargetID,
		Generation: req.Generation, Proof: req.Proof}
	row, endpoint, err := probeSelectedTarget(ctx, tx, probe)
	if err != nil {
		return flashPrepareReply{}, err
	}
	var target flashPreviewTarget
	if json.Unmarshal(row.Document, &target) != nil || target.Profile.Chip != "k3" ||
		target.Profile.ID != "auto-spacemit-gpt-v1" || !target.bootROM() && (target.Mode != "loader" || !target.ready()) {
		return flashPrepareReply{}, flashCalibrationStale
	}
	fingerprint, err := flashExecuteFingerprint(string(target.Device))
	if err != nil {
		return flashPrepareReply{}, err
	}
	selector, err := flashExecuteFingerprint(req.Selector)
	if err != nil || selector != fingerprint {
		return flashPrepareReply{}, flashCalibrationStale
	}
	b.flashPreviewBinding = flashPreviewBinding{Marker: flashPreviewMarker, Attempt: req.TaskID, Serial: req.Serial,
		TargetID: req.TargetID, Generation: req.Generation, Endpoint: endpoint, Fingerprint: fingerprint,
		Revision: req.BindingRevision, Chip: "k3", BootROM: target.bootROM(), AdmittedAt: now,
		UARTLink: target.UARTLink, Cleanup: true}
	if !b.valid(req.TaskID) {
		return flashPrepareReply{}, flashCalibrationInvalid
	}
	if err := permitProbeBoard(ctx, tx, probe, now); err != nil {
		return flashPrepareReply{}, err
	}
	if err := boardLeaseIdle(ctx, tx, req.Serial); err != nil {
		return flashPrepareReply{}, err
	}
	if err := flashEndpointAvailable(ctx, tx, endpoint, req.TaskID); err != nil {
		return flashPrepareReply{}, err
	}
	resources := b.resources()
	for _, resource := range resources {
		var busy bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM flash_resource_holds WHERE resource=?)", resource).Scan(&busy); err != nil {
			return flashPrepareReply{}, err
		}
		if busy {
			return flashPrepareReply{}, flashProbeHeld
		}
	}
	raw, err := json.Marshal(b)
	if err != nil {
		return flashPrepareReply{}, err
	}
	if err := reserveFlashAttempt(ctx, tx, req, resources, "calibrating", string(raw), now); err != nil {
		return flashPrepareReply{}, err
	}
	// A BootROM target needs a temporary RAM loader, which re-enumerates USB
	// exactly like the preview and workspace loaders do. A loader target does
	// not re-enumerate, so it takes no hold.
	if target.bootROM() {
		if err := claimUSBEnumeration(ctx, tx, req.TaskID, "", false, now); err != nil {
			return flashPrepareReply{}, err
		}
	}
	return flashPrepareReply{TaskID: &req.TaskID, Replayed: &replayed}, nil
}

func readFlashCalibration(ctx context.Context, tx *sql.Tx, id string) (b flashCalibrationBinding, state, client string, cancelled bool, err error) {
	var raw string
	var attached bool
	err = tx.QueryRowContext(ctx, `SELECT d.document,t.state,t.client_id,t.cancel_requested,
		EXISTS(SELECT 1 FROM task_flash_targets WHERE task_id=t.id AND
			target_id=json_extract(d.document,'$.target_id') AND generation=json_extract(d.document,'$.target_generation')) AND
		EXISTS(SELECT 1 FROM task_board_targets WHERE task_id=t.id AND serial=json_extract(d.document,'$.request_serial'))
		FROM tasks t JOIN flash_details d ON d.task_id=t.id WHERE t.id=? AND t.kind='flash' AND t.actor='web'`, id).
		Scan(&raw, &state, &client, &cancelled, &attached)
	if errors.Is(err, sql.ErrNoRows) {
		err = &QueueFailure{404, "task not found"}
	}
	if err == nil && (!attached || json.Unmarshal([]byte(raw), &b) != nil || !b.valid(id)) {
		err = flashCalibrationStale
	}
	return
}

func saveFlashCalibration(ctx context.Context, tx *sql.Tx, b flashCalibrationBinding) error {
	raw, err := json.Marshal(b)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE flash_details SET document=? WHERE task_id=?", string(raw), b.Attempt)
	return err
}

func issueFlashMeasurement(ctx context.Context, tx *sql.Tx, req flashPrepareRequest, b flashCalibrationBinding,
	client string, now float64) error {
	if b.Forget || !b.Issued || b.Measuring || b.BootROM && !b.ObservedLoader {
		return flashCalibrationStale
	}
	if err := checkFlashPreviewAttachment(ctx, tx, calibrationAttachment(req), b.flashPreviewBinding, client, now); err != nil {
		return err
	}
	if !b.BootROM {
		var target flashPreviewTarget
		if json.Unmarshal(req.Observation, &target) != nil || !target.ready() || target.Mode != "loader" ||
			target.Profile.ID != "auto-spacemit-gpt-v1" || target.Profile.Chip != "k3" ||
			target.Identity.Serial != b.Serial || target.Identity.EEPROM != b.Serial {
			return flashCalibrationStale
		}
		fingerprint, err := flashExecuteFingerprint(string(target.Device))
		if err != nil || fingerprint != b.Fingerprint {
			return flashCalibrationStale
		}
	}
	b.Measuring = true
	if b.MeasureWrite {
		b.Write = "running"
	}
	if err := saveFlashCalibration(ctx, tx, b); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE tasks SET result=json_set(result,'$._task_outcome','issued','$.write_result',?),updated=? WHERE id=?`,
		b.Write, now, b.Attempt)
	return err
}

func (b flashCalibrationBinding) validConfiguration(raw json.RawMessage) bool {
	if string(raw) == "null" {
		return b.Forget
	}
	var configuration struct {
		Chip   string `json:"chip_family"`
		Serial string `json:"board_serial"`
		Disk   string `json:"system_disk"`
		Scope  string `json:"scope"`
		Tuning struct {
			Codec    string  `json:"codec"`
			USBBPS   float64 `json:"usb_bps"`
			WriteBPS float64 `json:"write_bps"`
		} `json:"tuning"`
		Prediction struct {
			WriteMeasured *bool `json:"write_measured"`
		} `json:"predicted"`
	}
	if json.Unmarshal(raw, &configuration) != nil || configuration.Chip != "k3" ||
		configuration.Tuning.Codec != "gzip" && configuration.Tuning.Codec != "raw" || configuration.Tuning.USBBPS <= 0 {
		return false
	}
	if b.Forget {
		return configuration.Scope == "chip"
	}
	return configuration.Scope == "port" && configuration.Serial == b.Serial &&
		configuration.Disk != "auto" && configuration.Disk != "active" && flashStreamStorage.MatchString(configuration.Disk) &&
		(b.Storage == "auto" || configuration.Disk == b.Storage) &&
		configuration.Prediction.WriteMeasured != nil && *configuration.Prediction.WriteMeasured == b.MeasureWrite &&
		(!b.MeasureWrite || configuration.Tuning.WriteBPS > 0)
}

func finishFlashCalibration(ctx context.Context, tx *sql.Tx, req flashPrepareRequest, b flashCalibrationBinding, state string,
	client string, now float64) error {
	outcome := "not-issued"
	verify := "not-requested"
	if b.Issued {
		outcome = "unknown"
	}
	if state == "completed" {
		var receipt struct {
			OK            bool            `json:"ok"`
			Configuration json.RawMessage `json:"configuration"`
		}
		if !b.Issued || !req.Cleanup || !safeFlashExecuteValue(req.Result) || json.Unmarshal(req.Result, &receipt) != nil ||
			!b.validConfiguration(receipt.Configuration) || !b.Forget && (!b.Measuring || !receipt.OK) {
			return flashCalibrationInvalid
		}
		if err := checkFlashPreviewAttachment(ctx, tx, calibrationAttachment(req), b.flashPreviewBinding, client, now); err != nil {
			return err
		}
		b.Configuration, outcome = receipt.Configuration, "observed"
		if b.Measuring && b.MeasureWrite {
			b.Write, verify = "completed", "verified"
		}
	} else if b.Measuring && b.MeasureWrite {
		b.Write, verify = "partial-or-unknown", "not-completed"
		req.Cleanup = false
	}
	b.Cleanup, b.Recovery = req.Cleanup, !req.Cleanup
	if err := saveFlashCalibration(ctx, tx, b); err != nil {
		return err
	}
	generation, _, _ := b.selected()
	result := map[string]any{"_task_outcome": outcome, "write_result": b.Write,
		"verify_result": verify, "target_generation": generation}
	if len(b.Configuration) != 0 {
		result["configuration"] = b.Configuration
	}
	data, err := json.Marshal(result)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE tasks SET state=?,updated=?,result=?,error=? WHERE id=?",
		state, now, string(data), req.Error, b.Attempt); err != nil {
		return err
	}
	return finishBoardHolds(ctx, tx, b.Attempt, now, req.Cleanup)
}

func recoverFlashCalibration(ctx context.Context, tx *sql.Tx, req flashPrepareRequest, b flashCalibrationBinding, state string, now float64) error {
	reason := strings.TrimSpace(req.Reason)
	if !req.Stopped || req.WorkerActive || req.Attempt != b.Attempt || req.TargetID != b.TargetID ||
		!terminalForRecovery(state) || req.Generation != "" && req.Generation != b.Generation && req.Generation != b.FinalGeneration ||
		reason == "" || len(reason) > 2048 || strings.ContainsFunc(reason, func(r rune) bool { return r < 32 || r >= 127 && r <= 159 }) {
		return flashCalibrationStale
	}
	if b.Recovered != nil && b.Cleanup && !b.Recovery {
		return nil
	}
	if !b.Recovery || b.Cleanup {
		return flashCalibrationStale
	}
	if err := requireFlashTaskHolds(ctx, tx, b.Attempt, "recovery", b.resources(), flashProbeHeld); err != nil {
		return err
	}
	b.Cleanup, b.Recovery = true, false
	b.Recovered = &flashProbeRecovery{Attempt: b.Attempt, Reason: reason, Actor: req.Actor, At: now, Stopped: true}
	if err := saveFlashCalibration(ctx, tx, b); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE tasks SET updated=? WHERE id=?", now, b.Attempt); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO events(serial,ts,actor,action,detail) VALUES(?,?,?,'flash-recovery-confirmed',?)",
		b.Serial, now, req.Actor, b.Attempt+": "+reason); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "DELETE FROM flash_resource_holds WHERE task_id=? AND state='recovery'", b.Attempt)
	return err
}

func restartFlashCalibration(ctx context.Context, tx *sql.Tx, id string, now float64) error {
	b, state, client, _, err := readFlashCalibration(ctx, tx, id)
	if err != nil {
		return err
	}
	if state != "running" {
		return flashCalibrationStale
	}
	if err := requireFlashTaskHolds(ctx, tx, id, "active", b.resources(), flashProbeHeld); err != nil {
		return err
	}
	return finishFlashCalibration(ctx, tx, flashPrepareRequest{Cleanup: !b.Issued, Error: interruptedReason},
		b, "interrupted", client, now)
}

func flashCalibrationJournal(ctx context.Context, db *sql.Conn, req flashPrepareRequest) (flashPrepareReply, error) {
	if req.Actor != "web" {
		return flashPrepareReply{}, &QueueFailure{403, "USB calibration requires the web owner"}
	}
	if req.Action != "calibrate-match" && !taskReceiptID.MatchString(req.TaskID) ||
		len(req.Error) > 2048 || len(req.Selector) > 2048 || len(req.Event) > 8192 || len(req.Observation) > 64<<10 ||
		len(req.Details) > 4096 || len(req.Result) > 16<<10 || !validFlashPreviewWorkspace(req.Workspace) {
		return flashPrepareReply{}, flashCalibrationInvalid
	}
	return boardTransaction(ctx, db, func(tx *sql.Tx) (flashPrepareReply, error) {
		now := desktopJournalTime()
		switch req.Action {
		case "calibrate-match":
			id, err := findFlashCalibration(ctx, tx, req)
			return flashPrepareReply{TaskID: id}, err
		case "calibrate-accept":
			return acceptFlashCalibration(ctx, tx, req, now)
		}
		b, state, client, cancelled, err := readFlashCalibration(ctx, tx, req.TaskID)
		if err != nil {
			return flashPrepareReply{}, err
		}
		changed := true
		reply := flashPrepareReply{Changed: &changed}
		if req.Action == "calibrate-recover" {
			reply.Workspace = b.Workspace
			return reply, recoverFlashCalibration(ctx, tx, req, b, state, now)
		}
		if state != "running" {
			return flashPrepareReply{}, flashCalibrationStale
		}
		if err := requireFlashTaskHolds(ctx, tx, b.Attempt, "active", b.resources(), flashProbeHeld); err != nil {
			return flashPrepareReply{}, err
		}
		if cancelled && req.Action != "calibrate-finish" && req.Action != "calibrate-workspace" {
			return flashPrepareReply{}, &QueueFailure{409, "task cancelled"}
		}
		switch req.Action {
		case "calibrate-check", "calibrate-issue":
			if err := checkFlashPreviewAttachment(ctx, tx, calibrationAttachment(req), b.flashPreviewBinding, client, now); err != nil {
				return flashPrepareReply{}, err
			}
			if req.Action == "calibrate-check" {
				return reply, nil
			}
			if b.Issued {
				return flashPrepareReply{}, flashCalibrationStale
			}
			b.Issued, b.Cleanup = true, false
			return reply, saveFlashCalibration(ctx, tx, b)
		case "calibrate-workspace":
			if !b.BootROM || !b.Issued || b.Forget || b.Measuring || req.Workspace == "" || b.Workspace != "" && b.Workspace != req.Workspace {
				return flashPrepareReply{}, flashCalibrationStale
			}
			b.Workspace = req.Workspace
			return reply, saveFlashCalibration(ctx, tx, b)
		case "calibrate-handoff", "calibrate-loader-observation":
			if b.Forget || b.Measuring || b.Workspace == "" {
				return flashPrepareReply{}, flashCalibrationStale
			}
			if req.Action == "calibrate-handoff" {
				b.flashPreviewBinding, err = stagePreparedLoader(ctx, tx, calibrationAttachment(req), b.flashPreviewBinding, client, now)
				reply.Generation = b.FinalGeneration
			} else {
				b.flashPreviewBinding, err = publishPreparedLoader(ctx, tx, calibrationAttachment(req), b.flashPreviewBinding, client, now, k3ReadyRamProtocol)
			}
			if err != nil {
				return flashPrepareReply{}, err
			}
			return reply, saveFlashCalibration(ctx, tx, b)
		case "calibrate-measure":
			return reply, issueFlashMeasurement(ctx, tx, req, b, client, now)
		case "calibrate-event":
			if !b.Issued || !safeFlashExecuteValue(req.Event) {
				return flashPrepareReply{}, flashCalibrationInvalid
			}
			return reply, appendFlashPrepareEvent(ctx, tx, b.Attempt, req.Event, now)
		case "calibrate-finish":
			next := "completed"
			if req.Cancelled {
				next = "cancelled"
			} else if req.Error != "" {
				next = "failed"
			}
			return reply, finishFlashCalibration(ctx, tx, req, b, next, client, now)
		default:
			return flashPrepareReply{}, flashCalibrationInvalid
		}
	})
}
