package stationtask

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

const flashExecuteMarker = "native-ready-flash-v1"

var flashExecuteInvalid = &QueueFailure{400, "invalid ordinary flash request"}
var flashExecuteStale = &QueueFailure{409, "ordinary flash task, plan or attachment changed"}
var flashExecuteSourceChanged = &QueueFailure{409, "ordinary flash source artifacts changed"}
var flashExecuteTooLarge = &QueueFailure{413, "ordinary flash receipt is too large"}

type flashExecuteBinding struct {
	Marker             string  `json:"native_execute"`
	Attempt            string  `json:"attempt_id"`
	Serial             string  `json:"request_serial"`
	TargetID           string  `json:"target_id"`
	Generation         string  `json:"target_generation"`
	Endpoint           string  `json:"usb_endpoint"`
	USBFingerprint     string  `json:"usb_fingerprint"`
	PlanID             string  `json:"plan_id"`
	PlanDigest         string  `json:"plan_digest"`
	Revision           int     `json:"binding_revision"`
	AdmittedAt         float64 `json:"reserved_at"`
	Issued             bool    `json:"dispatch_issued"`
	Cleanup            bool    `json:"cleanup_confirmed"`
	Recovery           bool    `json:"recovery_required"`
	SelectionWorkspace bool    `json:"selection_workspace,omitempty"`
	SelectionLayout    string  `json:"selection_layout,omitempty"`
	SelectionBinding   string  `json:"selection_binding,omitempty"`
	SelectionDeadline  float64 `json:"selection_deadline,omitempty"`

	WorkspaceBootROM bool            `json:"bootrom_workspace,omitempty"`
	K1NOROnly        bool            `json:"k1_nor_only,omitempty"`
	LoaderIssued     bool            `json:"loader_prepare_issued,omitempty"`
	FinalGeneration  string          `json:"prepared_target_generation,omitempty"`
	FinalEndpoint    string          `json:"final_usb_endpoint,omitempty"`
	FinalFingerprint string          `json:"final_usb_fingerprint,omitempty"`
	LoaderObserved   bool            `json:"prepared_loader_observed,omitempty"`
	UARTLink         json.RawMessage `json:"prepared_uart_link,omitempty"`
}

type flashExecutePlan struct {
	Operation        string          `json:"operation"`
	Actor            string          `json:"actor"`
	Serial           string          `json:"serial"`
	TargetID         string          `json:"target_id"`
	Generation       string          `json:"target_generation"`
	BindingDigest    string          `json:"binding_digest"`
	Revision         int             `json:"binding_revision"`
	RequiresPrepare  *bool           `json:"requires_prepare"`
	SelectionTask    string          `json:"selection_task_id"`
	ExecutionDevice  json.RawMessage `json:"execution_device"`
	Workspace        string          `json:"workspace"`
	SourceWorkspaces []string        `json:"source_workspaces"`
	Intent           struct {
		Artifact      string `json:"artifact_id"`
		Firmware      string `json:"firmware_artifact_id"`
		FirmwareTable string `json:"firmware_table"`
		Verify        string `json:"verify"`
		Mode          string `json:"mode"`
		TargetStorage string `json:"target_storage"`
		MediaID       string `json:"media_id"`
		ResetAfter    bool   `json:"reset_after"`
		Selections    []struct {
			Artifact  string `json:"artifact_id"`
			Storage   string `json:"storage"`
			Partition string `json:"partition"`
		} `json:"selections"`
	} `json:"intent"`
	ExecutorPlan struct {
		ImageType  string          `json:"image_type"`
		Media      json.RawMessage `json:"media"`
		TotalBytes int64           `json:"total_bytes"`
		Artifact   struct {
			SHA256 string `json:"sha256"`
		} `json:"artifact"`
		Ready       *bool             `json:"ready"`
		Review      bool              `json:"confirm_after_prepare"`
		WriteLayout *bool             `json:"write_layout"`
		Writes      []json.RawMessage `json:"writes"`
	} `json:"executor_plan"`
}

// The executor keeps the confirmation flag on a ready full image so it can show
// the NOR or partition-table warnings. A plan still waiting for a loader is not ready.
func (p flashExecutePlan) readyForPreview() bool {
	return (p.ExecutorPlan.Ready == nil || *p.ExecutorPlan.Ready) &&
		(!p.ExecutorPlan.Review || p.ExecutorPlan.Ready != nil && p.Intent.Mode == "full")
}

func (d flashExecuteBinding) valid(id string) bool {
	return d.Marker == flashExecuteMarker && d.Attempt == id && validRegistrySerial(d.Serial) &&
		taskReceiptID.MatchString(d.TargetID) && taskReceiptID.MatchString(d.Generation) &&
		(taskReceiptID.MatchString(d.PlanID) && desktopDigest.MatchString(d.PlanDigest) ||
			d.SelectionWorkspace && !d.Issued && d.PlanID == "" && d.PlanDigest == "") &&
		desktopDigest.MatchString(d.USBFingerprint) && d.Revision >= 1 && d.AdmittedAt > 0 &&
		validFlashPrepareEndpoint(d.Endpoint) && d.validWorkspaceLoader()
}

func validFlashExecuteQueueRow(id, document string) bool {
	var d flashExecuteBinding
	return json.Unmarshal([]byte(document), &d) == nil && d.valid(id)
}

func (d flashExecuteBinding) resources() []string {
	return d.workspaceLoader().holds().resources()
}

func (d flashExecuteBinding) attachment(req flashPrepareRequest, client string) flashProbeRequest {
	return flashProbeRequest{TargetID: d.TargetID, Generation: d.effectiveGeneration(), Serial: d.Serial,
		Actor: req.Actor, ClientID: client, Proof: req.Proof}
}

func (d flashExecuteBinding) validateHolds(ctx context.Context, tx *sql.Tx, state string) error {
	return requireFlashTaskHolds(ctx, tx, d.Attempt, state, d.resources(), flashExecuteStale)
}

func flashExecuteTarget(ctx context.Context, tx *sql.Tx, req flashProbeRequest) (string, string, error) {
	row, endpoint, err := probeSelectedTarget(ctx, tx, req)
	if err != nil {
		return "", "", err
	}
	var found struct {
		Device    json.RawMessage `json:"device"`
		Supported bool            `json:"supported"`
		Mode      string          `json:"mode"`
		Profile   struct {
			BootROM bool `json:"bootrom_identity"`
		} `json:"profile"`
	}
	if json.Unmarshal(row.Document, &found) != nil || !found.Supported || found.Profile.BootROM || found.Mode == "bootrom" {
		return "", "", flashExecuteStale
	}
	fingerprint, err := flashExecuteFingerprint(string(found.Device))
	return endpoint, fingerprint, err
}

func flashExecuteFingerprint(selector string) (string, error) {
	if _, err := normalizeObservedFlashDevice(flashObservation{Selector: selector}); err != nil {
		return "", err
	}
	// Permit legacy JSON with another field order, but compare all USB
	// selector fields including the address assigned after enumeration.
	var usb flashUSBSelector
	if err := json.Unmarshal([]byte(selector), &usb); err != nil || usb.USBAddress == nil {
		return "", flashExecuteStale
	}
	raw, err := json.Marshal(usb)
	if err != nil {
		return "", err
	}
	hash := sha256.Sum256(raw)
	return hex.EncodeToString(hash[:]), nil
}

func checkFlashExecuteAttachment(ctx context.Context, tx *sql.Tx, req flashPrepareRequest,
	d flashExecuteBinding, client string, now float64) error {
	if d.WorkspaceBootROM {
		if req.TargetID != "" && req.TargetID != d.TargetID {
			return flashExecuteStale
		}
		return checkFlashPreviewAttachment(ctx, tx, workspaceLoaderRequest(req), d.workspaceLoader(), client, now)
	}
	if req.Generation != d.Generation {
		return flashExecuteStale
	}
	attachment := d.attachment(req, client)
	endpoint, fingerprint, err := flashExecuteTarget(ctx, tx, attachment)
	if err != nil {
		return err
	}
	if endpoint != d.Endpoint || fingerprint != d.USBFingerprint {
		return flashExecuteStale
	}
	return permitProbeBoard(ctx, tx, attachment, now)
}

func readyFlashPlan(ctx context.Context, tx *sql.Tx, d *flashExecuteBinding, requester string) (flashExecutePlan, []byte, error) {
	var plan flashExecutePlan
	var actor, serial, target, digest, raw string
	var created float64
	err := tx.QueryRowContext(ctx, "SELECT actor,coalesce(serial,''),coalesce(target_id,''),digest,document,created FROM flash_plans WHERE id=?",
		d.PlanID).Scan(&actor, &serial, &target, &digest, &raw, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return plan, nil, flashExecuteStale
	}
	if err != nil {
		return plan, nil, err
	}
	hash := sha256.Sum256([]byte(raw))
	if actor != requester || serial != d.Serial || target != d.TargetID || d.PlanDigest != "" && digest != d.PlanDigest ||
		hex.EncodeToString(hash[:]) != digest || created <= 0 || d.AdmittedAt-created > 3600 || len(raw) > 1024*1024 ||
		json.Unmarshal([]byte(raw), &plan) != nil || plan.Operation != "" || plan.Actor != actor || plan.Serial != serial ||
		plan.TargetID != target || plan.Generation != d.effectiveGeneration() || plan.Revision < 1 || d.Revision != 0 && plan.Revision != d.Revision ||
		!desktopDigest.MatchString(plan.BindingDigest) || plan.RequiresPrepare == nil || *plan.RequiresPrepare ||
		(!d.SelectionWorkspace && plan.SelectionTask != "" || d.SelectionWorkspace &&
			(plan.SelectionTask != d.Attempt || plan.BindingDigest != d.SelectionBinding)) ||
		!plan.readyForPreview() ||
		len(plan.ExecutorPlan.Writes) == 0 || !artifactID.MatchString(plan.Intent.Artifact) ||
		plan.Intent.Firmware != "" && !artifactID.MatchString(plan.Intent.Firmware) {
		return plan, nil, flashExecuteStale
	}
	// A storage workspace seals its own plan through execute-selection-plan.
	// Outside a workspace, a completed preview task must seal the plan.
	if (plan.ExecutorPlan.Review || requester != "web" || plan.Intent.MediaID != "") && !d.SelectionWorkspace {
		var sealedByPreview bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM flash_details f JOIN tasks t ON t.id=f.task_id
			WHERE t.kind='flash-preview' AND t.state='completed' AND t.actor=?
			AND json_extract(f.document,'$.native_preview')=? AND json_extract(f.document,'$.plan_id')=?
			AND json_extract(f.document,'$.plan_digest')=?)`, actor, flashPreviewMarker, d.PlanID, digest).Scan(&sealedByPreview); err != nil {
			return plan, nil, err
		}
		if !sealedByPreview {
			return plan, nil, flashExecuteStale
		}
	}
	if !plan.validMode(ctx, tx, []byte(raw)) ||
		(plan.Intent.Mode == "partitions") != (len(plan.Intent.Selections) != 0) ||
		len(plan.Intent.Selections) > 128 ||
		plan.Intent.Firmware != "" && (plan.Intent.Mode != "full" || plan.Intent.Firmware == plan.Intent.Artifact) ||
		!slices.Contains([]string{"none", "if-supported", "required"}, plan.Intent.Verify) {
		return plan, nil, flashExecuteStale
	}
	if d.WorkspaceBootROM || len(plan.ExecutionDevice) > 0 && string(plan.ExecutionDevice) != "null" {
		bound, err := flashExecuteFingerprint(string(plan.ExecutionDevice))
		_, _, fingerprint := d.workspaceLoader().selected()
		if err != nil || bound != fingerprint {
			return plan, nil, flashExecuteStale
		}
	}
	for _, item := range plan.Intent.Selections {
		if !artifactID.MatchString(item.Artifact) {
			return plan, nil, flashExecuteStale
		}
	}
	d.PlanDigest, d.Revision = digest, plan.Revision
	return plan, []byte(raw), nil
}

func verifyFlashExecuteClaims(ctx context.Context, tx *sql.Tx, id string, plan flashExecutePlan) error {
	sources := map[string]bool{plan.Intent.Artifact: true}
	if plan.Intent.Firmware != "" {
		sources[plan.Intent.Firmware] = true
	}
	for _, selection := range plan.Intent.Selections {
		sources[selection.Artifact] = true
	}
	for idOfArtifact := range sources {
		row, err := readArtifact(ctx, tx, idOfArtifact)
		var failure *QueueFailure
		if errors.As(err, &failure) && failure.Status == 404 {
			return flashExecuteSourceChanged
		}
		if err != nil {
			return err
		}
		if (plan.Actor != "web" && !ownsArtifact(row, plan.Actor, &plan.Serial)) || row.Direction != "upload" ||
			row.State != "claimed" || row.TaskID == nil || *row.TaskID != id ||
			row.Size <= 0 || row.Received != row.Size || !desktopDigest.MatchString(row.SHA256) {
			return flashExecuteSourceChanged
		}
	}
	return nil
}

func findFlashExecuteRequest(ctx context.Context, tx *sql.Tx, req flashPrepareRequest) (*string, error) {
	if !requestIDPattern.MatchString(req.RequestID) || !desktopDigest.MatchString(req.InputDigest) {
		return nil, flashExecuteInvalid
	}
	var id, digest, kind, marker string
	err := tx.QueryRowContext(ctx, `SELECT r.task_id,r.input_digest,t.kind,
		coalesce(json_extract(d.document,'$.native_execute'),'') FROM flash_requests r JOIN tasks t ON r.task_id=t.id
		LEFT JOIN flash_details d ON d.task_id=t.id WHERE r.actor=? AND r.request_id=?`,
		req.Actor, req.RequestID).Scan(&id, &digest, &kind, &marker)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// Completed legacy requests remain readable. A live legacy flash task
	// is rejected by startup recovery before this registry can serve it.
	if digest != req.InputDigest || kind != flashPrepareKind || marker != "" && marker != flashExecuteMarker {
		return nil, boardRequestConflict()
	}
	return &id, nil
}

// A plan can stop after saving its intent but before the child is admitted
// or issued. Check in each transaction, never during an issued write. The
// request prefix only locates a plan. Its private checkpoint must match.
func checkCasePlanFlash(ctx context.Context, tx *sql.Tx, actor, request string, d flashExecuteBinding) error {
	parts := strings.Split(request, "-")
	if len(parts) != 3 || parts[0] != "case" || !taskReceiptID.MatchString(parts[1]) {
		return nil
	}
	var state string
	var cancelled bool
	err := tx.QueryRowContext(ctx, `SELECT p.state,p.cancel_requested
		FROM tasks p JOIN task_board_targets b ON b.task_id=p.id
		WHERE p.id=? AND p.actor=? AND p.kind='case-plan' AND b.serial=?
		AND json_extract(p.result,'$.report[#-1].plan_id')=?
		AND json_extract(p.result,'$.report[#-1].target_id')=?
		AND json_extract(p.result,'$.report[#-1].target_generation')=?
		AND json_extract(p.result,'$.report[#-1].attempts[#-1].channel')='flash'
		AND json_extract(p.result,'$.report[#-1].attempts[#-1].request_id')=?`,
		parts[1], actor, d.Serial, d.PlanID, d.TargetID, d.Generation, request).Scan(&state, &cancelled)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if cancelled {
		return &QueueFailure{409, "task cancelled"}
	}
	if state != "running" {
		return flashExecuteStale
	}
	return nil
}

func acceptFlashExecute(ctx context.Context, tx *sql.Tx, req flashPrepareRequest, now float64) (flashPrepareReply, error) {
	original, err := findFlashExecuteRequest(ctx, tx, req)
	if err != nil {
		return flashPrepareReply{}, err
	}
	replayed := original != nil
	if replayed {
		return flashPrepareReply{TaskID: original, Replayed: &replayed}, nil
	}
	if !taskReceiptID.MatchString(req.TargetID) || !taskReceiptID.MatchString(req.Generation) ||
		!validRegistrySerial(req.Serial) || !taskReceiptID.MatchString(req.PlanID) ||
		!desktopDigest.MatchString(req.PlanDigest) || req.BindingRevision < 1 || len(req.ClientID) > 80 {
		return flashPrepareReply{}, flashExecuteInvalid
	}
	d := flashExecuteBinding{Marker: flashExecuteMarker, Attempt: req.TaskID, Serial: req.Serial,
		TargetID: req.TargetID, Generation: req.Generation, PlanID: req.PlanID, PlanDigest: req.PlanDigest,
		Revision: req.BindingRevision, AdmittedAt: now, Cleanup: true}
	if err := checkCasePlanFlash(ctx, tx, req.Actor, req.RequestID, d); err != nil {
		return flashPrepareReply{}, err
	}
	attachment := d.attachment(req, req.ClientID)
	d.Endpoint, d.USBFingerprint, err = flashExecuteTarget(ctx, tx, attachment)
	if err != nil {
		return flashPrepareReply{}, err
	}
	if req.Selector != "" {
		expected, err := flashExecuteFingerprint(req.Selector)
		if err != nil || expected != d.USBFingerprint {
			return flashPrepareReply{}, flashExecuteStale
		}
	}
	plan, _, err := readyFlashPlan(ctx, tx, &d, req.Actor)
	if err != nil {
		return flashPrepareReply{}, err
	}
	if err := permitProbeBoard(ctx, tx, attachment, now); err != nil {
		return flashPrepareReply{}, err
	}
	if err := boardLeaseIdle(ctx, tx, d.Serial); err != nil {
		return flashPrepareReply{}, err
	}
	if err := flashEndpointAvailable(ctx, tx, d.Endpoint, req.TaskID); err != nil {
		return flashPrepareReply{}, err
	}
	details := make(map[string]json.RawMessage)
	if !mergeFlashExecuteFields(req.Details, details, "plan retain_backup temporary_snapshot") {
		return flashPrepareReply{}, flashExecuteInvalid
	}
	if len(details["plan"]) == 0 {
		return flashPrepareReply{}, flashExecuteInvalid
	}
	var retainBackup bool
	if raw, ok := details["retain_backup"]; ok && (json.Unmarshal(raw, &retainBackup) != nil || string(raw) == "null") {
		return flashPrepareReply{}, flashExecuteInvalid
	}
	if raw, ok := details["temporary_snapshot"]; ok && string(raw) != "false" && string(raw) != "true" {
		return flashPrepareReply{}, flashExecuteInvalid
	}
	if plan.Intent.MediaID != "" {
		if retainBackup || string(details["temporary_snapshot"]) == "true" {
			return flashPrepareReply{}, flashExecuteInvalid
		}
		details["requested_media"] = plan.cardReceipt()
	}
	if retainBackup && plan.Workspace == "" {
		return flashPrepareReply{}, flashExecuteStale
	}
	for key, value := range map[string]any{
		"workspace": plan.Workspace, "source_workspaces": plan.SourceWorkspaces, "executor": "auto-" + d.TargetID,
		"write_result": "not-started", "verify_result": "not-started", "boot_result": "not-requested",
		"requested_verification": plan.Intent.Verify,
	} {
		details[key], _ = json.Marshal(value)
	}
	if err := mergeFlashExecuteBinding(details, d); err != nil {
		return flashPrepareReply{}, err
	}
	encoded, err := encodeFlashExecuteDetails(details)
	if err != nil {
		return flashPrepareReply{}, err
	}
	if err := reserveFlashAttempt(ctx, tx, req, d.resources(), "checking-image", encoded, now); err != nil {
		return flashPrepareReply{}, err
	}
	if plan.Intent.ResetAfter || d.WorkspaceBootROM {
		if err := claimUSBEnumeration(ctx, tx, req.TaskID, "", false, now); err != nil {
			return flashPrepareReply{}, err
		}
	}
	return flashPrepareReply{TaskID: &req.TaskID, Replayed: &replayed}, nil
}

func readReadyFlashPlan(ctx context.Context, tx *sql.Tx, req flashPrepareRequest, now float64) (flashPrepareReply, error) {
	if !taskReceiptID.MatchString(req.PlanID) || !taskReceiptID.MatchString(req.TargetID) ||
		!taskReceiptID.MatchString(req.Generation) || !validRegistrySerial(req.Serial) {
		return flashPrepareReply{}, flashExecuteInvalid
	}
	d := flashExecuteBinding{PlanID: req.PlanID, AdmittedAt: now, Serial: req.Serial, TargetID: req.TargetID,
		Generation: req.Generation, Revision: req.BindingRevision}
	_, fingerprint, err := flashExecuteTarget(ctx, tx, d.attachment(req, req.ClientID))
	if err != nil {
		return flashPrepareReply{}, err
	}
	d.USBFingerprint = fingerprint
	_, raw, err := readyFlashPlan(ctx, tx, &d, req.Actor)
	if err != nil {
		return flashPrepareReply{}, err
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(raw, &document); err != nil {
		return flashPrepareReply{}, err
	}
	document["plan_id"], _ = json.Marshal(d.PlanID)
	document["digest"], _ = json.Marshal(d.PlanDigest)
	result, err := json.Marshal(document)
	return flashPrepareReply{Plan: result}, err
}

func readFlashExecute(ctx context.Context, tx *sql.Tx, id, actor string) (flashExecuteBinding, map[string]json.RawMessage, string, string, bool, error) {
	var d flashExecuteBinding
	var state, client, encoded string
	var cancelled, matches bool
	err := tx.QueryRowContext(ctx, `SELECT t.state,t.client_id,t.cancel_requested,d.document,
		(SELECT count(*) FROM task_flash_targets WHERE task_id=t.id)=1 AND
		EXISTS(SELECT 1 FROM task_flash_targets WHERE task_id=t.id AND
			target_id=json_extract(d.document,'$.target_id') AND generation=json_extract(d.document,'$.target_generation')) AND
		(SELECT count(*) FROM task_board_targets WHERE task_id=t.id)=1 AND
		EXISTS(SELECT 1 FROM task_board_targets WHERE task_id=t.id AND serial=json_extract(d.document,'$.request_serial'))
		FROM tasks t JOIN flash_details d ON t.id=d.task_id WHERE t.id=? AND t.kind='flash' AND (?='' OR t.actor=?)`, id, actor, actor).
		Scan(&state, &client, &cancelled, &encoded, &matches)
	if errors.Is(err, sql.ErrNoRows) {
		err = &QueueFailure{404, "task not found"}
	}
	var details map[string]json.RawMessage
	if err == nil && (!matches || json.Unmarshal([]byte(encoded), &d) != nil || !d.valid(id) ||
		json.Unmarshal([]byte(encoded), &details) != nil) {
		err = flashExecuteStale
	}
	return d, details, state, client, cancelled, err
}

func encodeFlashExecuteDetails(details map[string]json.RawMessage) (string, error) {
	raw, err := json.Marshal(details)
	if len(raw) > 65536 {
		return "", flashExecuteTooLarge
	}
	return string(raw), err
}

func mergeFlashExecuteBinding(details map[string]json.RawMessage, d flashExecuteBinding) error {
	raw, err := json.Marshal(d)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, &details)
}

func saveFlashExecute(ctx context.Context, tx *sql.Tx, d flashExecuteBinding, details map[string]json.RawMessage) error {
	if err := mergeFlashExecuteBinding(details, d); err != nil {
		return err
	}
	encoded, err := encodeFlashExecuteDetails(details)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE flash_details SET document=? WHERE task_id=?", encoded, d.Attempt)
	return err
}

func safeFlashExecuteValue(raw json.RawMessage) bool {
	var decoded any
	if json.Unmarshal(raw, &decoded) != nil {
		return false
	}
	var safe func(any) bool
	safe = func(value any) bool {
		switch item := value.(type) {
		case map[string]any:
			for field, nested := range item {
				switch strings.ReplaceAll(strings.ToLower(field), "-", "_") {
				case "password", "ssh_password", "token", "authorization", "cookie", "client_secret", "private_key":
					return false
				}
				if !safe(nested) {
					return false
				}
			}
		case []any:
			for _, nested := range item {
				if !safe(nested) {
					return false
				}
			}
		}
		return true
	}
	return safe(decoded)
}

func mergeFlashExecuteFields(raw json.RawMessage, dest map[string]json.RawMessage, keys string) bool {
	if len(raw) == 0 {
		return true
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return false
	}
	allowed := strings.Fields(keys)
	for key, value := range fields {
		if !slices.Contains(allowed, key) || !safeFlashExecuteValue(value) {
			return false
		}
		dest[key] = value
	}
	return true
}

func flashExecuteDetailsString(details map[string]json.RawMessage, key string) string {
	var value string
	_ = json.Unmarshal(details[key], &value)
	return value
}

func updateFlashExecuteDetails(ctx context.Context, tx *sql.Tx, req flashPrepareRequest, d flashExecuteBinding,
	details map[string]json.RawMessage) error {
	const resultKeys = "ok write_result ec_result verify_result boot_result written_bytes verified_bytes readback_bytes verification_scope component_results system_os"
	patch := make(map[string]json.RawMessage)
	allowed := resultKeys + " write_inspection payload_candidates nor_before nor_after nor_after_unavailable can_skip_verification recovery_required"
	if d.SelectionWorkspace && !d.Issued {
		allowed += " workspace storage_inventory preview_progress"
	}
	if !mergeFlashExecuteFields(req.Details, patch, allowed) {
		return flashExecuteInvalid
	}
	if d.WorkspaceBootROM && len(patch["nor_before"]) != 0 {
		return flashExecuteStale
	}
	if path, present := patch["workspace"]; present {
		var workspace string
		if json.Unmarshal(path, &workspace) != nil || !validFlashPreviewWorkspace(workspace) ||
			d.WorkspaceBootROM && d.LoaderIssued && workspace != flashExecuteDetailsString(details, "workspace") {
			return flashExecuteInvalid
		}
	}
	delete(patch, "recovery_required")
	if !d.Issued {
		write := flashExecuteDetailsString(patch, "write_result")
		if write != "" && write != "not-started" {
			return flashExecuteStale
		}
	}
	for key, value := range patch {
		details[key] = value
	}
	return saveFlashExecute(ctx, tx, d, details)
}

func recordFlashExecuteProgress(ctx context.Context, tx *sql.Tx, id string, raw json.RawMessage, now float64) error {
	var progress struct {
		Phase string `json:"phase"`
		Done  *int64 `json:"done"`
		Total *int64 `json:"total"`
	}
	if !mergeFlashExecuteFields(raw, make(map[string]json.RawMessage),
		"phase done total storage component partition partition_done partition_total step_started_ms bytes_per_second") ||
		json.Unmarshal(raw, &progress) != nil || progress.Phase == "" || len(progress.Phase) > 120 ||
		progress.Done == nil || progress.Total == nil || *progress.Done < 0 || *progress.Total < 0 ||
		*progress.Done > *progress.Total && !(*progress.Total == 0 && progress.Phase == "reading-system-metadata") {
		return flashExecuteInvalid
	}
	_, err := tx.ExecContext(ctx, "UPDATE tasks SET progress=?,updated=? WHERE id=?", string(raw), now, id)
	return err
}

func issueFlashExecute(ctx context.Context, tx *sql.Tx, req flashPrepareRequest, d flashExecuteBinding,
	details map[string]json.RawMessage, client string, now float64) error {
	if d.Issued || d.WorkspaceBootROM && !d.LoaderObserved {
		return flashExecuteStale
	}
	// The worker only carries its task ID. Use the admission's request ID.
	var request string
	if err := tx.QueryRowContext(ctx, "SELECT request_id FROM flash_requests WHERE task_id=? AND actor=?", d.Attempt, req.Actor).Scan(&request); err != nil {
		return err
	}
	if err := checkCasePlanFlash(ctx, tx, req.Actor, request, d); err != nil {
		return err
	}
	if err := checkFlashExecuteAttachment(ctx, tx, req, d, client, now); err != nil {
		return err
	}
	plan, _, err := readyFlashPlan(ctx, tx, &d, req.Actor)
	if err != nil {
		return err
	}
	if err := verifyFlashExecuteClaims(ctx, tx, d.Attempt, plan); err != nil {
		return err
	}
	d.Issued, d.Cleanup = true, false
	details["write_result"] = json.RawMessage(`"running"`)
	if err := saveFlashExecute(ctx, tx, d, details); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE tasks SET result=json_set(result,'$._task_outcome','issued','$.write_result','running'),
		updated=? WHERE id=?`, now, d.Attempt); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO events(serial,ts,actor,action,detail)
		VALUES(?,?,?,'flash-start',?)`, d.Serial, now, req.Actor, d.Attempt)
	return err
}

func claimedFlashExecuteArtifacts(ctx context.Context, tx *sql.Tx, id string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, "SELECT id FROM transfer_artifacts WHERE task_id=? AND state='claimed' ORDER BY id", id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	claims := []string{}
	for rows.Next() {
		var artifactID string
		if err := rows.Scan(&artifactID); err != nil {
			return nil, err
		}
		claims = append(claims, artifactID)
	}
	return claims, rows.Err()
}

func finishFlashExecute(ctx context.Context, tx *sql.Tx, req flashPrepareRequest, d flashExecuteBinding,
	details map[string]json.RawMessage, state string, now float64) error {
	outcome := "not-issued"
	result := make(map[string]json.RawMessage)
	const resultKeys = "ok plan_id plan_digest write_result ec_result verify_result boot_result written_bytes verified_bytes readback_bytes verification_scope component_results system_os ssh_key_restore media_result"
	if !mergeFlashExecuteFields(req.Result, result, resultKeys+" recovery_required") {
		return flashExecuteInvalid
	}
	delete(result, "recovery_required")
	for _, item := range strings.Fields(resultKeys) {
		if len(result[item]) == 0 && len(details[item]) != 0 {
			result[item] = details[item]
		}
	}
	if flashExecuteDetailsString(result, "plan_id") != d.PlanID ||
		flashExecuteDetailsString(result, "plan_digest") != d.PlanDigest {
		return flashExecuteStale
	}
	write := flashExecuteDetailsString(result, "write_result")
	verify := flashExecuteDetailsString(result, "verify_result")
	if state == "completed" {
		skipped := verify == "skipped" && string(details["verify_skip_requested"]) == "true"
		if !matchesCardResult(details["requested_media"], flashExecuteDetailsString(details, "requested_verification"), result) || !d.Issued || !req.Cleanup || write != "completed" || string(result["ok"]) != "true" ||
			verify == "skipped" && !skipped ||
			flashExecuteDetailsString(details, "requested_verification") == "required" && verify != "verified" && !skipped {
			return flashExecuteStale
		}
		outcome = "acknowledged"
		if verify == "verified" {
			outcome = "verified"
		}
	} else {
		delete(result, "ok")
		delete(details, "ok")
		if d.Issued {
			outcome = "unknown"
			if state == "interrupted" || write == "" || write == "running" || write == "not-started" {
				result["write_result"] = json.RawMessage(`"unknown-or-partial"`)
			}
		} else {
			result["write_result"] = json.RawMessage(`"not-started"`)
		}
		if verify == "" || verify == "not-started" {
			result["verify_result"] = json.RawMessage(`"not-completed"`)
		}
	}
	if req.Cleanup {
		claims, err := claimedFlashExecuteArtifacts(ctx, tx, d.Attempt)
		if err != nil {
			return err
		}
		if len(claims) != 0 {
			return flashExecuteSourceChanged
		}
	}
	d.Cleanup, d.Recovery = req.Cleanup, !req.Cleanup
	for key, value := range result {
		details[key] = value
	}
	if err := saveFlashExecute(ctx, tx, d, details); err != nil {
		return err
	}
	result["_task_outcome"], _ = json.Marshal(outcome)
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE tasks SET state=?,updated=?,result=?,error=? WHERE id=?",
		state, now, string(raw), req.Error, d.Attempt); err != nil {
		return err
	}
	action := "flash-stopped"
	if state == "completed" {
		action = "flash-complete"
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO events(serial,ts,actor,action,detail)
		SELECT ?,?,actor,?,id FROM tasks WHERE id=?`, d.Serial, now, action, d.Attempt); err != nil {
		return err
	}
	return finishBoardHolds(ctx, tx, d.Attempt, now, req.Cleanup)
}

func recoverFlashExecute(ctx context.Context, tx *sql.Tx, req flashPrepareRequest, d flashExecuteBinding,
	details map[string]json.RawMessage, state string, now float64) error {
	reason := strings.TrimSpace(req.Reason)
	if !req.Stopped || req.WorkerActive || req.Attempt != d.Attempt || req.TargetID != d.TargetID ||
		!terminalForRecovery(state) || req.Generation != "" && req.Generation != d.Generation &&
		req.Generation != d.effectiveGeneration() || reason == "" ||
		len(reason) > 2048 || strings.ContainsFunc(reason, func(char rune) bool { return char < 32 || char >= 127 && char <= 159 }) {
		return flashExecuteStale
	}
	if len(details["recovery_confirmation"]) != 0 {
		holds, err := manualRecoveryHolds(ctx, tx, d.Attempt)
		if err == nil && len(holds) != 0 {
			return flashExecuteStale
		}
		return err
	}
	if !d.Recovery || d.Cleanup {
		return flashExecuteStale
	}
	if err := d.validateHolds(ctx, tx, "recovery"); err != nil {
		return err
	}
	claims, err := claimedFlashExecuteArtifacts(ctx, tx, d.Attempt)
	if err != nil {
		return err
	}
	if !slices.Equal(claims, req.Claims) {
		return flashExecuteSourceChanged
	}
	for _, artifact := range claims {
		if _, err := tx.ExecContext(ctx, `UPDATE transfer_artifacts SET state='ready',task_id=NULL,updated=?
			WHERE id=? AND task_id=? AND state='claimed'`, now, artifact, d.Attempt); err != nil {
			return err
		}
	}
	d.Cleanup, d.Recovery = true, false
	details["recovery_confirmation"], _ = json.Marshal(flashProbeRecovery{
		Attempt: d.Attempt, Reason: reason, Actor: req.Actor, At: now, Stopped: req.Stopped,
	})
	if err := saveFlashExecute(ctx, tx, d, details); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE tasks SET updated=? WHERE id=?", now, d.Attempt); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO events(serial,ts,actor,action,detail)
		VALUES(?,?,?,'flash-recovery-confirmed',?)`, d.Serial, now, req.Actor, d.Attempt+": "+reason); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "DELETE FROM flash_resource_holds WHERE task_id=? AND state='recovery'", d.Attempt)
	return err
}

func skipFlashExecuteVerification(ctx context.Context, tx *sql.Tx, req flashPrepareRequest, d flashExecuteBinding,
	details map[string]json.RawMessage, now float64) error {
	if d.K1NOROnly || req.TargetID != d.TargetID || req.Generation != d.effectiveGeneration() || !d.Issued ||
		(req.Actor != "web" && req.Serial != d.Serial) {
		return flashExecuteStale
	}
	if string(details["verify_skip_requested"]) == "true" {
		return nil
	}
	var phase sql.NullString
	if err := tx.QueryRowContext(ctx, "SELECT json_extract(progress,'$.phase') FROM tasks WHERE id=?",
		d.Attempt).Scan(&phase); err != nil {
		return err
	}
	if len(details["requested_media"]) != 0 || string(details["can_skip_verification"]) != "true" ||
		!slices.Contains([]string{"verifying", "verifying-system", "verifying-nor"}, phase.String) {
		return flashExecuteStale
	}
	details["verify_skip_requested"] = json.RawMessage(`true`)
	details["verify_skip_requested_by"], _ = json.Marshal(req.Actor)
	details["verify_skip_requested_at"], _ = json.Marshal(now)
	return saveFlashExecute(ctx, tx, d, details)
}

func flashExecuteJournal(ctx context.Context, db *sql.Conn, req flashPrepareRequest) (flashPrepareReply, error) {
	if req.Actor != "web" {
		if !boardGrantActor.MatchString(req.Actor) {
			return flashPrepareReply{}, &QueueFailure{403, "ordinary flash requires an authorized actor"}
		}
		switch req.Action {
		case "execute-accept", "execute-accept-workspace", "execute-claims", "execute-recover", "execute-skip":
			if !req.Maintainer {
				return flashPrepareReply{}, &QueueFailure{403, "ordinary flash requires a maintainer grant"}
			}
		case "execute-match", "execute-plan", "execute-check", "execute-issue",
			"execute-event", "execute-progress", "execute-details", "execute-finish",
			"execute-workspace-prepare", "execute-workspace-checkpoint", "execute-workspace-handoff",
			"execute-workspace-loader-observation", "execute-workspace-snapshot", "execute-begin-selection",
			"execute-selection-check", "execute-selection-plan", "execute-selection-load", "execute-select":
			// Lookups and updates below use the actor that started the task.
		default:
			return flashPrepareReply{}, &QueueFailure{403, "ordinary flash requires the web owner"}
		}
	}
	if req.Action != "execute-match" && req.Action != "execute-plan" && !taskReceiptID.MatchString(req.TaskID) ||
		len(req.Error) > 2048 || len(req.Selector) > 2048 || len(req.Event) > 8192 ||
		len(req.Details) > 65536 || len(req.Result) > 16384 || len(req.Progress) > 4096 || len(req.Claims) > 512 ||
		len(req.Observation) > 768<<10 ||
		len(req.PlanDocument) > maxFlashPreviewPlanBytes || len(req.LayoutDigest) > 128 {
		return flashPrepareReply{}, flashExecuteInvalid
	}
	return boardTransaction(ctx, db, func(tx *sql.Tx) (flashPrepareReply, error) {
		now := desktopJournalTime()
		switch req.Action {
		case "execute-match":
			id, err := findFlashExecuteRequest(ctx, tx, req)
			return flashPrepareReply{TaskID: id}, err
		case "execute-accept":
			return acceptFlashExecute(ctx, tx, req, now)
		case "execute-accept-workspace":
			return acceptExecuteWorkspace(ctx, tx, req, now)
		case "execute-plan":
			return readReadyFlashPlan(ctx, tx, req, now)
		}
		actor := req.Actor
		if req.Actor == "web" && (req.Action == "execute-claims" || req.Action == "execute-recover") {
			actor = ""
		}
		d, details, state, client, cancelled, err := readFlashExecute(ctx, tx, req.TaskID, actor)
		if err != nil {
			return flashPrepareReply{}, err
		}
		changed := true
		reply := flashPrepareReply{Changed: &changed}
		switch req.Action {
		case "execute-claims":
			if req.Actor != "web" && req.Serial != d.Serial {
				return flashPrepareReply{}, flashExecuteStale
			}
			claims, err := claimedFlashExecuteArtifacts(ctx, tx, d.Attempt)
			return flashPrepareReply{Claims: &claims}, err
		case "execute-recover":
			if !matchesScopedFlashRecovery(req.Actor, req.Serial, req.Generation, d.Serial, d.Generation, d.effectiveGeneration()) {
				return flashPrepareReply{}, flashExecuteStale
			}
			return reply, recoverFlashExecute(ctx, tx, req, d, details, state, now)
		case "execute-select":
			if saved := details["selection_request"]; len(saved) > 0 {
				if sameFlashSelection(req, d, saved) {
					return reply, nil
				}
				return flashPrepareReply{}, flashSelectionAlreadySubmitted
			}
		}
		if state != "running" {
			return flashPrepareReply{}, flashExecuteStale
		}
		if err := d.validateHolds(ctx, tx, "active"); err != nil {
			return flashPrepareReply{}, err
		}
		if cancelled && !slices.Contains([]string{"execute-finish", "execute-details", "execute-event"}, req.Action) {
			return flashPrepareReply{}, &QueueFailure{409, "task cancelled"}
		}
		switch req.Action {
		case "execute-check":
			err = checkFlashExecuteAttachment(ctx, tx, req, d, client, now)
		case "execute-issue":
			err = issueFlashExecute(ctx, tx, req, d, details, client, now)
		case "execute-event":
			if !safeFlashExecuteValue(req.Event) {
				return flashPrepareReply{}, flashExecuteInvalid
			}
			err = appendFlashPrepareEvent(ctx, tx, d.Attempt, req.Event, now)
		case "execute-progress":
			err = recordFlashExecuteProgress(ctx, tx, d.Attempt, req.Progress, now)
		case "execute-details":
			err = updateFlashExecuteDetails(ctx, tx, req, d, details)
		case "execute-workspace-prepare":
			err = issueFlashWorkspaceLoader(ctx, tx, req, d, details, client, now)
		case "execute-workspace-checkpoint":
			err = checkFlashWorkspacePreparation(ctx, tx, req, d, client, now)
		case "execute-workspace-handoff":
			reply.Generation, err = handoffFlashWorkspaceLoader(ctx, tx, req, d, details, client, now)
		case "execute-workspace-loader-observation":
			err = publishFlashWorkspaceLoader(ctx, tx, req, d, details, client, now)
		case "execute-workspace-snapshot":
			if d.WorkspaceBootROM {
				if !d.LoaderObserved {
					return flashPrepareReply{}, flashExecuteStale
				}
				if err := checkFlashExecuteAttachment(ctx, tx, req, d, client, now); err != nil {
					return flashPrepareReply{}, err
				}
			}
			err = recordFlashWorkspaceSnapshot(ctx, tx, req, d, details)
		case "execute-begin-selection":
			reply.Deadline, err = beginFlashSelection(ctx, tx, req, d, details, client, now)
		case "execute-selection-check", "execute-selection-plan", "execute-selection-load", "execute-select":
			reply.Plan, err = applyFlashSelection(ctx, tx, req, d, details, client, now)
		case "execute-skip":
			err = skipFlashExecuteVerification(ctx, tx, req, d, details, now)
		case "execute-finish":
			next := "completed"
			if req.Cancelled {
				next = "cancelled"
			} else if req.Error != "" {
				next = "failed"
			}
			err = finishFlashExecute(ctx, tx, req, d, details, next, now)
		default:
			err = flashExecuteInvalid
		}
		return reply, err
	})
}

func restartFlashExecute(ctx context.Context, tx *sql.Tx, id string, now float64) error {
	d, details, state, _, _, err := readFlashExecute(ctx, tx, id, "")
	if err != nil {
		return err
	}
	if state != "running" {
		return flashExecuteStale
	}
	if err := d.validateHolds(ctx, tx, "active"); err != nil {
		return err
	}
	// Before dispatch, a readback or child process may still be active. Keep
	// the holds and sources until its stop is confirmed, while preserving the
	// durable fact that a write was never authorized.
	req := flashPrepareRequest{Error: interruptedReason}
	return finishFlashExecute(ctx, tx, req, d, details, "interrupted", now)
}
