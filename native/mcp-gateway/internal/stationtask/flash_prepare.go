package stationtask

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"

	"decklab/mcp-gateway/internal/stationflash"
)

const flashPrepareKind = "flash"
const flashPrepareMarker = "native-storage-inventory-v1"

type flashPrepareRequest struct {
	// Used only by local dispatch into the preview journal.
	StreamOptions   *flashStreamOptions `json:"-"`
	WorkerCapacity  *workerCapacity     `json:"worker_capacity,omitempty"`
	ParentTaskID    string              `json:"parent_task_id"`
	Action          string              `json:"action"`
	TaskID          string              `json:"task_id"`
	Actor           string              `json:"actor"`
	Maintainer      bool                `json:"maintainer"`
	ClientID        string              `json:"client_id"`
	RequestID       string              `json:"request_id"`
	InputDigest     string              `json:"input_digest"`
	Serial          string              `json:"serial"`
	TargetID        string              `json:"target_id"`
	Generation      string              `json:"generation"`
	Proof           *boardLeaseProof    `json:"proof"`
	Selector        string              `json:"selector"`
	Event           json.RawMessage     `json:"event"`
	Inventory       json.RawMessage     `json:"inventory"`
	Observation     json.RawMessage     `json:"observation"`
	IncludeVersions bool                `json:"include_versions"`
	Cleanup         bool                `json:"cleanup"`
	Cancelled       bool                `json:"cancelled"`
	Error           string              `json:"error"`
	FailureCode     string              `json:"failure_code"`
	Workspace       string              `json:"workspace"`
	After           int64               `json:"after"`
	Attempt         string              `json:"attempt_id"`
	WorkerActive    bool                `json:"worker_active"`
	Stopped         bool                `json:"stopped"`
	Reason          string              `json:"reason"`
	ArtifactID      string              `json:"artifact_id"`
	PlanID          string              `json:"plan_id"`
	PlanDigest      string              `json:"plan_digest"`
	PlanDocument    string              `json:"plan_document"`
	LayoutDigest    string              `json:"layout_digest"`
	RetainBackup    bool                `json:"retain_backup"`
	BindingRevision int                 `json:"binding_revision"`
	Progress        json.RawMessage     `json:"progress"`
	Details         json.RawMessage     `json:"details"`
	Result          json.RawMessage     `json:"result"`
	Claims          []string            `json:"claims"`

	EEPROMOperation     string `json:"eeprom_operation"`
	ReadID              string `json:"read_id"`
	Field               string `json:"field"`
	Value               string `json:"value"`
	LiveSerialAvailable *bool  `json:"live_serial_available"`
	Expected            string `json:"expected"`
}

type flashPrepareDetails struct {
	Marker          string              `json:"native_prepare"`
	Operation       string              `json:"operation"`
	Serial          string              `json:"request_serial"`
	TargetID        string              `json:"target_id"`
	Generation      string              `json:"target_generation"`
	Endpoint        string              `json:"usb_endpoint"`
	FinalEndpoint   string              `json:"final_usb_endpoint,omitempty"`
	FinalGeneration string              `json:"allowed_final_generation,omitempty"`
	Device          json.RawMessage     `json:"execution_device,omitempty"`
	Attempt         string              `json:"attempt_id"`
	AdmittedAt      float64             `json:"reserved_at"`
	InventoryOnly   bool                `json:"storage_inventory_only"`
	IncludeVersions bool                `json:"include_versions"`
	Issued          bool                `json:"dispatch_issued"`
	Write           string              `json:"write_result"`
	Verify          string              `json:"verify_result"`
	Boot            string              `json:"boot_result"`
	Cleanup         bool                `json:"cleanup_confirmed"`
	Recovery        bool                `json:"recovery_required"`
	Workspace       string              `json:"workspace,omitempty"`
	Inventory       json.RawMessage     `json:"storage_inventory,omitempty"`
	Recovered       *flashProbeRecovery `json:"recovery_confirmation,omitempty"`
}

type flashPrepareReply struct {
	TaskID     *string          `json:"task_id"`
	Replayed   *bool            `json:"replayed,omitempty"`
	Changed    *bool            `json:"changed,omitempty"`
	Generation string           `json:"generation,omitempty"`
	Workspace  string           `json:"workspace,omitempty"`
	Events     *flashEventsPage `json:"events,omitempty"`
	Plan       json.RawMessage  `json:"plan,omitempty"`
	Claims     *[]string        `json:"claims,omitempty"`
	Deadline   float64          `json:"deadline,omitempty"`

	ExpectedDigest string `json:"expected_digest,omitempty"`
	Expected       string `json:"expected,omitempty"`
	Field          string `json:"field,omitempty"`
	Value          string `json:"value,omitempty"`
}

var flashPrepareInvalid = &QueueFailure{400, "invalid USB storage inventory request"}
var flashPrepareStale = &QueueFailure{409, "USB storage inventory task or attachment changed"}
var flashPrepareBusy = &QueueFailure{423, "USB storage inventory endpoint is already reserved"}

func (d flashPrepareDetails) valid(id string) bool {
	if d.Marker != flashPrepareMarker || d.Operation != "storage-inventory" || d.Attempt != id ||
		!taskReceiptID.MatchString(d.TargetID) || !taskReceiptID.MatchString(d.Generation) ||
		!validRegistrySerial(d.Serial) || !validFlashPrepareEndpoint(d.Endpoint) || d.AdmittedAt <= 0 || !d.InventoryOnly {
		return false
	}
	return d.FinalEndpoint == "" && d.FinalGeneration == "" ||
		validFlashPrepareEndpoint(d.FinalEndpoint) && taskReceiptID.MatchString(d.FinalGeneration) &&
			d.FinalGeneration != d.Generation && d.Issued
}

func validFlashPrepareEndpoint(endpoint string) bool {
	return len(endpoint) <= 65 && strings.Contains(endpoint, ".") &&
		!strings.ContainsFunc(endpoint, func(char rune) bool { return char != '.' && (char < '0' || char > '9') })
}

func (d flashPrepareDetails) resources() []string {
	keys := flashProbeResources(flashProbeDetails{Serial: d.Serial, TargetID: d.TargetID, Endpoint: d.Endpoint})
	if d.FinalEndpoint != "" && d.FinalEndpoint != d.Endpoint {
		keys = append(keys, "flash-usb:local:"+d.FinalEndpoint)
	}
	return keys
}

func (d flashPrepareDetails) attachment(proof *boardLeaseProof, actor, client string) flashProbeRequest {
	generation := d.Generation
	if d.FinalGeneration != "" {
		generation = d.FinalGeneration
	}
	return flashProbeRequest{TargetID: d.TargetID, Generation: generation, Serial: d.Serial,
		Actor: actor, ClientID: client, Proof: proof}
}

func (d flashPrepareDetails) validateHolds(ctx context.Context, tx *sql.Tx, state string) error {
	return requireFlashTaskHolds(ctx, tx, d.Attempt, state, d.resources(), flashPrepareBusy)
}

func requireFlashTaskHolds(ctx context.Context, tx *sql.Tx, id, state string, keys []string, failure error) error {
	holds, err := manualRecoveryHolds(ctx, tx, id)
	if err != nil {
		return err
	}
	if len(holds) != len(keys) {
		return failure
	}
	for _, hold := range holds {
		if hold.State != state || !slices.Contains(keys, hold.Resource) {
			return failure
		}
	}
	return nil
}

func readFlashPrepare(ctx context.Context, tx *sql.Tx, id, actor string) (flashPrepareDetails, string, string, bool, error) {
	var d flashPrepareDetails
	var state, client, details string
	var cancelled bool
	err := tx.QueryRowContext(ctx, `SELECT t.state,t.client_id,t.cancel_requested,d.document FROM tasks t
		JOIN flash_details d ON t.id=d.task_id WHERE t.id=? AND t.kind='flash' AND (?='' OR t.actor=?)`, id, actor, actor).
		Scan(&state, &client, &cancelled, &details)
	if errors.Is(err, sql.ErrNoRows) {
		return d, "", "", false, &QueueFailure{404, "task not found"}
	}
	if err != nil {
		return d, "", "", false, err
	}
	if json.Unmarshal([]byte(details), &d) != nil || !d.valid(id) {
		return d, "", "", false, flashPrepareStale
	}
	var matched bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM task_flash_targets WHERE task_id=? AND target_id=? AND generation=?)
		AND EXISTS(SELECT 1 FROM task_board_targets WHERE task_id=? AND serial=?)`,
		id, d.TargetID, d.Generation, id, d.Serial).Scan(&matched); err != nil {
		return d, "", "", false, err
	}
	if !matched {
		return d, "", "", false, flashPrepareStale
	}
	return d, state, client, cancelled, nil
}

func validFlashPrepareQueueRow(id, document string) bool {
	var details flashPrepareDetails
	return json.Unmarshal([]byte(document), &details) == nil && details.valid(id) ||
		validFlashExecuteQueueRow(id, document) || validFlashStreamQueueRow(id, document) ||
		validFlashPriorityQueueRow(id, document) || validFlashCalibrationQueueRow(id, document)
}

func findFlashPrepareRequest(ctx context.Context, tx *sql.Tx, req flashPrepareRequest) (*string, error) {
	if !requestIDPattern.MatchString(req.RequestID) || !desktopDigest.MatchString(req.InputDigest) {
		return nil, flashPrepareInvalid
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
	if digest != req.InputDigest || kind != flashPrepareKind || operation != "storage-inventory" {
		return nil, boardRequestConflict()
	}
	return &id, nil
}

func flashEndpointAvailable(ctx context.Context, tx *sql.Tx, endpoint, taskID string) error {
	holder, err := flashEndpointHolder(ctx, tx, endpoint, taskID)
	if err != nil {
		return err
	}
	if holder != "" {
		return flashPrepareBusy
	}
	return nil
}

func flashEndpointHolder(ctx context.Context, tx *sql.Tx, endpoint, taskID string) (string, error) {
	var holder string
	err := tx.QueryRowContext(ctx, `SELECT task_id FROM flash_resource_holds
		WHERE task_id<>? AND resource IN (?,?) ORDER BY state='recovery' DESC,task_id LIMIT 1`, taskID,
		"flash-usb:local:"+endpoint, "board-test-usb:"+strings.Replace(endpoint, ".", "-", 1)).Scan(&holder)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return holder, err
}

func acceptFlashPrepare(ctx context.Context, tx *sql.Tx, req flashPrepareRequest, now float64) (flashPrepareReply, error) {
	original, err := findFlashPrepareRequest(ctx, tx, req)
	if err != nil {
		return flashPrepareReply{}, err
	}
	replayed := original != nil
	if replayed {
		return flashPrepareReply{TaskID: original, Replayed: &replayed}, nil
	}
	if !taskReceiptID.MatchString(req.TargetID) || !taskReceiptID.MatchString(req.Generation) ||
		!validRegistrySerial(req.Serial) || len(req.ClientID) > 80 {
		return flashPrepareReply{}, flashPrepareInvalid
	}
	d := flashPrepareDetails{Marker: flashPrepareMarker, Operation: "storage-inventory", Serial: req.Serial, TargetID: req.TargetID,
		Generation: req.Generation, Attempt: req.TaskID, AdmittedAt: now, InventoryOnly: true,
		IncludeVersions: req.IncludeVersions, Cleanup: true,
		Write: "not-started", Verify: "not-started", Boot: "not-requested"}
	probe := d.attachment(req.Proof, req.Actor, req.ClientID)
	selected, endpoint, err := probeSelectedTarget(ctx, tx, probe)
	if err != nil {
		return flashPrepareReply{}, err
	}
	var document flashPreviewTarget
	if json.Unmarshal(selected.Document, &document) != nil || !document.Supported ||
		document.Profile.ID != "auto-spacemit-gpt-v1" || document.Profile.Chip != "k3" {
		return flashPrepareReply{}, &QueueFailure{409, "USB storage inventory requires a verified K3 flashing profile"}
	}
	if err := permitProbeBoard(ctx, tx, probe, now); err != nil {
		return flashPrepareReply{}, err
	}
	if err := boardLeaseIdle(ctx, tx, d.Serial); err != nil {
		return flashPrepareReply{}, err
	}
	if err := flashEndpointAvailable(ctx, tx, endpoint, req.TaskID); err != nil {
		return flashPrepareReply{}, err
	}
	d.Endpoint = endpoint
	encoded, err := json.Marshal(d)
	if err != nil {
		return flashPrepareReply{}, err
	}
	if err := reserveFlashAttempt(ctx, tx, req, d.resources(), "preparing-loader", string(encoded), now); err != nil {
		return flashPrepareReply{}, err
	}
	// Disk inventory on a target that is already in a loader does not change
	// enumeration. The worker boots a temporary RAM loader and hands off a new
	// generation when the profile carries a BootROM identity
	// (native_flash_prepare._read_inventory), so such a target joins the
	// shared participants. ready() is false for a BootROM mode or a BootROM
	// identity; taking the hold in either case errs towards waiting.
	if !document.ready() {
		if err := claimUSBEnumeration(ctx, tx, req.TaskID, "", false, now); err != nil {
			return flashPrepareReply{}, err
		}
	}
	return flashPrepareReply{TaskID: &req.TaskID, Replayed: &replayed}, nil
}

func reserveFlashAttempt(ctx context.Context, tx *sql.Tx, req flashPrepareRequest, resources []string,
	phase, encodedDetails string, now float64) error {
	for _, entry := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO tasks VALUES (?,'flash',?,?,'running',json_object('phase',?),
			'{"_task_outcome":"not-issued","write_result":"not-started"}','',?,?,0)`,
			[]any{req.TaskID, req.Actor, req.ClientID, phase, now, now}},
		{"INSERT INTO task_flash_targets VALUES(?,?,?)", []any{req.TaskID, req.TargetID, req.Generation}},
		{"INSERT INTO task_board_targets VALUES(?,?)", []any{req.TaskID, req.Serial}},
		{"INSERT INTO flash_requests VALUES(?,?,?,?)", []any{req.Actor, req.RequestID, req.InputDigest, req.TaskID}},
		{"INSERT INTO flash_details VALUES(?,?,0)", []any{req.TaskID, encodedDetails}},
	} {
		if _, err := tx.ExecContext(ctx, entry.query, entry.args...); err != nil {
			return err
		}
	}
	for _, key := range resources {
		if _, err := tx.ExecContext(ctx, "INSERT INTO flash_resource_holds VALUES(?,?,'active',?)", key, req.TaskID, now); err != nil {
			return err
		}
	}
	return nil
}

func saveFlashPrepare(ctx context.Context, tx *sql.Tx, d flashPrepareDetails) error {
	raw, err := json.Marshal(d)
	if err != nil {
		return err
	}
	if len(raw) > 65536 {
		return &QueueFailure{413, "USB storage inventory receipt is too large"}
	}
	_, err = tx.ExecContext(ctx, "UPDATE flash_details SET document=? WHERE task_id=?", string(raw), d.Attempt)
	return err
}

func issueFlashPrepare(ctx context.Context, tx *sql.Tx, req flashPrepareRequest, d flashPrepareDetails, client string, now float64) error {
	if d.Issued {
		return flashPrepareStale
	}
	probe := d.attachment(req.Proof, req.Actor, client)
	if _, endpoint, err := probeSelectedTarget(ctx, tx, probe); err != nil || endpoint != d.Endpoint {
		if err != nil {
			return err
		}
		return flashPrepareStale
	}
	if err := permitProbeBoard(ctx, tx, probe, now); err != nil {
		return err
	}
	d.Issued, d.Cleanup = true, false
	if err := saveFlashPrepare(ctx, tx, d); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE tasks SET result=json_set(result,'$._task_outcome','issued'),updated=? WHERE id=?`,
		now, d.Attempt)
	return err
}

func handoffFlashPrepare(ctx context.Context, tx *sql.Tx, req flashPrepareRequest, d flashPrepareDetails, now float64) (string, error) {
	if !d.Issued || d.FinalGeneration != "" || req.Serial != d.Serial {
		return "", flashPrepareStale
	}
	final, err := normalizeObservedFlashDevice(flashObservation{Selector: req.Selector})
	if err != nil {
		return "", err
	}
	var selector flashUSBSelector
	if json.Unmarshal([]byte(req.Selector), &selector) != nil || selector.USBAddress == nil ||
		final.Endpoint != d.Endpoint && selector.USBSerial != nil && *selector.USBSerial != d.Serial {
		return "", flashPrepareStale
	}
	var original flashObservationRow
	err = original.scan(tx.QueryRowContext(ctx, "SELECT "+flashObservedColumns+" FROM flash_targets f WHERE f.id=?", d.TargetID))
	if errors.Is(err, sql.ErrNoRows) {
		return "", flashPrepareStale
	}
	if err != nil {
		return "", err
	}
	var document map[string]json.RawMessage
	var endpoint string
	if original.Generation != d.Generation || original.Serial == nil || *original.Serial != d.Serial ||
		json.Unmarshal(original.Document, &document) != nil || document == nil ||
		json.Unmarshal(document["endpoint"], &endpoint) != nil || endpoint != d.Endpoint ||
		len(document["superseded_by"]) != 0 {
		return "", flashPrepareStale
	}
	if err := flashEndpointAvailable(ctx, tx, final.Endpoint, d.Attempt); err != nil {
		return "", err
	}
	if final.Endpoint != d.Endpoint {
		if err := displaceFlashTargets(ctx, tx, d, final); err != nil {
			return "", err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO flash_resource_holds VALUES(?,?,'active',?)",
			"flash-usb:local:"+final.Endpoint, d.Attempt, now); err != nil {
			return "", err
		}
	}
	// The existing planner creates the generation for a newly enumerated
	// attachment. The previous ID remains the task's historical anchor.
	planned, err := stationflash.Plan(stationflash.Snapshot{Observed: []stationflash.Observation{final},
		Stored: []stationflash.StoredTarget{{Observation: stationflash.Observation{Endpoint: final.Endpoint},
			ID: d.TargetID, Generation: d.Generation, Present: false}}})
	if err != nil {
		return "", err
	}
	if planned[0].Generation == d.Generation {
		return "", flashPrepareStale
	}
	d.FinalGeneration, d.FinalEndpoint, d.Device = planned[0].Generation, final.Endpoint, json.RawMessage(req.Selector)
	document["device"] = d.Device
	document["endpoint"], _ = json.Marshal(final.Endpoint)
	document["fingerprint"], _ = json.Marshal(final.Fingerprint)
	document["mode"] = json.RawMessage(`"loader"`)
	document["supported"] = json.RawMessage("false")
	document["preparable"] = json.RawMessage("false")
	document["reason"] = json.RawMessage(`"task prepared this loader; detect again after the task finishes"`)
	raw, err := json.Marshal(document)
	if err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE flash_targets SET generation=?,document=?,seen=?,present=1 WHERE id=?",
		d.FinalGeneration, string(raw), now, d.TargetID); err != nil {
		return "", err
	}
	if err := saveFlashPrepare(ctx, tx, d); err != nil {
		return "", err
	}
	return d.FinalGeneration, nil
}

func displaceFlashTargets(ctx context.Context, tx *sql.Tx, d flashPrepareDetails, final stationflash.Observation) error {
	endpoint := final.Endpoint
	var held bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM flash_targets f
		JOIN flash_resource_holds h ON h.resource='flash-target:'||f.id WHERE f.id<>?
		AND json_extract(f.document,'$.endpoint')=? AND coalesce(json_extract(f.document,'$.superseded_by'),'')='')`,
		d.TargetID, endpoint).Scan(&held); err != nil {
		return err
	}
	if held {
		return flashPrepareBusy
	}
	var replaced bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM flash_targets
		WHERE id<>? AND json_extract(document,'$.endpoint')=? AND present=1 AND seen>=?
		AND coalesce(json_extract(document,'$.superseded_by'),'')=''
		AND coalesce(json_extract(document,'$.fingerprint'),'')<>?)`,
		d.TargetID, endpoint, d.AdmittedAt, final.Fingerprint).Scan(&replaced); err != nil {
		return err
	}
	if replaced {
		return flashPrepareStale
	}
	const peers = " id<>? AND json_extract(document,'$.endpoint')=? AND coalesce(json_extract(document,'$.superseded_by'),'')=''"
	if _, err := tx.ExecContext(ctx, `UPDATE flash_targets SET present=0,document=json_set(document,'$.superseded_by',?)
		WHERE`+peers+` AND EXISTS(SELECT 1 FROM task_flash_targets x WHERE x.target_id=flash_targets.id)`,
		d.TargetID, d.TargetID, endpoint); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM flash_targets WHERE`+peers+
		` AND NOT EXISTS(SELECT 1 FROM task_flash_targets x WHERE x.target_id=flash_targets.id)`, d.TargetID, endpoint)
	return err
}

func finishFlashPrepare(ctx context.Context, tx *sql.Tx, req flashPrepareRequest, d flashPrepareDetails, state string, now float64) error {
	outcome := "not-issued"
	if d.Issued {
		outcome = "unknown"
	}
	if req.Workspace != "" {
		d.Workspace = req.Workspace
	}
	if state == "completed" {
		var inventory struct {
			ReadOnly             bool   `json:"read_only"`
			FullBackup           *bool  `json:"full_backup"`
			BootPriorityEditable bool   `json:"boot_priority_editable"`
			PrioritySource       string `json:"priority_source"`
		}
		if !d.Issued || !req.Cleanup || json.Unmarshal(req.Inventory, &inventory) != nil ||
			!inventory.ReadOnly || inventory.FullBackup == nil || *inventory.FullBackup ||
			inventory.BootPriorityEditable && !validBootPrioritySource(inventory.PrioritySource) {
			return flashPrepareInvalid
		}
		attachment := d.attachment(nil, req.Actor, "")
		selected, _, err := probeSelectedTarget(ctx, tx, attachment)
		if err != nil {
			if !errors.Is(err, flashProbeStale) {
				return err
			}
			state, req.Error = "failed", flashPrepareStale.Detail
		} else {
			var target flashPreviewTarget
			if json.Unmarshal(selected.Document, &target) != nil {
				return flashPrepareInvalid
			}
			if inventory.BootPriorityEditable {
				if _, err := flashPrioritySelector(target.Device); err != nil ||
					target.Profile.Chip != "k3" || target.Profile.ID != "auto-spacemit-gpt-v1" ||
					d.FinalGeneration == "" && target.Profile.RAMProtocol != "spacemit-ram-v1" {
					return flashPrepareInvalid
				}
			}
			d.Device, d.Inventory, outcome = target.Device, req.Inventory, "observed"
		}
	}
	d.Cleanup, d.Recovery = req.Cleanup, !req.Cleanup
	if err := saveFlashPrepare(ctx, tx, d); err != nil {
		return err
	}
	generation := d.Generation
	if d.FinalGeneration != "" {
		generation = d.FinalGeneration
	}
	result := map[string]any{"_task_outcome": outcome, "write_result": "not-started", "target_generation": generation}
	if len(d.Inventory) != 0 {
		result["storage_inventory"] = d.Inventory
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE tasks SET state=?,updated=?,result=?,error=? WHERE id=?",
		state, now, string(raw), req.Error, d.Attempt); err != nil {
		return err
	}
	return finishBoardHolds(ctx, tx, d.Attempt, now, req.Cleanup)
}

func appendFlashPrepareEvent(ctx context.Context, tx *sql.Tx, id string, raw json.RawMessage, now float64) error {
	var event struct {
		Kind  string `json:"event"`
		Phase string `json:"phase"`
		Done  int64  `json:"done"`
		Total int64  `json:"total"`
	}
	if json.Unmarshal(raw, &event) != nil || event.Kind == "" || len(event.Kind) > 80 || len(event.Phase) > 120 {
		return flashPrepareInvalid
	}
	var cursor int64
	if err := tx.QueryRowContext(ctx, `UPDATE flash_details SET next_event=next_event+1
		WHERE task_id=? RETURNING next_event`, id).Scan(&cursor); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO flash_events VALUES(?,?,?)", id, cursor, string(raw)); err != nil {
		return err
	}
	switch event.Kind {
	case "command", "command-limit", "loader-material", "firmware-skipped", "usb-link",
		"executor-start", "executor-end", "executor-error", "host-usb", "sequence-step":
		// Executor audit records outlive progress, as in FlashStore.append_event.
		return nil
	default:
		if _, err := tx.ExecContext(ctx, `DELETE FROM flash_events WHERE task_id=? AND cursor<=?
			AND coalesce(json_extract(document,'$.event'),'') NOT IN
			('command','command-limit','loader-material','firmware-skipped','usb-link',
			 'executor-start','executor-end','executor-error','host-usb','sequence-step')`, id, cursor-256); err != nil {
			return err
		}
	}
	if event.Phase != "" && event.Done >= 0 && (event.Done <= event.Total ||
		event.Total == 0 && event.Phase == "reading-system-metadata") {
		_, err := tx.ExecContext(ctx, `UPDATE tasks SET progress=json_object('phase',?,'done',?,'total',?),updated=? WHERE id=?`,
			event.Phase, event.Done, event.Total, now, id)
		return err
	}
	return nil
}

func recoverFlashPrepare(ctx context.Context, tx *sql.Tx, req flashPrepareRequest, d flashPrepareDetails, state string, now float64) error {
	reason := strings.TrimSpace(req.Reason)
	if !req.Stopped || req.WorkerActive || req.Attempt != d.Attempt || req.TargetID != d.TargetID ||
		state == "running" || state == "queued" || reason == "" || len(reason) > 2048 ||
		strings.ContainsFunc(reason, func(char rune) bool { return char < 32 || char >= 127 && char <= 159 }) {
		return flashPrepareStale
	}
	if d.Recovered != nil {
		original, err := manualRecoveryHolds(ctx, tx, d.Attempt)
		if err == nil && len(original) != 0 {
			return flashPrepareBusy
		}
		return err
	}
	if !d.Recovery || d.Cleanup {
		return flashPrepareStale
	}
	if err := d.validateHolds(ctx, tx, "recovery"); err != nil {
		return err
	}
	d.Cleanup, d.Recovery = true, false
	d.Recovered = &flashProbeRecovery{Attempt: d.Attempt, Reason: reason, Actor: req.Actor, At: now, Stopped: true}
	if err := saveFlashPrepare(ctx, tx, d); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE tasks SET updated=? WHERE id=?", now, d.Attempt); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO events(serial,ts,actor,action,detail)
		VALUES(?,?,?,'flash-recovery-confirmed',?)`, d.Serial, now, req.Actor, d.Attempt+": "+reason); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, "DELETE FROM flash_resource_holds WHERE task_id=? AND state='recovery'", d.Attempt)
	if err != nil {
		return err
	}
	released, err := result.RowsAffected()
	if err == nil && released != int64(len(d.resources())) {
		return flashPrepareBusy
	}
	return err
}

func flashPrepareJournal(ctx context.Context, db *sql.Conn, req flashPrepareRequest) (flashPrepareReply, error) {
	if strings.HasPrefix(req.Action, "calibrate-") {
		return flashCalibrationJournal(ctx, db, req)
	}
	if strings.HasPrefix(req.Action, "priority-") {
		return flashPriorityJournal(ctx, db, req)
	}
	if strings.HasPrefix(req.Action, "ram-") {
		return ramBootJournal(ctx, db, req)
	}
	if strings.HasPrefix(req.Action, "execute-") {
		return flashExecuteJournal(ctx, db, req)
	}
	if strings.HasPrefix(req.Action, "stream-") {
		return flashStreamJournal(ctx, db, req)
	}
	if req.Actor != "web" && (!boardGrantActor.MatchString(req.Actor) ||
		(req.Action == "accept" || req.Action == "recover") && !req.Maintainer) {
		return flashPrepareReply{}, &QueueFailure{403, "USB storage inventory requires a board maintainer grant"}
	}
	if req.Action != "match" && !taskReceiptID.MatchString(req.TaskID) || len(req.Error) > 2048 ||
		len(req.Selector) > 2048 || len(req.Event) > 8192 || len(req.Inventory) > 65536 ||
		req.Workspace != "" && (len(req.Workspace) > 4096 || !filepath.IsAbs(req.Workspace) || strings.ContainsRune(req.Workspace, 0)) {
		return flashPrepareReply{}, flashPrepareInvalid
	}
	return boardTransaction(ctx, db, func(tx *sql.Tx) (flashPrepareReply, error) {
		now := desktopJournalTime()
		switch req.Action {
		case "match":
			id, err := findFlashPrepareRequest(ctx, tx, req)
			return flashPrepareReply{TaskID: id}, err
		case "accept":
			return acceptFlashPrepare(ctx, tx, req, now)
		}
		actor := req.Actor
		if req.Actor == "web" && req.Action == "recover" {
			actor = ""
		}
		d, state, client, cancelled, err := readFlashPrepare(ctx, tx, req.TaskID, actor)
		if err != nil {
			return flashPrepareReply{}, err
		}
		changed := true
		reply := flashPrepareReply{Changed: &changed}
		switch req.Action {
		case "events":
			events, err := readFlashEvents(ctx, tx, d.Attempt, req.After)
			return flashPrepareReply{Events: &events}, err
		case "recover":
			if !matchesScopedFlashRecovery(req.Actor, req.Serial, req.Generation, d.Serial, d.Generation, d.FinalGeneration) {
				return flashPrepareReply{}, flashPrepareStale
			}
			reply.Workspace = d.Workspace
			return reply, recoverFlashPrepare(ctx, tx, req, d, state, now)
		}
		if state != "running" {
			return flashPrepareReply{}, flashPrepareStale
		}
		if err := d.validateHolds(ctx, tx, "active"); err != nil {
			return flashPrepareReply{}, err
		}
		if cancelled && req.Action != "finish" {
			return flashPrepareReply{}, &QueueFailure{409, "task cancelled"}
		}
		switch req.Action {
		case "issue":
			err = issueFlashPrepare(ctx, tx, req, d, client, now)
		case "check":
			generation := d.attachment(req.Proof, req.Actor, client)
			if !d.Issued || generation.Generation != req.Generation {
				return flashPrepareReply{}, flashPrepareStale
			}
			if _, _, err = probeSelectedTarget(ctx, tx, generation); err == nil {
				err = permitProbeBoard(ctx, tx, generation, now)
			}
		case "workspace":
			if !d.Issued || req.Workspace == "" || d.Workspace != "" && d.Workspace != req.Workspace {
				return flashPrepareReply{}, flashPrepareStale
			}
			d.Workspace = req.Workspace
			err = saveFlashPrepare(ctx, tx, d)
		case "handoff":
			reply.Generation, err = handoffFlashPrepare(ctx, tx, req, d, now)
		case "event":
			if !d.Issued {
				return flashPrepareReply{}, flashPrepareStale
			}
			err = appendFlashPrepareEvent(ctx, tx, d.Attempt, req.Event, now)
		case "finish":
			next := "completed"
			if req.Cancelled {
				next = "cancelled"
			} else if req.Error != "" {
				next = "failed"
			}
			err = finishFlashPrepare(ctx, tx, req, d, next, now)
		default:
			return flashPrepareReply{}, flashPrepareInvalid
		}
		return reply, err
	})
}
