package stationtask

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

const flashPriorityMarker = "native-boot-priority-v1"

var flashPriorityInvalid = &QueueFailure{400, "invalid EEPROM boot priority request"}
var flashPriorityStale = &QueueFailure{409, "read device storage again before changing EEPROM boot priority"}

type flashPriorityBinding struct {
	Marker      string               `json:"native_priority"`
	Operation   string               `json:"operation"`
	Attempt     string               `json:"attempt_id"`
	RequestID   string               `json:"request_id"`
	Source      string               `json:"source_inventory_task_id"`
	Serial      string               `json:"request_serial"`
	Target      string               `json:"target_id"`
	Generation  string               `json:"target_generation"`
	Endpoint    string               `json:"usb_endpoint"`
	Fingerprint string               `json:"selector_digest"`
	Expected    string               `json:"expected"`
	Value       string               `json:"value"`
	Preflight   bool                 `json:"probe_issued"`
	Issued      bool                 `json:"dispatch_issued"`
	Cleanup     bool                 `json:"cleanup_confirmed"`
	Recovery    bool                 `json:"recovery_required"`
	Inventory   json.RawMessage      `json:"storage_inventory,omitempty"`
	Change      *flashPriorityChange `json:"boot_priority_change,omitempty"`
	Recovered   *flashProbeRecovery  `json:"recovery_confirmation,omitempty"`
}

type flashPriorityChange struct {
	RequestID string `json:"request_id"`
	Expected  string `json:"expected"`
	Value     string `json:"value"`
	State     string `json:"state"`
	Verify    string `json:"verify_result"`
	Effective string `json:"effective,omitempty"`
	Changed   *bool  `json:"changed,omitempty"`
}

func validBootPriority(value string) bool {
	switch value {
	case "SSD", "UFS", "MMC", "USB":
		return true
	default:
		return false
	}
}

func validBootPrioritySource(source string) bool {
	value, eeprom := strings.CutPrefix(source, "eeprom:")
	return source == "ram-policy" || eeprom && validBootPriority(value)
}

func (d flashPriorityBinding) valid(id string) bool {
	return d.Marker == flashPriorityMarker && d.Operation == "boot-priority" && d.Attempt == id &&
		taskReceiptID.MatchString(d.Source) && taskReceiptID.MatchString(d.Target) &&
		taskReceiptID.MatchString(d.Generation) && desktopDigest.MatchString(d.Fingerprint) &&
		requestIDPattern.MatchString(d.RequestID) && validRegistrySerial(d.Serial) &&
		validFlashPrepareEndpoint(d.Endpoint) && validBootPriority(d.Value) &&
		(d.Expected == "-" || validBootPriority(d.Expected)) && (!d.Issued || d.Preflight)
}

func validFlashPriorityQueueRow(id, document string) bool {
	var d flashPriorityBinding
	return json.Unmarshal([]byte(document), &d) == nil && d.valid(id)
}

func (d flashPriorityBinding) holds() []string {
	return flashProbeResources(flashProbeDetails{Serial: d.Serial, TargetID: d.Target, Endpoint: d.Endpoint})
}

func (d flashPriorityBinding) attachment(proof *boardLeaseProof, actor, client string) flashProbeRequest {
	return flashProbeRequest{Actor: actor, ClientID: client, TargetID: d.Target, Generation: d.Generation,
		Serial: d.Serial, Proof: proof}
}

func flashPrioritySelector(raw json.RawMessage) (string, error) {
	_, digest, err := flashEEPROMSelector(string(raw))
	return digest, err
}

func checkFlashPriority(ctx context.Context, tx *sql.Tx, d flashPriorityBinding, req flashPrepareRequest, client string, now float64) error {
	if req.Generation != d.Generation || req.TargetID != "" && req.TargetID != d.Target {
		return flashPriorityStale
	}
	probe := d.attachment(req.Proof, req.Actor, client)
	selected, endpoint, err := probeSelectedTarget(ctx, tx, probe)
	if err != nil {
		return err
	}
	var target flashPreviewTarget
	if endpoint != d.Endpoint || json.Unmarshal(selected.Document, &target) != nil {
		return flashPriorityStale
	}
	digest, err := flashPrioritySelector(target.Device)
	if err != nil || digest != d.Fingerprint {
		return flashPriorityStale
	}
	if err := permitProbeBoard(ctx, tx, probe, now); err != nil {
		return err
	}
	return flashEndpointAvailable(ctx, tx, d.Endpoint, d.Attempt)
}

func findFlashPriorityRequest(ctx context.Context, tx *sql.Tx, req flashPrepareRequest) (*string, error) {
	if !requestIDPattern.MatchString(req.RequestID) || !desktopDigest.MatchString(req.InputDigest) {
		return nil, flashPriorityInvalid
	}
	var id, digest, kind, marker string
	err := tx.QueryRowContext(ctx, `SELECT r.task_id,r.input_digest,t.kind,
		coalesce(json_extract(d.document,'$.native_priority'),'') FROM flash_requests r JOIN tasks t ON t.id=r.task_id
		LEFT JOIN flash_details d ON d.task_id=t.id WHERE r.actor=? AND r.request_id=?`,
		req.Actor, req.RequestID).Scan(&id, &digest, &kind, &marker)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if digest != req.InputDigest || kind != flashPrepareKind || marker != flashPriorityMarker {
		return nil, boardRequestConflict()
	}
	return &id, nil
}

type flashPriorityInventory struct {
	ReadOnly bool   `json:"read_only"`
	Backup   *bool  `json:"full_backup"`
	Editable bool   `json:"boot_priority_editable"`
	Source   string `json:"priority_source"`
	Disks    []struct {
		ID   string `json:"id"`
		Size int64  `json:"size"`
	} `json:"storages"`
}

func bootPriorityInventorySource(ctx context.Context, tx *sql.Tx, d flashPriorityBinding, actor string) (json.RawMessage, error) {
	source, state, _, _, err := readFlashPrepare(ctx, tx, d.Source, actor)
	if err != nil {
		return nil, err
	}
	attached := source.attachment(nil, actor, "")
	digest, digestErr := flashPrioritySelector(source.Device)
	var inventory flashPriorityInventory
	expectedSource := "eeprom:" + d.Expected
	if d.Expected == "-" {
		expectedSource = "ram-policy"
	}
	if state != "completed" || !source.Issued || !source.Cleanup || source.Recovery ||
		source.TargetID != d.Target || source.Serial != d.Serial || attached.Generation != d.Generation ||
		digestErr != nil || digest != d.Fingerprint || json.Unmarshal(source.Inventory, &inventory) != nil ||
		!inventory.ReadOnly || inventory.Backup == nil || *inventory.Backup || !inventory.Editable ||
		inventory.Source != expectedSource {
		return nil, flashPriorityStale
	}
	var current bool
	err = tx.QueryRowContext(ctx, `SELECT json_extract(t.result,'$._task_outcome')='observed'
		AND json_extract(t.result,'$.target_generation')=?
		AND NOT EXISTS(SELECT 1 FROM tasks p JOIN flash_details details ON details.task_id=p.id
			WHERE p.id<>? AND p.kind='flash' AND json_extract(details.document,'$.native_priority')=?
			  AND json_extract(details.document,'$.dispatch_issued')=1
			  AND (json_extract(details.document,'$.source_inventory_task_id')=t.id OR
			      (json_extract(details.document,'$.target_id')=? AND
			       json_extract(details.document,'$.target_generation')=? AND p.updated>=t.updated)))
		FROM tasks t WHERE t.id=?`, d.Generation, d.Attempt, flashPriorityMarker, d.Target, d.Generation, d.Source).
		Scan(&current)
	if err != nil {
		return nil, err
	}
	if !current {
		return nil, flashPriorityStale
	}
	return source.Inventory, nil
}

func acceptFlashPriority(ctx context.Context, tx *sql.Tx, req flashPrepareRequest, now float64) (flashPrepareReply, error) {
	original, err := findFlashPriorityRequest(ctx, tx, req)
	if err != nil {
		return flashPrepareReply{}, err
	}
	replayed := original != nil
	if replayed {
		return flashPrepareReply{TaskID: original, Replayed: &replayed}, nil
	}
	port, fingerprint, err := flashEEPROMSelector(req.Selector)
	if err != nil {
		return flashPrepareReply{}, flashPriorityInvalid
	}
	d := flashPriorityBinding{Marker: flashPriorityMarker, Operation: "boot-priority", Attempt: req.TaskID,
		RequestID: req.RequestID, Source: req.ParentTaskID, Serial: req.Serial, Target: req.TargetID,
		Generation: req.Generation, Endpoint: port.Endpoint, Fingerprint: fingerprint, Expected: req.Expected,
		Value: req.Value, Cleanup: true}
	if !d.valid(req.TaskID) {
		return flashPrepareReply{}, flashPriorityInvalid
	}
	d.Change = &flashPriorityChange{RequestID: d.RequestID, Expected: d.Expected, Value: d.Value,
		State: "running", Verify: "not-started"}
	d.Inventory, err = bootPriorityInventorySource(ctx, tx, d, req.Actor)
	if err != nil {
		return flashPrepareReply{}, err
	}
	if err := checkFlashPriority(ctx, tx, d, req, req.ClientID, now); err != nil {
		return flashPrepareReply{}, err
	}
	if err := boardLeaseIdle(ctx, tx, d.Serial); err != nil {
		return flashPrepareReply{}, err
	}
	var existing bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM flash_resource_holds WHERE resource=?)",
		"flash-target:"+d.Target).Scan(&existing); err != nil {
		return flashPrepareReply{}, err
	}
	if existing {
		return flashPrepareReply{}, flashPrepareBusy
	}
	raw, err := encodeFlashPriority(d)
	if err != nil {
		return flashPrepareReply{}, err
	}
	if err := reserveFlashAttempt(ctx, tx, req, d.holds(), "boot-priority-pending", raw, now); err != nil {
		return flashPrepareReply{}, err
	}
	return flashPrepareReply{TaskID: &req.TaskID, Replayed: &replayed}, nil
}

func readFlashPriority(ctx context.Context, tx *sql.Tx, id, actor string) (flashPriorityBinding, string, string, bool, error) {
	var d flashPriorityBinding
	var raw, state, client string
	var cancelled, matched bool
	err := tx.QueryRowContext(ctx, `SELECT detail.document,t.state,t.client_id,t.cancel_requested,
		EXISTS(SELECT 1 FROM task_flash_targets f WHERE f.task_id=t.id AND f.target_id=json_extract(detail.document,'$.target_id')
			AND f.generation=json_extract(detail.document,'$.target_generation'))
		AND EXISTS(SELECT 1 FROM task_board_targets b WHERE b.task_id=t.id AND b.serial=json_extract(detail.document,'$.request_serial'))
		FROM tasks t JOIN flash_details detail ON t.id=detail.task_id WHERE t.id=? AND t.kind='flash' AND (?='' OR t.actor=?)`, id, actor, actor).
		Scan(&raw, &state, &client, &cancelled, &matched)
	if errors.Is(err, sql.ErrNoRows) {
		err = &QueueFailure{404, "task not found"}
	}
	if err == nil && (!matched || json.Unmarshal([]byte(raw), &d) != nil || !d.valid(id)) {
		err = flashPriorityStale
	}
	return d, state, client, cancelled, err
}

func encodeFlashPriority(d flashPriorityBinding) (string, error) {
	raw, err := json.Marshal(d)
	if err == nil && len(raw) > 65536 {
		err = &QueueFailure{413, "EEPROM boot priority receipt is too large"}
	}
	return string(raw), err
}

func saveFlashPriority(ctx context.Context, tx *sql.Tx, d flashPriorityBinding) error {
	document, err := encodeFlashPriority(d)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE flash_details SET document=? WHERE task_id=?", document, d.Attempt)
	return err
}

func issueFlashPriority(ctx context.Context, tx *sql.Tx, d flashPriorityBinding, req flashPrepareRequest, now float64) error {
	var observed flashPreviewTarget
	if !d.Preflight || d.Issued || json.Unmarshal(req.Observation, &observed) != nil || !observed.ready() ||
		observed.Mode != "loader" || observed.Profile.ID != "auto-spacemit-gpt-v1" || observed.Profile.Chip != "k3" ||
		observed.Profile.RAMProtocol != "spacemit-ram-v1" || observed.Identity.Serial != d.Serial ||
		observed.Identity.EEPROM != d.Serial {
		return flashPriorityStale
	}
	digest, err := flashPrioritySelector(observed.Device)
	if err != nil || digest != d.Fingerprint {
		return flashPriorityStale
	}
	if _, err := bootPriorityInventorySource(ctx, tx, d, req.Actor); err != nil {
		return err
	}
	d.Issued = true
	if err := saveFlashPriority(ctx, tx, d); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE tasks SET updated=?,progress='{"phase":"writing-boot-priority"}',
		result='{"_task_outcome":"issued","cleanup_confirmed":false,"write_result":"not-started","eeprom_write_result":"partial-or-unknown"}'
		WHERE id=?`, now, d.Attempt)
	return err
}

func verifiedFlashPriorityInventory(data json.RawMessage, value string) (json.RawMessage, error) {
	var inventory flashPriorityInventory
	var document map[string]json.RawMessage
	if json.Unmarshal(data, &inventory) != nil || json.Unmarshal(data, &document) != nil || document == nil {
		return nil, flashPriorityStale
	}
	prefix := map[string]string{"SSD": "nvme:", "UFS": "scsi:", "MMC": "mmc:", "USB": "usb:"}[value]
	selected := ""
	for _, candidate := range inventory.Disks {
		if candidate.Size <= 0 || !strings.HasPrefix(candidate.ID, prefix) {
			continue
		}
		if selected != "" {
			selected = ""
			break
		}
		selected = candidate.ID
	}
	document["priority_source"], _ = json.Marshal("eeprom:" + value)
	document["default_storage"], _ = json.Marshal(selected)
	document["default_candidate"] = document["default_storage"]
	return json.Marshal(document)
}

func finishFlashPriority(ctx context.Context, tx *sql.Tx, d flashPriorityBinding, req flashPrepareRequest,
	state, client string, now float64) error {
	change := flashPriorityChange{RequestID: d.RequestID, Expected: d.Expected, Value: d.Value, State: "not-issued", Verify: "not-started"}
	outcome, eepromWrite := "not-issued", "not-started"
	release := req.Cleanup
	if d.Issued {
		change.State, change.Verify = "unknown", "not-completed"
		outcome, eepromWrite, release = "unknown", "partial-or-unknown", false
	}
	if req.Error == "" && req.Cleanup && (state == "completed" || state == "cancelled") {
		var verified struct {
			OK        bool   `json:"ok"`
			Source    string `json:"priority_source"`
			Value     string `json:"value"`
			Verify    string `json:"verify_result"`
			Effective string `json:"effective"`
			Changed   *bool  `json:"changed"`
		}
		if d.Issued && json.Unmarshal(req.Result, &verified) == nil && verified.OK &&
			verified.Source == "eeprom:"+d.Value && verified.Value == d.Value && verified.Verify == "verified" &&
			verified.Effective == "next-boot" && (verified.Changed == nil || *verified.Changed == (d.Expected != d.Value)) {
			err := checkFlashPriority(ctx, tx, d, req, client, now)
			var rejected *QueueFailure
			if err != nil && !errors.As(err, &rejected) {
				return err
			}
			if err == nil {
				inventory, err := verifiedFlashPriorityInventory(d.Inventory, d.Value)
				if err != nil {
					return err
				}
				d.Inventory = inventory
				change.State, change.Verify, change.Effective, change.Changed = "completed", "verified", "next-boot", verified.Changed
				outcome, eepromWrite, state, release = "verified", "verified", "completed", true
				if d.Expected == d.Value {
					eepromWrite = "unchanged"
				}
			}
		}
	}
	if outcome != "verified" && state == "completed" {
		state, req.Error = "failed", "EEPROM boot priority readback was not confirmed on the original USB attachment"
	}
	d.Cleanup, d.Recovery, d.Change = req.Cleanup, !release, &change
	if err := saveFlashPriority(ctx, tx, d); err != nil {
		return err
	}
	result := map[string]any{"_task_outcome": outcome, "write_result": "not-started", "eeprom_write_result": eepromWrite,
		"cleanup_confirmed": d.Cleanup, "boot_priority_change": change, "operation": d.Operation, "target_generation": d.Generation}
	if outcome == "verified" {
		result["ok"], result["priority_source"], result["value"], result["verify_result"], result["effective"] =
			true, "eeprom:"+d.Value, d.Value, "verified", "next-boot"
		result["storage_inventory"] = d.Inventory
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		return err
	}
	phase := "boot-priority-" + state
	if d.Recovery {
		phase = "boot-priority-recovery"
	}
	if _, err := tx.ExecContext(ctx, `UPDATE tasks SET state=?,updated=?,result=?,error=?,progress=json_object('phase',?)
		WHERE id=?`, state, now, string(encoded), req.Error, phase, d.Attempt); err != nil {
		return err
	}
	return finishBoardHolds(ctx, tx, d.Attempt, now, release)
}

func recoverFlashPriority(ctx context.Context, tx *sql.Tx, d flashPriorityBinding, req flashPrepareRequest, state string, now float64) error {
	reason := strings.TrimSpace(req.Reason)
	if !req.Stopped || req.WorkerActive || req.Attempt != d.Attempt || req.TargetID != d.Target ||
		!terminalForRecovery(state) || req.Generation != "" && req.Generation != d.Generation || reason == "" ||
		len(reason) > 2048 || strings.ContainsFunc(reason, func(ch rune) bool { return ch < 32 || ch >= 127 && ch <= 159 }) {
		return flashPriorityStale
	}
	if d.Recovered != nil {
		return requireFlashTaskHolds(ctx, tx, d.Attempt, "recovery", nil, flashPrepareBusy)
	}
	if !d.Recovery {
		return flashPriorityStale
	}
	if err := requireFlashTaskHolds(ctx, tx, d.Attempt, "recovery", d.holds(), flashPrepareBusy); err != nil {
		return err
	}
	d.Cleanup, d.Recovery = true, false
	d.Recovered = &flashProbeRecovery{Attempt: d.Attempt, Actor: req.Actor, Reason: reason, At: now, Stopped: true}
	if err := saveFlashPriority(ctx, tx, d); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE tasks SET updated=?,result=json_set(result,'$.cleanup_confirmed',json('true'))
		WHERE id=?`, now, d.Attempt); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO events(serial,ts,actor,action,detail)
		VALUES(?,?,?,'flash-recovery-confirmed',?)`, d.Serial, now, req.Actor, d.Attempt+": "+reason); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "DELETE FROM flash_resource_holds WHERE task_id=? AND state='recovery'", d.Attempt)
	return err
}

func restartFlashPriority(ctx context.Context, tx *sql.Tx, id string, now float64) error {
	d, state, client, _, err := readFlashPriority(ctx, tx, id, "")
	if err != nil {
		return err
	}
	if state != "running" {
		return flashPriorityStale
	}
	if err := requireFlashTaskHolds(ctx, tx, d.Attempt, "active", d.holds(), flashPrepareBusy); err != nil {
		return err
	}
	return finishFlashPriority(ctx, tx, d, flashPrepareRequest{Cleanup: !d.Preflight, Error: interruptedReason}, "interrupted", client, now)
}

func flashPriorityJournal(ctx context.Context, db *sql.Conn, req flashPrepareRequest) (flashPrepareReply, error) {
	if req.Actor != "web" && (!boardGrantActor.MatchString(req.Actor) ||
		(req.Action == "priority-accept" || req.Action == "priority-recover") && !req.Maintainer) {
		return flashPrepareReply{}, &QueueFailure{403, "EEPROM boot priority requires a board maintainer grant"}
	}
	if req.Action != "priority-match" && !taskReceiptID.MatchString(req.TaskID) || len(req.Error) > 2048 ||
		len(req.ClientID) > 80 || len(req.Event) > 8192 || len(req.Observation) > 8192 || len(req.Result) > 8192 {
		return flashPrepareReply{}, flashPriorityInvalid
	}
	return boardTransaction(ctx, db, func(tx *sql.Tx) (flashPrepareReply, error) {
		now := desktopJournalTime()
		switch req.Action {
		case "priority-match":
			id, err := findFlashPriorityRequest(ctx, tx, req)
			return flashPrepareReply{TaskID: id}, err
		case "priority-accept":
			return acceptFlashPriority(ctx, tx, req, now)
		}
		actor := req.Actor
		if req.Actor == "web" && req.Action == "priority-recover" {
			actor = ""
		}
		d, state, client, cancelled, err := readFlashPriority(ctx, tx, req.TaskID, actor)
		if err != nil {
			return flashPrepareReply{}, err
		}
		changed := true
		reply := flashPrepareReply{Changed: &changed}
		if req.Action == "priority-recover" {
			if !matchesScopedFlashRecovery(req.Actor, req.Serial, req.Generation, d.Serial, d.Generation, "") {
				return flashPrepareReply{}, flashPriorityStale
			}
			return reply, recoverFlashPriority(ctx, tx, d, req, state, now)
		}
		if state != "running" || req.Generation != d.Generation {
			return flashPrepareReply{}, flashPriorityStale
		}
		if err := requireFlashTaskHolds(ctx, tx, d.Attempt, "active", d.holds(), flashPrepareBusy); err != nil {
			return flashPrepareReply{}, err
		}
		if req.Action == "priority-finish" {
			next := "completed"
			switch {
			case cancelled || req.Cancelled:
				next = "cancelled"
			case req.Error != "":
				next = "failed"
			}
			return reply, finishFlashPriority(ctx, tx, d, req, next, client, now)
		}
		if cancelled {
			return flashPrepareReply{}, &QueueFailure{409, "task cancelled"}
		}
		if err := checkFlashPriority(ctx, tx, d, req, client, now); err != nil {
			return flashPrepareReply{}, err
		}
		switch req.Action {
		case "priority-check":
			if !d.Preflight {
				d.Preflight, d.Cleanup = true, false
				err = saveFlashPriority(ctx, tx, d)
			}
			return reply, err
		case "priority-issue":
			reply.Generation, reply.Expected, reply.Value = d.Generation, d.Expected, d.Value
			err = issueFlashPriority(ctx, tx, d, req, now)
			return reply, err
		case "priority-event":
			if d.Preflight && safeFlashExecuteValue(req.Event) {
				return reply, appendFlashPrepareEvent(ctx, tx, d.Attempt, req.Event, now)
			}
		}
		return flashPrepareReply{}, flashPriorityInvalid
	})
}
