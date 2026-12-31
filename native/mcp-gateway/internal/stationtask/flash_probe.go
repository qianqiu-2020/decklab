package stationtask

import (
	"decklab/mcp-gateway/internal/stationflash"

	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

const flashProbeKind = "flash-inspect"
const flashProbeMarker = "native-usb-capability-v1"

type flashProbeRequest struct {
	// Local collector decision only. It never authorizes a sequence or recovery.
	UnboundRead    bool            `json:"-"`
	WorkerCapacity *workerCapacity `json:"worker_capacity,omitempty"`
	VerifiedSerial string          `json:"verified_serial,omitempty"`
	// The collector's present consoles for the verified serial, used before an
	// unbound probe binds its echoing console. Absent means unknown, and an
	// unknown list never binds; empty means no console is live for that serial.
	LiveConsoleIDs *[]string `json:"live_console_ids,omitempty"`
	// Alias snapshot of the echoing console's port for its history row.
	PortAlias string `json:"port_alias,omitempty"`

	Action       string           `json:"action"`
	TaskID       string           `json:"task_id"`
	Actor        string           `json:"actor"`
	Maintainer   bool             `json:"maintainer,omitempty"`
	ClientID     string           `json:"client_id"`
	TargetID     string           `json:"target_id"`
	Generation   string           `json:"generation"`
	Serial       string           `json:"serial"`
	Proof        *boardLeaseProof `json:"proof"`
	Cleanup      bool             `json:"cleanup"`
	Cancelled    bool             `json:"cancelled"`
	Document     json.RawMessage  `json:"document"`
	Error        string           `json:"error"`
	Attempt      string           `json:"attempt_id"`
	Stopped      bool             `json:"stopped"`
	WorkerActive bool             `json:"worker_active"`
	Reason       string           `json:"reason"`
	RequestID    string           `json:"request_id,omitempty"`
	InputDigest  string           `json:"input_digest,omitempty"`
	Sequence     *flashSequence   `json:"fastboot_sequence,omitempty"`
	NextTarget   string           `json:"next_target_id,omitempty"`
	NextGen      string           `json:"next_generation,omitempty"`
}

type flashProbeDetails struct {
	ScriptTruncated bool              `json:"script_truncated,omitempty"`
	StorageWrites   string            `json:"storage_writes,omitempty"`
	Receipts        []sequenceReceipt `json:"step_receipts,omitempty"`
	Last            *sequenceReceipt  `json:"last_step,omitempty"`
	Truncated       bool              `json:"steps_truncated,omitempty"`
	Failure         *sequenceFailure  `json:"failure,omitempty"`
	Completed       *int              `json:"steps_completed,omitempty"`
	Evidence        *serialEvidence   `json:"serial_evidence,omitempty"`

	Marker     string              `json:"native_probe"`
	TargetID   string              `json:"target_id"`
	Generation string              `json:"target_generation"`
	Serial     string              `json:"board_serial"`
	Endpoint   string              `json:"usb_endpoint"`
	Attempt    string              `json:"attempt_id"`
	Phase      string              `json:"phase"`
	Write      string              `json:"write_result"`
	Verify     string              `json:"verify_result"`
	Boot       string              `json:"boot_result"`
	Cleanup    bool                `json:"cleanup_confirmed"`
	Recovery   bool                `json:"recovery_required"`
	Recovered  *flashProbeRecovery `json:"recovery_confirmation,omitempty"`
	Operation  string              `json:"operation,omitempty"`
	Sequence   *flashSequence      `json:"fastboot_sequence,omitempty"`
	// A wait-usb step moves a running sequence to the board's next verified
	// enumeration. TargetID and Generation remain the submitted attachment.
	Current *flashSequenceTarget `json:"current_target,omitempty"`
}

type flashProbeRecovery struct {
	Attempt string  `json:"attempt_id"`
	Actor   string  `json:"actor"`
	Reason  string  `json:"reason"`
	At      float64 `json:"confirmed_at"`
	Stopped bool    `json:"process_stopped_confirmed"`
}

type flashProbeHold struct {
	Resource string  `json:"resource"`
	TaskID   string  `json:"task_id"`
	State    string  `json:"state"`
	Updated  float64 `json:"updated"`
}

type flashProbeReply struct {
	Changed  *bool             `json:"changed,omitempty"`
	Holds    *[]flashProbeHold `json:"holds,omitempty"`
	TaskID   *string           `json:"task_id,omitempty"`
	Replayed *bool             `json:"replayed,omitempty"`
}

var flashProbeStale = &QueueFailure{409, "flash USB target generation or identity changed"}
var flashProbeHeld = &QueueFailure{423, "board or flash endpoint is reserved by another operation"}

func flashProbeResources(d flashProbeDetails) []string {
	target, endpoint := d.TargetID, d.Endpoint
	if d.Current != nil {
		target, endpoint = d.Current.TargetID, d.Current.Endpoint
	}
	resources := []string{"flash-target:" + target, "flash-usb:local:" + endpoint}
	if d.Serial != "" {
		resources = append(resources, "board:"+d.Serial)
	}
	return resources
}

func validProbeEndpoint(endpoint string) bool {
	return strings.Contains(endpoint, ".") && len(endpoint) <= 65 &&
		!strings.ContainsFunc(endpoint, func(ch rune) bool { return ch != '.' && (ch < '0' || ch > '9') })
}

func (d flashProbeDetails) valid(taskID string) bool {
	return d.Marker == flashProbeMarker && taskReceiptID.MatchString(d.TargetID) &&
		taskReceiptID.MatchString(d.Generation) && d.Attempt == taskID && (d.Serial == "" || validRegistrySerial(d.Serial)) &&
		validProbeEndpoint(d.Endpoint) && (d.Current == nil || d.Sequence != nil && d.Current.valid())
}

func (d flashProbeDetails) matches(req flashProbeRequest) bool {
	return d.TargetID == req.TargetID && d.Generation == req.Generation && d.Serial == req.Serial
}

func probeSelectedTarget(ctx context.Context, tx *sql.Tx, req flashProbeRequest) (flashObservationRow, string, error) {
	var row flashObservationRow
	err := row.scan(tx.QueryRowContext(ctx, "SELECT "+flashObservedColumns+" FROM flash_targets f WHERE f.id=?", req.TargetID))
	if errors.Is(err, sql.ErrNoRows) {
		return row, "", flashProbeStale
	}
	if err != nil {
		return row, "", err
	}
	var data struct {
		Device     json.RawMessage `json:"device"`
		Endpoint   string          `json:"endpoint"`
		Superseded string          `json:"superseded_by"`
	}
	if err := json.Unmarshal(row.Document, &data); err != nil {
		return row, "", err
	}
	// The legacy JSON encoder escapes Unicode before hashing. Validate the
	// normalized device and original path but keep its stored fingerprint.
	observed, err := normalizeObservedFlashDevice(flashObservation{Selector: string(data.Device)})
	serial := ""
	if row.Serial != nil {
		serial = *row.Serial
	}
	var selector flashUSBSelector
	if serial == "" && (json.Unmarshal(data.Device, &selector) != nil || selector.USBAddress == nil) {
		return row, "", flashProbeStale
	}
	if err != nil || observed.Endpoint != data.Endpoint || !row.Present || data.Superseded != "" ||
		row.Generation != req.Generation || serial != req.Serial {
		return row, "", flashProbeStale
	}
	if req.Serial == "" {
		if err := checkLinkPaths(ctx, tx, "", "flash"); err != nil {
			return row, "", err
		}
	}
	return row, data.Endpoint, nil
}

func permitProbeBoard(ctx context.Context, tx *sql.Tx, req flashProbeRequest, now float64) error {
	if err := checkLinkPaths(ctx, tx, req.Serial, "flash"); err != nil {
		return err
	}
	var known, conflict bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM boards WHERE serial=?),
		EXISTS(SELECT 1 FROM identity_conflicts WHERE serial=?) OR
		(SELECT count(*) FROM flash_targets WHERE present=1 AND serial=? AND
		coalesce(json_extract(document,'$.superseded_by'),'')='')>1`,
		req.Serial, req.Serial, req.Serial).Scan(&known, &conflict); err != nil {
		return err
	}
	if !known {
		return &QueueFailure{404, "flash board is not registered"}
	}
	if conflict {
		return &QueueFailure{409, "conflicting USB board identity; resolve the duplicate before probing"}
	}
	owner, _, err := readBoardLease(ctx, tx, req.Serial, now)
	if err != nil {
		return err
	}
	if req.Proof == nil && (owner == nil || owner.State == "released") {
		return nil
	}
	return requireBoardLease(ctx, tx, req.Serial, req.Actor, req.ClientID, req.Proof, now)
}

func acceptFlashProbe(ctx context.Context, tx *sql.Tx, req flashProbeRequest, now float64) error {
	selected, endpoint, err := probeSelectedTarget(ctx, tx, req)
	if err != nil {
		return err
	}
	if req.Serial != "" {
		if err := permitProbeBoard(ctx, tx, req, now); err != nil {
			return err
		}
		if err := boardLeaseIdle(ctx, tx, req.Serial); err != nil {
			return err
		}
	}
	query := usbHoldQuery{port: strings.Replace(endpoint, ".", "-", 1), target: req.TargetID}
	if holder, err := query.holder(ctx, tx); err != nil {
		return err
	} else if holder != "" {
		return flashProbeHeld
	}
	details := flashProbeDetails{Marker: flashProbeMarker, TargetID: req.TargetID, Generation: req.Generation,
		Serial: req.Serial, Endpoint: endpoint, Attempt: req.TaskID, Phase: "inspection-pending",
		Evidence: selectedSerial(req.Serial, selected),
		Write:    "not-started", Verify: "not-started", Boot: "not-requested", Cleanup: true}
	if req.Sequence != nil {
		if !selectedSequenceAttachment(selected.Document) {
			return flashProbeStale
		}
		details.Operation, details.Sequence = "fastboot-sequence", req.Sequence
		details.StorageWrites = stationflash.SequenceStorageWrites(req.Sequence.Script)
	}
	encoded, err := json.Marshal(details)
	if err != nil {
		return err
	}
	digest := sha256.Sum256(encoded)
	requestID, inputDigest := "inspect-"+req.TaskID, hex.EncodeToString(digest[:])
	if req.Sequence != nil {
		requestID, inputDigest = req.RequestID, req.InputDigest
	}
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO tasks VALUES(?,'flash-inspect',?,?,'running','{"phase":"inspection-pending"}',
			'{"_task_outcome":"not-issued","cleanup_confirmed":true}','',?,?,0)`, []any{req.TaskID, req.Actor, req.ClientID, now, now}},
		{"INSERT INTO task_flash_targets VALUES(?,?,?)", []any{req.TaskID, req.TargetID, req.Generation}},
		{"INSERT INTO flash_requests VALUES(?,?,?,?)", []any{req.Actor, requestID, inputDigest, req.TaskID}},
		{"INSERT INTO flash_details VALUES(?,?,0)", []any{req.TaskID, string(encoded)}},
	} {
		if _, err := tx.ExecContext(ctx, statement.query, statement.args...); err != nil {
			return err
		}
	}
	if req.Serial != "" {
		if _, err := tx.ExecContext(ctx, "INSERT INTO task_board_targets VALUES(?,?)", req.TaskID, req.Serial); err != nil {
			return err
		}
	}
	for _, resource := range flashProbeResources(details) {
		if _, err := tx.ExecContext(ctx, "INSERT INTO flash_resource_holds VALUES(?,?,'active',?)",
			resource, req.TaskID, now); err != nil {
			return err
		}
	}
	if req.Sequence != nil {
		if err := claimUSBEnumeration(ctx, tx, req.TaskID, "", false, now); err != nil {
			return err
		}
		return claimFlashSequenceSources(ctx, tx, req, now)
	}
	return nil
}

func validateProbeHolds(ctx context.Context, tx *sql.Tx, id string, details flashProbeDetails, state string) error {
	holds, err := manualRecoveryHolds(ctx, tx, id)
	if err != nil {
		return err
	}
	expected := flashProbeResources(details)
	if len(holds) != len(expected) {
		return flashProbeHeld
	}
	for _, hold := range holds {
		if hold.State != state || !slices.Contains(expected, hold.Resource) {
			return flashProbeHeld
		}
	}
	return nil
}

func probeTaskState(ctx context.Context, tx *sql.Tx, id string) (flashProbeDetails, string, string, error) {
	var d flashProbeDetails
	var state, actor, document string
	err := tx.QueryRowContext(ctx, `SELECT t.state,t.actor,d.document FROM tasks t JOIN flash_details d ON t.id=d.task_id
		WHERE t.id=? AND t.kind='flash-inspect'`, id).Scan(&state, &actor, &document)
	if errors.Is(err, sql.ErrNoRows) {
		return d, "", "", &QueueFailure{404, "task not found"}
	}
	if err != nil {
		return d, "", "", err
	}
	if json.Unmarshal([]byte(document), &d) != nil || !d.valid(id) {
		return d, "", "", &QueueFailure{409, "task has no native USB capability probe"}
	}
	var matches bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM task_flash_targets WHERE task_id=? AND target_id=? AND generation=?)
		AND (?='' OR EXISTS(SELECT 1 FROM task_board_targets WHERE task_id=? AND serial=?))`,
		id, d.TargetID, d.Generation, d.Serial, id, d.Serial).Scan(&matches); err != nil {
		return d, "", "", err
	}
	if !matches {
		return d, "", "", flashProbeStale
	}
	return d, state, actor, nil
}

func issueFlashProbe(ctx context.Context, tx *sql.Tx, req flashProbeRequest, d flashProbeDetails, now float64) error {
	if d.Phase != "inspection-pending" {
		return flashProbeStale
	}
	if _, endpoint, err := probeSelectedTarget(ctx, tx, req); err != nil || endpoint != d.Endpoint {
		if err != nil {
			return err
		}
		return flashProbeStale
	}
	if req.Serial != "" {
		if err := permitProbeBoard(ctx, tx, req, now); err != nil {
			return err
		}
	}
	var cancelled bool
	if err := tx.QueryRowContext(ctx, "SELECT cancel_requested FROM tasks WHERE id=?", req.TaskID).
		Scan(&cancelled); err != nil {
		return err
	}
	if cancelled {
		return &QueueFailure{409, "task cancelled"}
	}
	d.Phase, d.Cleanup = "inspection-issued", false
	if d.Sequence != nil {
		d.Write = "unknown"
	}
	if err := saveFlashProbeDetails(ctx, tx, req.TaskID, d); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE tasks SET updated=?,progress='{"phase":"inspection-issued"}',
		result='{"_task_outcome":"issued","cleanup_confirmed":false}' WHERE id=?`, now, req.TaskID)
	return err
}

func saveFlashProbeDetails(ctx context.Context, tx *sql.Tx, id string, d flashProbeDetails) error {
	encoded, err := json.Marshal(d)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE flash_details SET document=? WHERE task_id=?", string(encoded), id)
	return err
}

func terminalFlashProbe(ctx context.Context, tx *sql.Tx, id string, d flashProbeDetails, state, outcome, detail string,
	cleanup bool, now float64) error {
	d.Cleanup, d.Recovery = cleanup, !cleanup
	switch {
	case !cleanup:
		d.Phase = "inspection-recovery"
	case state == "completed":
		d.Phase = "inspection-completed"
	default:
		d.Phase = "inspection-stopped"
	}
	if d.Sequence != nil && state != "completed" {
		d.boundFailureDocument()
	}
	if err := saveFlashProbeDetails(ctx, tx, id, d); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE tasks SET state=?,updated=?,error=?,progress=json_object('phase',?),
		result=json_object('_task_outcome',?,'cleanup_confirmed',json(CASE WHEN ? THEN 'true' ELSE 'false' END)) WHERE id=?`,
		state, now, detail, d.Phase, outcome, cleanup, id); err != nil {
		return err
	}
	if d.Sequence != nil && cleanup {
		if err := releaseFlashPreviewClaims(ctx, tx, id, now); err != nil {
			return err
		}
	}
	return finishBoardHolds(ctx, tx, id, now, cleanup)
}

func finishFlashProbe(ctx context.Context, tx *sql.Tx, req flashProbeRequest, d flashProbeDetails, now float64) error {
	if req.Error != "" {
		state := "failed"
		if req.Cancelled {
			state = "cancelled"
		}
		return terminalFlashProbe(ctx, tx, req.TaskID, d, state, "not-issued", req.Error, req.Cleanup, now)
	}
	if d.Phase != "inspection-issued" || !req.Cleanup {
		return flashProbeStale
	}
	current, endpoint, err := probeSelectedTarget(ctx, tx, req)
	if err != nil || endpoint != d.Endpoint {
		if err != nil && !errors.Is(err, flashProbeStale) {
			return err
		}
		return terminalFlashProbe(ctx, tx, req.TaskID, d, "failed", "not-issued", flashProbeStale.Detail, true, now)
	}
	var observation, previous map[string]json.RawMessage
	if json.Unmarshal(req.Document, &observation) != nil || observation == nil ||
		json.Unmarshal(current.Document, &previous) != nil || previous == nil {
		return &QueueFailure{400, "invalid USB capability record"}
	}
	for _, key := range []string{"device", "endpoint", "fingerprint", "superseded_by"} {
		delete(observation, key)
		if previous[key] != nil {
			observation[key] = previous[key]
		}
	}
	serial := d.Serial
	if serial == "" && req.VerifiedSerial != "" {
		var identity struct {
			Serial string `json:"serialno"`
			EEPROM string `json:"eeprom-serial"`
		}
		if json.Unmarshal(observation["identity"], &identity) != nil || identity.Serial != req.VerifiedSerial ||
			(identity.EEPROM != "" && identity.EEPROM != req.VerifiedSerial) || !validRegistrySerial(req.VerifiedSerial) {
			return terminalFlashProbe(ctx, tx, req.TaskID, d, "failed", "not-issued", "USB board identity could not be confirmed", true, now)
		}
		source := "fastboot"
		if identity.EEPROM == identity.Serial {
			source = "eeprom"
		}
		record, err := boardFromFlashRead(ctx, tx, d.TargetID, identity.Serial, source, now)
		if err != nil {
			return err
		}
		if record == nil {
			return terminalFlashProbe(ctx, tx, req.TaskID, d, "failed", "not-issued", "conflicting USB board identity; resolve the duplicate before probing", true, now)
		}
		serial = record.Serial
		observation["label"], err = json.Marshal(record.Label)
		if err != nil {
			return err
		}
		if err := bindProbeEcho(ctx, tx, req, serial, observation, now); err != nil {
			return err
		}
	}
	var probe flashPreviewTarget
	if json.Unmarshal(req.Document, &probe) != nil {
		probe = flashPreviewTarget{}
	}
	d.Evidence = observedSerial(serial, req.Generation, probe, false, false)
	observation["serial_evidence"], _ = json.Marshal(d.Evidence)
	encoded, err := json.Marshal(observation)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE flash_targets SET serial=NULLIF(?,''),document=?,seen=? WHERE id=?", serial, string(encoded), now, req.TargetID); err != nil {
		return err
	}
	return terminalFlashProbe(ctx, tx, req.TaskID, d, "completed", "observed", "", true, now)
}

// maxLiveConsoleIDs bounds the collector's list of present consoles for one
// serial. One board normally has one console; more is already a conflict.
const maxLiveConsoleIDs = 16

func validLiveConsoleIDs(ids []string) bool {
	if len(ids) > maxLiveConsoleIDs {
		return false
	}
	for index, id := range ids {
		if !taskReceiptID.MatchString(id) || slices.Contains(ids[:index], id) {
			return false
		}
	}
	return true
}

// bindProbeEcho binds the unidentified console that echoed this unbound
// probe's link nonce to the serial the same probe verified over USB. It runs in
// the transaction that records that serial and mirrors the guards of
// Manager.bind_linked_console. The collector checks, under its device lock,
// that the echoing console is still the same present attachment; when it is
// not, it marks the link bind-failed before finishing. A refused guard leaves
// connection_identities and port_intervals unchanged and stores bind-failed
// with a reason. Only uart_link in observation changes.
func bindProbeEcho(ctx context.Context, tx *sql.Tx, req flashProbeRequest, serial string,
	observation map[string]json.RawMessage, now float64) error {
	var fields map[string]json.RawMessage
	if json.Unmarshal(observation["uart_link"], &fields) != nil || fields == nil {
		return nil
	}
	var link struct {
		State        string `json:"state"`
		Serial       string `json:"serial"`
		ConnectionID string `json:"connection_id"`
		ByPath       string `json:"by_path"`
	}
	// ambiguous and mismatch were classified by the collector and never rebind here.
	if json.Unmarshal(observation["uart_link"], &link) != nil || link.State != "pending-bind" ||
		link.Serial != serial || !taskReceiptID.MatchString(link.ConnectionID) || !validIdentityPath(link.ByPath) {
		return nil
	}
	store := func(state, reason string) error {
		var err error
		if fields["state"], err = json.Marshal(state); err != nil {
			return err
		}
		delete(fields, "reason")
		if reason != "" {
			if fields["reason"], err = json.Marshal(reason); err != nil {
				return err
			}
		}
		observation["uart_link"], err = json.Marshal(fields)
		return err
	}
	var conflict bool
	var owner sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM identity_conflicts WHERE serial=?),
		(SELECT serial FROM connection_identities WHERE connection_id=?)`,
		serial, link.ConnectionID).Scan(&conflict, &owner); err != nil {
		return err
	}
	if conflict {
		return store("bind-failed", "该序列号存在身份冲突，未自动绑定串口")
	}
	if owner.Valid && owner.String != serial {
		return store("bind-failed", "该串口已属于另一块板卡，未自动绑定")
	}
	// Only the collector knows which consoles are live. An older collector
	// does not say, and an unknown answer must not bind.
	if req.LiveConsoleIDs == nil {
		return store("bind-failed", "采集器未报告该板的在线串口，未自动绑定")
	}
	for _, id := range *req.LiveConsoleIDs {
		if id == link.ConnectionID {
			continue
		}
		var other bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM connection_identities
			WHERE connection_id=? AND serial=?)`, id, serial).Scan(&other); err != nil {
			return err
		}
		if other {
			return store("bind-failed", "该板已有另一个在线串口，未自动绑定")
		}
	}
	connection := link.ConnectionID
	if err := bindBoardConnection(ctx, tx, serial, &connection, now); err != nil {
		// A retired attachment is refused before any write; other errors abort.
		var refused *QueueFailure
		if errors.As(err, &refused) {
			return store("bind-failed", "串口连接已变化，未自动绑定")
		}
		return err
	}
	// A repeated finish for a connection this serial already owns records
	// nothing new: the event is written once and the open interval is kept.
	if !owner.Valid {
		detail := []rune(link.ByPath)
		if len(detail) > 2048 {
			detail = detail[:2048]
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO events(serial,ts,actor,action,detail)
			VALUES(?,?,'service','identified-usb-link',?)`, serial, now, string(detail)); err != nil {
			return err
		}
	}
	// Same rule as the identity binds: a history bookkeeping error fails this
	// finish and rolls the binding back, but never stops the registry worker.
	if err := ensurePortIntervals(ctx, tx); err != nil {
		return portHistoryFailure(err)
	}
	if err := recordPortInterval(ctx, tx, serial, link.ByPath, req.PortAlias, link.ConnectionID,
		"usb-link", now); err != nil {
		return portHistoryFailure(err)
	}
	return store("linked", "")
}

// Record an identity read from the pinned USB attachment without claiming a UART.
func boardFromFlashRead(ctx context.Context, tx *sql.Tx, target, serial, source string, now float64) (*boardRegistryRecord, error) {
	var conflict bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM identity_conflicts WHERE serial=?)
		OR EXISTS(SELECT 1 FROM flash_targets WHERE id<>? AND present=1 AND serial=?
		AND COALESCE(json_extract(document,'$.superseded_by'),'')='')`, serial, target, serial).Scan(&conflict); err != nil || conflict {
		return nil, err
	}
	old, err := readBoardRegistryRow(ctx, tx, serial)
	if old != nil || err != nil {
		return old, err
	}
	info, err := json.Marshal(map[string]string{"serial": serial, "serial_source": source, "identity_status": "confirmed"})
	if err != nil {
		return nil, err
	}
	return upsertBoardIdentity(ctx, tx, boardIdentityRequest{Serial: serial, Info: info}, now)
}

func flashRecoveryMaintainer(actor string, maintainer bool) bool {
	return maintainer && boardGrantActor.MatchString(actor)
}

func matchesScopedFlashRecovery(actor, serial, generation, originalSerial, originalGeneration, preparedGeneration string) bool {
	return actor == "web" || validRegistrySerial(serial) && serial == originalSerial &&
		taskReceiptID.MatchString(generation) && (generation == originalGeneration || generation == preparedGeneration)
}

// Older Python owners saved the confirmed stop in flash_details alone.
// Copy that original confirmation on replay, never the replay caller's claim.
func syncProbeRecovery(ctx context.Context, tx *sql.Tx, id string, confirmation *flashProbeRecovery, now float64) error {
	_, err := tx.ExecContext(ctx, `UPDATE tasks SET updated=?,result=json_set(coalesce(result,'{}'),
        '$.cleanup_confirmed',json('true'),'$.recovery_confirmation',
        json_object('confirmed_stopped',json('true'),'actor',?,'reason',?,'previous_updated',updated,'confirmed_at',?))
        WHERE id=? AND (json_type(result,'$.cleanup_confirmed') IS NOT 'true'
            OR json_type(result,'$.recovery_confirmation.confirmed_stopped') IS NOT 'true')`,
		now, confirmation.Actor, confirmation.Reason, confirmation.At, id)
	return err
}

func recoverFlashProbe(ctx context.Context, tx *sql.Tx, req flashProbeRequest, d flashProbeDetails, state string, now float64) error {
	reason := strings.TrimSpace(req.Reason)
	if !req.Stopped || reason == "" || len(reason) > 2048 || strings.ContainsFunc(reason, func(r rune) bool { return r < 32 || r >= 127 && r <= 159 }) {
		return &QueueFailure{409, "confirm that the original flashing process has stopped and provide a reason"}
	}
	if req.TargetID != d.TargetID || req.Attempt != d.Attempt || state == "running" || req.WorkerActive {
		return flashProbeStale
	}
	if d.Recovered != nil && d.Recovered.Attempt == req.Attempt {
		holds, err := manualRecoveryHolds(ctx, tx, req.TaskID)
		if err == nil && len(holds) != 0 {
			return flashProbeHeld
		}
		if err == nil && d.Cleanup && !d.Recovery && d.Recovered.Stopped {
			return syncProbeRecovery(ctx, tx, req.TaskID, d.Recovered, now)
		}
		return err
	}
	if !d.Recovery || d.Cleanup {
		return &QueueFailure{409, "task has no USB capability probe recovery"}
	}
	if err := validateProbeHolds(ctx, tx, req.TaskID, d, "recovery"); err != nil {
		return err
	}
	d.Recovery, d.Cleanup = false, true
	d.Recovered = &flashProbeRecovery{Attempt: req.Attempt, Actor: req.Actor, Reason: reason, At: now, Stopped: true}
	if err := saveFlashProbeDetails(ctx, tx, req.TaskID, d); err != nil {
		return err
	}
	if err := syncProbeRecovery(ctx, tx, req.TaskID, d.Recovered, now); err != nil {
		return err
	}
	// An unbound USB probe or Fastboot sequence has only the task audit above.
	if d.Serial != "" {
		if _, err := tx.ExecContext(ctx, `INSERT INTO events(serial,ts,actor,action,detail)
		VALUES(?,?,?,'flash-recovery-confirmed',?)`, d.Serial, now, req.Actor, req.TaskID+": "+reason); err != nil {
			return err
		}
	}
	result, err := tx.ExecContext(ctx, "DELETE FROM flash_resource_holds WHERE task_id=? AND state='recovery'", req.TaskID)
	if err != nil {
		return err
	}
	released, err := result.RowsAffected()
	if err == nil && released != int64(len(flashProbeResources(d))) {
		return flashProbeHeld
	}
	if err == nil && d.Sequence != nil {
		return releaseFlashPreviewClaims(ctx, tx, req.TaskID, now)
	}
	return err
}

func flashProbeJournal(ctx context.Context, db *sql.Conn, req flashProbeRequest) (flashProbeReply, error) {
	if req.Action == "sequence-match" {
		return boardTransaction(ctx, db, func(tx *sql.Tx) (flashProbeReply, error) {
			id, err := matchFlashSequence(ctx, tx, req)
			return flashProbeReply{TaskID: id}, err
		})
	}
	if !taskReceiptID.MatchString(req.TargetID) {
		return flashProbeReply{}, flashProbeStale
	}
	if req.Action == "holds" {
		rows, err := db.QueryContext(ctx, `SELECT resource,task_id,state,updated FROM flash_resource_holds WHERE resource=?`,
			"flash-target:"+req.TargetID)
		if err != nil {
			return flashProbeReply{}, err
		}
		defer rows.Close()
		result := []flashProbeHold{}
		for rows.Next() {
			var hold flashProbeHold
			if err := rows.Scan(&hold.Resource, &hold.TaskID, &hold.State, &hold.Updated); err != nil {
				return flashProbeReply{}, err
			}
			result = append(result, hold)
		}
		return flashProbeReply{Holds: &result}, rows.Err()
	}
	if !taskReceiptID.MatchString(req.TaskID) || req.Actor == "" || len(req.Actor) > 80 ||
		len(req.ClientID) > 80 || len(req.Error) > 2048 || len(req.Document) > 768<<10 ||
		(req.Action != "recover" && req.Serial != "" && !validRegistrySerial(req.Serial)) {
		return flashProbeReply{}, &QueueFailure{400, "invalid USB capability probe request"}
	}
	// The collector reports console facts only when finishing an unbound probe
	// that verified a serial; absent live_console_ids means unknown.
	if (req.LiveConsoleIDs != nil || req.PortAlias != "") &&
		(req.Action != "finish" || req.Serial != "" || req.VerifiedSerial == "") ||
		req.LiveConsoleIDs != nil && !validLiveConsoleIDs(*req.LiveConsoleIDs) || !validPortAlias(req.PortAlias) {
		return flashProbeReply{}, &QueueFailure{400, "invalid USB capability probe request"}
	}
	if req.Serial == "" && req.Actor != "web" && (!req.UnboundRead || !boardGrantActor.MatchString(req.Actor) ||
		req.Sequence != nil || req.Proof != nil || req.Action != "accept" && req.Action != "issue" && req.Action != "finish") {
		return flashProbeReply{}, &QueueFailure{403, "unidentified USB targets require identity read access"}
	}
	return boardTransaction(ctx, db, func(tx *sql.Tx) (flashProbeReply, error) {
		now := desktopJournalTime()
		changed := true
		reply := flashProbeReply{Changed: &changed}
		if req.Action == "accept" {
			if req.Sequence != nil {
				if !req.Sequence.valid() {
					return flashProbeReply{}, invalidFlashSequence
				}
				id, err := matchFlashSequence(ctx, tx, req)
				if err != nil || id != nil {
					replayed := id != nil
					return flashProbeReply{TaskID: id, Replayed: &replayed}, err
				}
				replayed := false
				return flashProbeReply{TaskID: &req.TaskID, Replayed: &replayed}, acceptFlashProbe(ctx, tx, req, now)
			}
			return reply, acceptFlashProbe(ctx, tx, req, now)
		}
		d, state, actor, err := probeTaskState(ctx, tx, req.TaskID)
		if err != nil {
			return flashProbeReply{}, err
		}
		if req.Action == "recover" {
			if req.Actor != "web" && (!flashRecoveryMaintainer(req.Actor, req.Maintainer) || actor != req.Actor ||
				!matchesScopedFlashRecovery(req.Actor, req.Serial, req.Generation, d.Serial, d.Generation, "")) {
				return flashProbeReply{}, flashProbeStale
			}
			return reply, recoverFlashProbe(ctx, tx, req, d, state, now)
		}
		if state != "running" || actor != req.Actor || !d.matches(req) || req.UnboundRead && d.Sequence != nil {
			return flashProbeReply{}, flashProbeStale
		}
		if err := validateProbeHolds(ctx, tx, req.TaskID, d, "active"); err != nil {
			return flashProbeReply{}, err
		}
		switch req.Action {
		case "issue":
			return reply, issueFlashProbe(ctx, tx, req, d, now)
		case "finish":
			if d.Sequence != nil {
				return reply, finishFlashSequence(ctx, tx, req, d, now)
			}
			return reply, finishFlashProbe(ctx, tx, req, d, now)
		case "sequence-event":
			if d.Sequence == nil || d.Phase != "inspection-issued" || len(req.Document) > 8192 || !safeFlashExecuteValue(req.Document) {
				return flashProbeReply{}, invalidFlashSequence
			}
			return reply, appendFlashPrepareEvent(ctx, tx, req.TaskID, req.Document, now)
		case "sequence-retarget":
			return reply, retargetFlashSequence(ctx, tx, req, d, now)
		default:
			return flashProbeReply{}, &QueueFailure{400, "invalid USB capability probe request"}
		}
	})
}
