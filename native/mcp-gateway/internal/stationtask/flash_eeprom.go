package stationtask

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"regexp"
	"strings"

	"decklab/mcp-gateway/internal/stationflash"
)

const flashEEPROMMarker = "native-flash-eeprom-read-v1"

var flashEEPROMInvalid = &QueueFailure{400, "invalid USB EEPROM read request"}
var flashEEPROMStale = &QueueFailure{409, "USB EEPROM read task or attachment changed"}
var flashEEPROMMAC = regexp.MustCompile(`^(?:[0-9a-fA-F]{2}:){5}[0-9a-fA-F]{2}$`)

type flashEEPROMBinding struct {
	Marker           string              `json:"native_eeprom"`
	Operation        string              `json:"operation"`
	Target           string              `json:"target_id"`
	Generation       string              `json:"target_generation"`
	Endpoint         string              `json:"usb_endpoint"`
	Fingerprint      string              `json:"selector_digest"`
	Attempt          string              `json:"attempt_id"`
	AcceptedAt       float64             `json:"reserved_at"`
	Issued           bool                `json:"dispatch_issued"`
	Chip             string              `json:"bootrom_chip,omitempty"`
	FinalGeneration  string              `json:"prepared_target_generation,omitempty"`
	FinalFingerprint string              `json:"prepared_selector_digest,omitempty"`
	Cleanup          bool                `json:"cleanup_confirmed"`
	Recovery         bool                `json:"recovery_required"`
	Workspace        string              `json:"workspace,omitempty"`
	Recovered        *flashProbeRecovery `json:"recovery_confirmation,omitempty"`
}

func (d flashEEPROMBinding) valid(id string) bool {
	return d.Marker == flashEEPROMMarker && d.Operation == "eeprom-read" && d.Attempt == id &&
		taskReceiptID.MatchString(d.Target) && taskReceiptID.MatchString(d.Generation) &&
		validFlashPrepareEndpoint(d.Endpoint) && desktopDigest.MatchString(d.Fingerprint) && d.AcceptedAt > 0 &&
		(d.Chip == "" || d.Issued && (d.Chip == "k1" || d.Chip == "k3")) &&
		(d.FinalGeneration == "" && d.FinalFingerprint == "" ||
			d.Chip != "" && taskReceiptID.MatchString(d.FinalGeneration) && d.FinalGeneration != d.Generation &&
				desktopDigest.MatchString(d.FinalFingerprint))
}

func (d flashEEPROMBinding) resources() []string {
	return []string{"flash-target:" + d.Target, "flash-usb:local:" + d.Endpoint}
}

func (d flashEEPROMBinding) attachment() (string, string) {
	if d.FinalGeneration != "" {
		return d.FinalGeneration, d.FinalFingerprint
	}
	return d.Generation, d.Fingerprint
}

func validFlashEEPROMQueueRow(id, document string) bool {
	var receipt flashEEPROMBinding
	return json.Unmarshal([]byte(document), &receipt) == nil && receipt.valid(id)
}

func flashEEPROMSelector(raw string) (stationflash.Observation, string, error) {
	selected, err := normalizeObservedFlashDevice(flashObservation{Selector: raw})
	var selector flashUSBSelector
	if err != nil || json.Unmarshal([]byte(raw), &selector) != nil || selector.VendorID == nil ||
		*selector.VendorID != 0x361c || selector.USBAddress == nil {
		return selected, "", flashEEPROMInvalid
	}
	digest, err := flashExecuteFingerprint(raw)
	return selected, digest, err
}

func readFlashEEPROMTarget(ctx context.Context, tx *sql.Tx, id string) (flashObservationRow, json.RawMessage, string, string, error) {
	var row flashObservationRow
	err := row.scan(tx.QueryRowContext(ctx, "SELECT "+flashObservedColumns+" FROM flash_targets f WHERE f.id=?", id))
	if errors.Is(err, sql.ErrNoRows) {
		err = flashEEPROMStale
	}
	if err != nil {
		return row, nil, "", "", err
	}
	var data struct {
		Device     json.RawMessage `json:"device"`
		Endpoint   string          `json:"endpoint"`
		Superseded string          `json:"superseded_by"`
	}
	if json.Unmarshal(row.Document, &data) != nil || data.Superseded != "" {
		return row, nil, "", "", flashEEPROMStale
	}
	selected, digest, err := flashEEPROMSelector(string(data.Device))
	if err != nil || selected.Endpoint != data.Endpoint {
		return row, nil, "", "", flashEEPROMStale
	}
	return row, data.Device, data.Endpoint, digest, nil
}

func checkFlashEEPROMTarget(ctx context.Context, tx *sql.Tx, d flashEEPROMBinding) (json.RawMessage, error) {
	generation, fingerprint := d.attachment()
	row, device, endpoint, digest, err := readFlashEEPROMTarget(ctx, tx, d.Target)
	if err != nil {
		return nil, err
	}
	if !row.Present || row.Generation != generation || endpoint != d.Endpoint || digest != fingerprint {
		return nil, flashEEPROMStale
	}
	return device, flashEndpointAvailable(ctx, tx, endpoint, d.Attempt)
}

func findFlashEEPROMRequest(ctx context.Context, tx *sql.Tx, req flashPrepareRequest) (*string, error) {
	if !requestIDPattern.MatchString(req.RequestID) || !desktopDigest.MatchString(req.InputDigest) {
		return nil, flashEEPROMInvalid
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
	if digest != req.InputDigest || kind != flashProbeKind || operation != "eeprom-read" {
		return nil, boardRequestConflict()
	}
	return &id, nil
}

func acceptFlashEEPROM(ctx context.Context, tx *sql.Tx, req flashPrepareRequest, now float64) (flashPrepareReply, error) {
	row, _, endpoint, digest, err := readFlashEEPROMTarget(ctx, tx, req.TargetID)
	if err != nil {
		return flashPrepareReply{}, err
	}
	_, selection, err := flashEEPROMSelector(req.Selector)
	if err != nil {
		return flashPrepareReply{}, err
	}
	if !row.Present || row.Generation != req.Generation || digest != selection {
		return flashPrepareReply{}, flashEEPROMStale
	}
	if err := flashEndpointAvailable(ctx, tx, endpoint, req.TaskID); err != nil {
		return flashPrepareReply{}, err
	}
	for _, resource := range []string{"flash-target:" + req.TargetID, "flash-usb:local:" + endpoint} {
		var held bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM flash_resource_holds WHERE resource=?)", resource).Scan(&held); err != nil {
			return flashPrepareReply{}, err
		}
		if held {
			return flashPrepareReply{}, flashProbeHeld
		}
	}
	d := flashEEPROMBinding{Marker: flashEEPROMMarker, Operation: "eeprom-read", Target: req.TargetID,
		Generation: req.Generation, Endpoint: endpoint, Fingerprint: digest, Attempt: req.TaskID, AcceptedAt: now, Cleanup: true}
	details, err := json.Marshal(d)
	if err != nil {
		return flashPrepareReply{}, err
	}
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO tasks VALUES(?,'flash-inspect',?,?,'running','{"phase":"eeprom-read-pending"}',
			'{"_task_outcome":"not-issued","cleanup_confirmed":true,"write_result":"not-started"}','',?,?,0)`,
			[]any{req.TaskID, req.Actor, req.ClientID, now, now}},
		{"INSERT INTO task_flash_targets VALUES(?,?,?)", []any{req.TaskID, req.TargetID, req.Generation}},
		{"INSERT INTO flash_requests VALUES(?,?,?,?)", []any{req.Actor, req.RequestID, req.InputDigest, req.TaskID}},
		{"INSERT INTO flash_details VALUES(?,?,0)", []any{req.TaskID, string(details)}},
	} {
		if _, err := tx.ExecContext(ctx, statement.query, statement.args...); err != nil {
			return flashPrepareReply{}, err
		}
	}
	for _, resource := range d.resources() {
		if _, err := tx.ExecContext(ctx, "INSERT INTO flash_resource_holds VALUES(?,?,'active',?)", resource, req.TaskID, now); err != nil {
			return flashPrepareReply{}, err
		}
	}
	replayed := false
	return flashPrepareReply{TaskID: &req.TaskID, Replayed: &replayed}, nil
}

func readFlashEEPROM(ctx context.Context, tx *sql.Tx, id string) (flashEEPROMBinding, string, bool, error) {
	var d flashEEPROMBinding
	var document, state, actor string
	var cancel, matches bool
	err := tx.QueryRowContext(ctx, `SELECT d.document,t.state,t.actor,t.cancel_requested,
		EXISTS(SELECT 1 FROM task_flash_targets f WHERE f.task_id=t.id
			AND f.target_id=json_extract(d.document,'$.target_id') AND f.generation=json_extract(d.document,'$.target_generation'))
		AND NOT EXISTS(SELECT 1 FROM task_board_targets b WHERE b.task_id=t.id)
		FROM tasks t JOIN flash_details d ON d.task_id=t.id WHERE t.id=? AND t.kind='flash-inspect'`, id).
		Scan(&document, &state, &actor, &cancel, &matches)
	if errors.Is(err, sql.ErrNoRows) {
		return d, "", false, &QueueFailure{404, "task not found"}
	}
	if err != nil {
		return d, "", false, err
	}
	if !matches || actor != "web" || json.Unmarshal([]byte(document), &d) != nil || !d.valid(id) {
		return d, "", false, flashEEPROMStale
	}
	return d, state, cancel, nil
}

func saveFlashEEPROM(ctx context.Context, tx *sql.Tx, d flashEEPROMBinding) error {
	encoded, err := json.Marshal(d)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE flash_details SET document=? WHERE task_id=?", string(encoded), d.Attempt)
	return err
}

func recordFlashEEPROMBootROM(ctx context.Context, tx *sql.Tx, d flashEEPROMBinding, raw json.RawMessage) error {
	var observed flashPreviewTarget
	if d.Chip != "" || json.Unmarshal(raw, &observed) != nil || !observed.bootROM() {
		return flashEEPROMStale
	}
	_, digest, err := flashEEPROMSelector(string(observed.Device))
	if err != nil || digest != d.Fingerprint {
		return flashEEPROMStale
	}
	d.Chip = observed.Profile.Chip
	return saveFlashEEPROM(ctx, tx, d)
}

func handoffFlashEEPROM(ctx context.Context, tx *sql.Tx, d flashEEPROMBinding, req flashPrepareRequest, now float64) (string, error) {
	if d.Chip == "" || d.FinalGeneration != "" {
		return "", flashEEPROMStale
	}
	final, digest, err := flashEEPROMSelector(req.Selector)
	if err != nil || final.Endpoint != d.Endpoint || digest == d.Fingerprint {
		return "", flashEEPROMStale
	}
	var receipt struct {
		Prepared bool            `json:"prepared"`
		Checked  bool            `json:"final_checked"`
		Device   json.RawMessage `json:"final_device"`
		Identity struct {
			Chip    string `json:"version-IC"`
			Version string `json:"version-bootloader"`
		} `json:"final_identity"`
		Write string `json:"write_result"`
	}
	if json.Unmarshal(req.Result, &receipt) != nil || !receipt.Prepared || !receipt.Checked || receipt.Write != "not-started" {
		return "", flashEEPROMStale
	}
	_, receiptDigest, err := flashEEPROMSelector(string(receipt.Device))
	versionSuffix := "-seriald-ram"
	if d.Chip == "k1" {
		versionSuffix = "-decklab-k1-nor"
	}
	if err != nil || receiptDigest != digest || receipt.Identity.Chip == "" ||
		!strings.HasPrefix(receipt.Identity.Version, "U-Boot ") || !strings.HasSuffix(receipt.Identity.Version, versionSuffix) {
		return "", flashEEPROMStale
	}
	row, _, endpoint, current, err := readFlashEEPROMTarget(ctx, tx, d.Target)
	if err != nil {
		return "", err
	}
	if endpoint != d.Endpoint || (row.Generation == d.Generation && current != d.Fingerprint) ||
		(row.Generation != d.Generation && (current != digest || !row.Present || row.Seen < d.AcceptedAt)) {
		return "", flashEEPROMStale
	}
	if err := flashEndpointAvailable(ctx, tx, endpoint, d.Attempt); err != nil {
		return "", err
	}
	planned, err := stationflash.Plan(stationflash.Snapshot{Observed: []stationflash.Observation{final},
		Stored: []stationflash.StoredTarget{{Observation: stationflash.Observation{Endpoint: endpoint},
			ID: d.Target, Generation: row.Generation}}})
	if err != nil {
		return "", err
	}
	d.FinalGeneration, d.FinalFingerprint = planned[0].Generation, digest
	document, err := json.Marshal(map[string]any{
		"device": json.RawMessage(req.Selector), "endpoint": endpoint, "fingerprint": final.Fingerprint,
		"mode": "loader", "supported": false, "preparable": false, "reason": "EEPROM read prepared this USB loader",
	})
	if err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE flash_targets SET generation=?,serial=NULL,document=?,seen=?,present=1 WHERE id=?",
		d.FinalGeneration, string(document), now, d.Target); err != nil {
		return "", err
	}
	return d.FinalGeneration, saveFlashEEPROM(ctx, tx, d)
}

type flashEEPROMContents struct {
	OK     *bool   `json:"ok,omitempty"`
	Serial *string `json:"serial"`
	MAC    *string `json:"mac"`
	Digest string  `json:"digest"`
}

func checkedFlashEEPROMContents(raw json.RawMessage) (flashEEPROMContents, bool) {
	var data flashEEPROMContents
	if !safeFlashExecuteValue(raw) || json.Unmarshal(raw, &data) != nil || data.OK != nil && !*data.OK ||
		data.Serial == nil || data.MAC == nil || !desktopDigest.MatchString(data.Digest) ||
		len(*data.Serial) > 1024 {
		return data, false
	}
	if *data.MAC != "" {
		mac, err := net.ParseMAC(*data.MAC)
		if err != nil || len(mac) != 6 || !flashEEPROMMAC.MatchString(*data.MAC) {
			return data, false
		}
		*data.MAC = mac.String()
	}
	return data, true
}

func finishFlashEEPROM(ctx context.Context, tx *sql.Tx, d flashEEPROMBinding, req flashPrepareRequest,
	state string, now float64) error {
	if !d.Issued && !req.Cleanup {
		return flashEEPROMInvalid
	}
	outcome, phase := "not-issued", "eeprom-read-stopped"
	if d.Issued {
		outcome = "unknown"
	}
	result := map[string]any{"_task_outcome": outcome, "cleanup_confirmed": req.Cleanup, "write_result": "not-started"}
	if state == "completed" {
		if !d.Issued || !req.Cleanup || (d.Chip != "" && d.FinalGeneration == "") {
			return flashEEPROMStale
		}
		device, err := checkFlashEEPROMTarget(ctx, tx, d)
		if err != nil {
			return err
		}
		data, valid := checkedFlashEEPROMContents(req.Result)
		if !valid {
			return flashEEPROMInvalid
		}
		generation, _ := d.attachment()
		result["operation"], result["target_id"], result["target_generation"], result["usb"] = d.Operation, d.Target, generation, device
		result["ok"], result["serial"], result["mac"], result["digest"] = true, *data.Serial, *data.MAC, data.Digest
		result["_task_outcome"], phase = "observed", "eeprom-read-completed"
	}
	d.Cleanup, d.Recovery = req.Cleanup, !req.Cleanup
	if req.Cleanup {
		d.Workspace = ""
	} else {
		phase = "eeprom-read-recovery"
		if req.Workspace != "" {
			if !validFlashPreviewWorkspace(req.Workspace) {
				return flashEEPROMInvalid
			}
			d.Workspace = req.Workspace
		}
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		return err
	}
	if err := saveFlashEEPROM(ctx, tx, d); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE tasks SET state=?,updated=?,error=?,progress=json_object('phase',?),result=? WHERE id=?`,
		state, now, req.Error, phase, string(encoded), d.Attempt); err != nil {
		return err
	}
	return finishBoardHolds(ctx, tx, d.Attempt, now, req.Cleanup)
}

func recoverFlashEEPROM(ctx context.Context, tx *sql.Tx, d flashEEPROMBinding, req flashPrepareRequest, state string, now float64) error {
	reason := strings.TrimSpace(req.Reason)
	if !req.Stopped || req.WorkerActive || req.Attempt != d.Attempt || state == "running" || reason == "" || len(reason) > 2048 ||
		strings.ContainsFunc(reason, func(ch rune) bool { return ch < 32 || ch >= 127 && ch <= 159 }) {
		return flashEEPROMStale
	}
	if d.Recovered != nil {
		return requireFlashTaskHolds(ctx, tx, d.Attempt, "recovery", nil, flashProbeHeld)
	}
	if !d.Recovery || d.Cleanup {
		return flashEEPROMStale
	}
	if err := requireFlashTaskHolds(ctx, tx, d.Attempt, "recovery", d.resources(), flashProbeHeld); err != nil {
		return err
	}
	d.Cleanup, d.Recovery = true, false
	d.Recovered = &flashProbeRecovery{Attempt: d.Attempt, Actor: req.Actor, Reason: reason, At: now, Stopped: true}
	if err := saveFlashEEPROM(ctx, tx, d); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE tasks SET updated=?,result=json_set(result,'$.cleanup_confirmed',json('true'),
		'$.recovery_confirmation',json_object('confirmed_stopped',json('true'),'actor',?,'reason',?,'confirmed_at',?))
		WHERE id=?`, now, req.Actor, reason, now, d.Attempt); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, "DELETE FROM flash_resource_holds WHERE task_id=? AND state='recovery'", d.Attempt)
	if err != nil {
		return err
	}
	released, err := result.RowsAffected()
	if err == nil && released != int64(len(d.resources())) {
		return flashProbeHeld
	}
	return err
}

func restartFlashEEPROM(ctx context.Context, tx *sql.Tx, id string, now float64) error {
	d, state, _, err := readFlashEEPROM(ctx, tx, id)
	if err != nil {
		return err
	}
	if state != "running" {
		return flashEEPROMStale
	}
	if err := requireFlashTaskHolds(ctx, tx, id, "active", d.resources(), flashProbeHeld); err != nil {
		return err
	}
	return finishFlashEEPROM(ctx, tx, d, flashPrepareRequest{Cleanup: !d.Issued, Error: interruptedReason}, "interrupted", now)
}

func flashEEPROMJournal(ctx context.Context, db *sql.Conn, req flashPrepareRequest) (flashPrepareReply, error) {
	if req.Actor != "web" {
		return flashPrepareReply{}, &QueueFailure{403, "EEPROM read requires the primary web user"}
	}
	if len(req.Error) > 2048 || len(req.ClientID) > 80 || len(req.Observation) > 8192 ||
		len(req.Result) > 8192 || len(req.Event) > 8192 || req.Serial != "" || req.Proof != nil {
		return flashPrepareReply{}, flashEEPROMInvalid
	}
	return boardTransaction(ctx, db, func(tx *sql.Tx) (flashPrepareReply, error) {
		now := desktopJournalTime()
		if req.Action == "match" || req.Action == "accept" {
			original, err := findFlashEEPROMRequest(ctx, tx, req)
			replayed := original != nil
			reply := flashPrepareReply{TaskID: original, Replayed: &replayed}
			if err != nil || req.Action == "match" || replayed {
				return reply, err
			}
			if !taskReceiptID.MatchString(req.TaskID) || !taskReceiptID.MatchString(req.TargetID) ||
				!taskReceiptID.MatchString(req.Generation) {
				return flashPrepareReply{}, flashEEPROMInvalid
			}
			return acceptFlashEEPROM(ctx, tx, req, now)
		}
		if !taskReceiptID.MatchString(req.TaskID) {
			return flashPrepareReply{}, flashEEPROMInvalid
		}
		d, state, cancelled, err := readFlashEEPROM(ctx, tx, req.TaskID)
		if err != nil {
			return flashPrepareReply{}, err
		}
		changed := true
		reply := flashPrepareReply{Changed: &changed}
		generation, _ := d.attachment()
		if req.TargetID != "" && req.TargetID != d.Target {
			return flashPrepareReply{}, flashEEPROMStale
		}
		if req.Action == "recover" {
			reply.Workspace = d.Workspace
			return reply, recoverFlashEEPROM(ctx, tx, d, req, state, now)
		}
		if state != "running" || req.Generation != generation {
			return flashPrepareReply{}, flashEEPROMStale
		}
		if err := requireFlashTaskHolds(ctx, tx, d.Attempt, "active", d.resources(), flashProbeHeld); err != nil {
			return flashPrepareReply{}, err
		}
		if req.Action == "finish" {
			next := "completed"
			switch {
			case req.Cancelled || cancelled:
				next = "cancelled"
			case req.Error != "":
				next = "failed"
			}
			return reply, finishFlashEEPROM(ctx, tx, d, req, next, now)
		}
		if cancelled {
			return flashPrepareReply{}, &QueueFailure{409, "task cancelled"}
		}
		if req.Action == "handoff" && d.Issued {
			reply.Generation, err = handoffFlashEEPROM(ctx, tx, d, req, now)
			return reply, err
		}
		if req.Action == "checkpoint" && d.Issued && d.Chip != "" && d.FinalGeneration == "" {
			return reply, nil
		}
		if req.Action == "event" && d.Issued && safeFlashExecuteValue(req.Event) {
			return reply, appendFlashPrepareEvent(ctx, tx, d.Attempt, req.Event, now)
		}
		if _, err := checkFlashEEPROMTarget(ctx, tx, d); err != nil {
			return flashPrepareReply{}, err
		}
		switch {
		case req.Action == "issue" && !d.Issued:
			d.Issued, d.Cleanup = true, false
			if err := saveFlashEEPROM(ctx, tx, d); err != nil {
				return flashPrepareReply{}, err
			}
			_, err := tx.ExecContext(ctx, `UPDATE tasks SET updated=?,progress='{"phase":"reading-eeprom"}',
				result='{"_task_outcome":"issued","cleanup_confirmed":false,"write_result":"not-started"}' WHERE id=?`, now, d.Attempt)
			return reply, err
		case req.Action == "bootrom" && d.Issued:
			return reply, recordFlashEEPROMBootROM(ctx, tx, d, req.Observation)
		case req.Action == "workspace" && d.Issued && d.Chip != "" && d.FinalGeneration == "" &&
			validFlashPreviewWorkspace(req.Workspace) && (d.Workspace == "" || d.Workspace == req.Workspace):
			d.Workspace = req.Workspace
			return reply, saveFlashEEPROM(ctx, tx, d)
		case req.Action == "check" && d.Issued:
			return reply, nil
		default:
			return flashPrepareReply{}, flashEEPROMStale
		}
	})
}
