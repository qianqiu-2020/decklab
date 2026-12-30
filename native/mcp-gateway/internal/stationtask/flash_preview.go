package stationtask

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
)

const flashPreviewKind = "flash-preview"
const flashPreviewMarker = "native-ready-flash-preview-v1"
const maxFlashPreviewRequestBytes = 3 << 20
const maxFlashPreviewPlanBytes = 1 << 20

var flashPreviewInvalid = &QueueFailure{400, "invalid ordinary flash preview request"}
var flashPreviewStale = &QueueFailure{409, "ordinary flash preview or attachment changed"}

type flashPreviewRequest struct {
	WorkerCapacity   *workerCapacity     `json:"worker_capacity,omitempty"`
	Action           string              `json:"action"`
	TaskID           string              `json:"task_id"`
	Actor            string              `json:"actor"`
	Maintainer       bool                `json:"maintainer"`
	ClientID         string              `json:"client_id"`
	RequestID        string              `json:"request_id"`
	InputDigest      string              `json:"input_digest"`
	Serial           string              `json:"serial"`
	TargetID         string              `json:"target_id"`
	Generation       string              `json:"generation"`
	BindingRevision  int                 `json:"binding_revision"`
	Selector         string              `json:"selector"`
	Observation      json.RawMessage     `json:"observation"`
	Inventory        json.RawMessage     `json:"inventory,omitempty"`
	Proof            *boardLeaseProof    `json:"proof"`
	Event            json.RawMessage     `json:"event"`
	Details          json.RawMessage     `json:"details"`
	Result           json.RawMessage     `json:"result"`
	PlanID           string              `json:"plan_id"`
	PlanDocument     string              `json:"plan_document"`
	Workspace        string              `json:"workspace"`
	SourceWorkspaces []string            `json:"source_workspaces"`
	Error            string              `json:"error"`
	FailureCode      string              `json:"failure_code,omitempty"`
	Cleanup          bool                `json:"cleanup"`
	Cancelled        bool                `json:"cancelled"`
	Attempt          string              `json:"attempt_id"`
	Stopped          bool                `json:"stopped"`
	WorkerActive     bool                `json:"worker_active"`
	Reason           string              `json:"reason"`
	Claims           []string            `json:"claims"`
	StreamOptions    *flashStreamOptions `json:"stream_options"`
}

// Use a separate marker so a preview cannot authorize the write-gating journal.
type flashPreviewBinding struct {
	Marker           string              `json:"native_preview"`
	Attempt          string              `json:"attempt_id"`
	Serial           string              `json:"request_serial"`
	TargetID         string              `json:"target_id"`
	Generation       string              `json:"target_generation"`
	Endpoint         string              `json:"usb_endpoint"`
	Fingerprint      string              `json:"usb_fingerprint"`
	Revision         int                 `json:"binding_revision"`
	Issued           bool                `json:"dispatch_issued"`
	Cleanup          bool                `json:"cleanup_confirmed"`
	Recovery         bool                `json:"recovery_required"`
	BootROM          bool                `json:"bootrom_preview,omitempty"`
	Chip             string              `json:"bootrom_chip,omitempty"`
	AdmittedAt       float64             `json:"reserved_at,omitempty"`
	UARTLink         json.RawMessage     `json:"prepared_uart_link,omitempty"`
	FinalGeneration  string              `json:"prepared_target_generation,omitempty"`
	FinalEndpoint    string              `json:"final_usb_endpoint,omitempty"`
	FinalFingerprint string              `json:"final_usb_fingerprint,omitempty"`
	ObservedLoader   bool                `json:"prepared_loader_observed,omitempty"`
	K1DiskLoader     bool                `json:"prepared_k1_disk_loader,omitempty"`
	Operation        string              `json:"operation,omitempty"`
	StreamOptions    *flashStreamOptions `json:"stream_options,omitempty"`
	PreparedStorage  string              `json:"prepared_system_storage,omitempty"`
	Inventory        json.RawMessage     `json:"storage_inventory,omitempty"`
	WriteResult      string              `json:"write_result,omitempty"`
}

type flashPreviewReply struct {
	TaskID     *string   `json:"task_id"`
	Replayed   *bool     `json:"replayed,omitempty"`
	Changed    *bool     `json:"changed,omitempty"`
	Claims     *[]string `json:"claims,omitempty"`
	Generation string    `json:"generation,omitempty"`
}

func (d flashPreviewBinding) valid(id string) bool {
	if d.Marker != flashPreviewMarker || d.Attempt != id || !validRegistrySerial(d.Serial) ||
		!taskReceiptID.MatchString(d.TargetID) || !taskReceiptID.MatchString(d.Generation) ||
		!validFlashPrepareEndpoint(d.Endpoint) || !desktopDigest.MatchString(d.Fingerprint) || d.Revision != 1 ||
		d.BootROM && (d.Chip != "k1" && d.Chip != "k3" || d.AdmittedAt <= 0) {
		return false
	}
	if d.StreamOptions != nil && (!d.BootROM || d.Operation != flashStreamPrepareOperation || d.WriteResult != "not-started" ||
		!d.StreamOptions.validForPreparation(d.Chip)) || d.StreamOptions == nil && d.Operation != "" {
		return false
	}
	if d.PreparedStorage != "" && (!d.ObservedLoader || d.StreamOptions == nil || !d.StreamOptions.acceptsSystemDisk(d.Chip, d.PreparedStorage)) {
		return false
	}
	if d.Chip == "k1" && d.PreparedStorage != "" {
		if !d.validK1StreamInventory(d.Inventory, d.PreparedStorage) {
			return false
		}
	} else if len(d.Inventory) != 0 {
		return false
	}
	if d.FinalGeneration == "" {
		return d.FinalEndpoint == "" && d.FinalFingerprint == "" && !d.ObservedLoader
	}
	return d.BootROM && d.Issued && d.FinalGeneration != d.Generation && taskReceiptID.MatchString(d.FinalGeneration) &&
		validFlashPrepareEndpoint(d.FinalEndpoint) && desktopDigest.MatchString(d.FinalFingerprint)
}

func validFlashPreviewQueueRow(id, document string) bool {
	var d flashPreviewBinding
	return json.Unmarshal([]byte(document), &d) == nil && d.valid(id)
}

func (d flashPreviewBinding) holds() flashPrepareDetails {
	return flashPrepareDetails{Serial: d.Serial, TargetID: d.TargetID, Endpoint: d.Endpoint, FinalEndpoint: d.FinalEndpoint,
		Attempt: d.Attempt, AdmittedAt: d.AdmittedAt}
}

func (d flashPreviewBinding) selected() (generation, endpoint, fingerprint string) {
	if d.FinalGeneration != "" {
		return d.FinalGeneration, d.FinalEndpoint, d.FinalFingerprint
	}
	return d.Generation, d.Endpoint, d.Fingerprint
}

func checkFlashPreviewAttachment(ctx context.Context, tx *sql.Tx, req flashPreviewRequest, d flashPreviewBinding,
	client string, now float64) error {
	generation, expectedEndpoint, expectedFingerprint := d.selected()
	if req.Generation != generation {
		return flashPreviewStale
	}
	probe := flashProbeRequest{Actor: req.Actor, ClientID: client, Serial: d.Serial, TargetID: d.TargetID,
		Generation: generation, Proof: req.Proof}
	attachment, endpoint, err := probeSelectedTarget(ctx, tx, probe)
	if err != nil {
		return err
	}
	var document flashPreviewTarget
	if json.Unmarshal(attachment.Document, &document) != nil {
		return flashPreviewStale
	}
	fingerprint, err := flashExecuteFingerprint(string(document.Device))
	if err != nil || endpoint != expectedEndpoint || fingerprint != expectedFingerprint {
		return flashPreviewStale
	}
	if d.BootROM && d.FinalGeneration == "" {
		if !document.bootROM() || document.Profile.Chip != d.Chip {
			return flashPreviewStale
		}
	} else if !document.ready() && !(d.BootROM && !d.ObservedLoader && document.Mode == "loader") {
		return flashPreviewStale
	}
	return permitProbeBoard(ctx, tx, probe, now)
}

func findFlashPreviewRequest(ctx context.Context, tx *sql.Tx, req flashPreviewRequest) (*string, error) {
	if !requestIDPattern.MatchString(req.RequestID) || !desktopDigest.MatchString(req.InputDigest) {
		return nil, flashPreviewInvalid
	}
	var id, digest, kind string
	err := tx.QueryRowContext(ctx, `SELECT r.task_id,r.input_digest,t.kind FROM flash_requests r
		JOIN tasks t ON r.task_id=t.id WHERE r.actor=? AND r.request_id=?`, req.Actor, req.RequestID).Scan(&id, &digest, &kind)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if digest != req.InputDigest || kind != flashPreviewKind {
		return nil, boardRequestConflict()
	}
	return &id, nil
}

func acceptFlashPreview(ctx context.Context, tx *sql.Tx, req flashPreviewRequest, now float64) (flashPreviewReply, error) {
	original, err := findFlashPreviewRequest(ctx, tx, req)
	if err != nil {
		return flashPreviewReply{}, err
	}
	replayed := original != nil
	if replayed {
		return flashPreviewReply{TaskID: original, Replayed: &replayed}, nil
	}
	if !taskReceiptID.MatchString(req.TargetID) || !taskReceiptID.MatchString(req.Generation) || !validRegistrySerial(req.Serial) ||
		len(req.ClientID) > 80 || req.BindingRevision != 1 {
		return flashPreviewReply{}, flashPreviewInvalid
	}
	probe := flashProbeRequest{Actor: req.Actor, ClientID: req.ClientID, Serial: req.Serial, TargetID: req.TargetID,
		Generation: req.Generation, Proof: req.Proof}
	attachment, endpoint, err := probeSelectedTarget(ctx, tx, probe)
	if err != nil {
		return flashPreviewReply{}, err
	}
	var document flashPreviewTarget
	if json.Unmarshal(attachment.Document, &document) != nil || !document.ready() && !document.bootROM() {
		return flashPreviewReply{}, flashPreviewStale
	}
	fingerprint, err := flashExecuteFingerprint(string(document.Device))
	if err != nil {
		return flashPreviewReply{}, err
	}
	observed, err := flashExecuteFingerprint(req.Selector)
	if err != nil || observed != fingerprint {
		return flashPreviewReply{}, flashPreviewStale
	}
	if err := permitProbeBoard(ctx, tx, probe, now); err != nil {
		return flashPreviewReply{}, err
	}
	if err := boardLeaseIdle(ctx, tx, req.Serial); err != nil {
		return flashPreviewReply{}, err
	}
	if err := flashEndpointAvailable(ctx, tx, endpoint, req.TaskID); err != nil {
		return flashPreviewReply{}, err
	}
	d := flashPreviewBinding{Marker: flashPreviewMarker, Attempt: req.TaskID, Serial: req.Serial, TargetID: req.TargetID,
		Generation: req.Generation, Endpoint: endpoint, Fingerprint: fingerprint, Revision: req.BindingRevision}
	if document.bootROM() {
		d.BootROM, d.Chip, d.AdmittedAt = true, document.Profile.Chip, now
		d.UARTLink = document.UARTLink
	}
	phase := "checking-upload"
	if req.StreamOptions != nil {
		if !d.BootROM {
			return flashPreviewReply{}, flashStreamPrepareDevice
		}
		if !req.StreamOptions.validForPreparation(d.Chip) {
			return flashPreviewReply{}, flashStreamInvalid
		}
		d.Operation, d.StreamOptions = flashStreamPrepareOperation, req.StreamOptions
		d.WriteResult, phase = "not-started", "preparing-loader"
	}
	var intent json.RawMessage
	if len(req.Details) != 0 {
		if d.BootROM || req.StreamOptions != nil {
			return flashPreviewReply{}, flashPreviewInvalid
		}
		intent, err = initialCardIntent(req.Details, attachment.Document, document.Profile.Chip, d.Serial, d.Generation)
		if err != nil {
			return flashPreviewReply{}, err
		}
	}
	details, err := json.Marshal(struct {
		flashPreviewBinding
		Intent json.RawMessage `json:"preview_intent,omitempty"`
	}{d, intent})
	if err != nil {
		return flashPreviewReply{}, err
	}
	for _, entry := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO tasks VALUES(?,'flash-preview',?,?,'running',json_object('phase',?),
			'{"_task_outcome":"not-issued"}','',?,?,0)`, []any{req.TaskID, req.Actor, req.ClientID, phase, now, now}},
		{"INSERT INTO task_flash_targets VALUES(?,?,?)", []any{req.TaskID, d.TargetID, d.Generation}},
		{"INSERT INTO task_board_targets VALUES(?,?)", []any{req.TaskID, d.Serial}},
		{"INSERT INTO flash_requests VALUES(?,?,?,?)", []any{req.Actor, req.RequestID, req.InputDigest, req.TaskID}},
		{"INSERT INTO flash_details VALUES(?,?,0)", []any{req.TaskID, string(details)}},
	} {
		if _, err := tx.ExecContext(ctx, entry.sql, entry.args...); err != nil {
			return flashPreviewReply{}, err
		}
	}
	for _, resource := range d.holds().resources() {
		if _, err := tx.ExecContext(ctx, "INSERT INTO flash_resource_holds VALUES(?,?,'active',?)", resource, req.TaskID, now); err != nil {
			return flashPreviewReply{}, err
		}
	}
	if d.BootROM || req.StreamOptions != nil {
		if err := claimUSBEnumeration(ctx, tx, req.TaskID, "", false, now); err != nil {
			return flashPreviewReply{}, err
		}
	}
	return flashPreviewReply{TaskID: &req.TaskID, Replayed: &replayed}, nil
}

func readFlashPreview(ctx context.Context, tx *sql.Tx, id, actor string) (flashPreviewBinding, map[string]json.RawMessage, string, string, bool, error) {
	var d flashPreviewBinding
	var document, state, client string
	var cancelled bool
	err := tx.QueryRowContext(ctx, `SELECT d.document,t.state,t.client_id,t.cancel_requested FROM tasks t
		JOIN flash_details d ON t.id=d.task_id WHERE t.id=? AND t.kind='flash-preview' AND (?='' OR t.actor=?)`, id, actor, actor).
		Scan(&document, &state, &client, &cancelled)
	if errors.Is(err, sql.ErrNoRows) {
		err = &QueueFailure{404, "task not found"}
	}
	if err != nil {
		return d, nil, "", "", false, err
	}
	fields := make(map[string]json.RawMessage)
	if json.Unmarshal([]byte(document), &d) != nil || !d.valid(id) || json.Unmarshal([]byte(document), &fields) != nil {
		return d, nil, "", "", false, flashPreviewStale
	}
	var attached bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM task_flash_targets WHERE task_id=? AND target_id=? AND generation=?)
		AND EXISTS(SELECT 1 FROM task_board_targets WHERE task_id=? AND serial=?)`,
		id, d.TargetID, d.Generation, id, d.Serial).Scan(&attached)
	if err == nil && !attached {
		err = flashPreviewStale
	}
	return d, fields, state, client, cancelled, err
}

func saveFlashPreview(ctx context.Context, tx *sql.Tx, d flashPreviewBinding, fields map[string]json.RawMessage) error {
	binding, err := json.Marshal(d)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(binding, &fields); err != nil {
		return err
	}
	document, err := encodeFlashExecuteDetails(fields)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE flash_details SET document=? WHERE task_id=?", document, d.Attempt)
	return err
}

func validFlashPreviewWorkspace(workspace string) bool {
	return workspace == "" || len(workspace) <= 2048 && filepath.IsAbs(workspace) && filepath.Clean(workspace) == workspace &&
		!strings.ContainsRune(workspace, 0)
}

func updateFlashPreviewDetails(fields map[string]json.RawMessage, raw json.RawMessage) error {
	patch := make(map[string]json.RawMessage)
	if !mergeFlashExecuteFields(raw, patch, "preview_intent preview_source preview_firmware preview_progress workspace source_workspaces") {
		return flashPreviewInvalid
	}
	var workspace string
	if value, ok := patch["workspace"]; ok && (json.Unmarshal(value, &workspace) != nil || !validFlashPreviewWorkspace(workspace)) {
		return flashPreviewInvalid
	}
	var sources []string
	if value, ok := patch["source_workspaces"]; ok && (json.Unmarshal(value, &sources) != nil || len(sources) > 128 ||
		slices.ContainsFunc(sources, func(path string) bool { return path == "" || !validFlashPreviewWorkspace(path) })) {
		return flashPreviewInvalid
	}
	for key, value := range patch {
		fields[key] = value
	}
	return nil
}

func insertFlashPreviewPlan(ctx context.Context, tx *sql.Tx, req flashPreviewRequest, d flashPreviewBinding,
	fields, result map[string]json.RawMessage, now float64) error {
	generation, _, fingerprint := d.selected()
	var plan flashExecutePlan
	if !taskReceiptID.MatchString(req.PlanID) || len(req.PlanDocument) == 0 || len(req.PlanDocument) > maxFlashPreviewPlanBytes ||
		!safeFlashExecuteValue(json.RawMessage(req.PlanDocument)) || json.Unmarshal([]byte(req.PlanDocument), &plan) != nil ||
		plan.Actor != req.Actor || plan.Serial != d.Serial || plan.TargetID != d.TargetID || plan.Generation != generation ||
		plan.Revision != d.Revision || !desktopDigest.MatchString(plan.BindingDigest) || plan.RequiresPrepare == nil || *plan.RequiresPrepare ||
		plan.SelectionTask != "" || !plan.readyForPreview() ||
		len(plan.ExecutorPlan.Writes) == 0 || !plan.validMode(ctx, tx, []byte(req.PlanDocument)) ||
		plan.Intent.Mode == "partitions" && len(plan.Intent.Selections) == 0 || !artifactID.MatchString(plan.Intent.Artifact) ||
		plan.Intent.Firmware != "" && !artifactID.MatchString(plan.Intent.Firmware) || !validFlashPreviewWorkspace(plan.Workspace) ||
		len(plan.SourceWorkspaces) > 128 || slices.ContainsFunc(plan.SourceWorkspaces, func(path string) bool {
		return path == "" || !validFlashPreviewWorkspace(path)
	}) {
		return flashPreviewStale
	}
	if d.BootROM || len(plan.ExecutionDevice) != 0 && string(plan.ExecutionDevice) != "null" {
		observed, err := flashExecuteFingerprint(string(plan.ExecutionDevice))
		if err != nil || observed != fingerprint {
			return flashPreviewStale
		}
	}
	if err := verifyFlashExecuteClaims(ctx, tx, d.Attempt, plan); err != nil {
		return err
	}
	hash := sha256.Sum256([]byte(req.PlanDocument))
	digest := hex.EncodeToString(hash[:])
	var public struct {
		ID         string `json:"id"`
		PlanID     string `json:"plan_id"`
		Digest     string `json:"digest"`
		Revision   int    `json:"binding_revision"`
		TargetID   string `json:"target_id"`
		Generation string `json:"target_generation"`
	}
	if string(result["ok"]) != "true" || string(result["requires_prepare"]) != "false" ||
		json.Unmarshal(result["plan"], &public) != nil || public.ID != req.PlanID || public.PlanID != req.PlanID ||
		public.Digest != digest || public.Revision != d.Revision || public.TargetID != d.TargetID || public.Generation != generation {
		return flashPreviewInvalid
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO flash_plans VALUES(?,?,?,?,?,?,?)", req.PlanID, req.Actor,
		d.Serial, digest, req.PlanDocument, now, d.TargetID); err != nil {
		return err
	}
	fields["plan_id"], _ = json.Marshal(req.PlanID)
	fields["plan_digest"], _ = json.Marshal(digest)
	fields["workspace"], _ = json.Marshal(plan.Workspace)
	fields["source_workspaces"], _ = json.Marshal(plan.SourceWorkspaces)
	return nil
}

func releaseFlashPreviewClaims(ctx context.Context, tx *sql.Tx, attempt string, now float64) error {
	_, err := tx.ExecContext(ctx, `UPDATE transfer_artifacts SET state='ready',task_id=NULL,updated=?
		WHERE task_id=? AND state='claimed'`, now, attempt)
	return err
}

// Only stable, reviewed executor codes belong in the public preview receipt.
// Keep the diagnostic reference but never copy USB or host text from events.
func previewFailureHint(code string) string {
	switch code {
	case "system-disk-selection-required":
		return "无法自动选盘。请读取磁盘列表，选择目标系统盘后重新预览。"
	case "system-disk-unavailable":
		return "所选系统盘不可用，请核对板卡的存储连接和盘号。"
	case "nor-storage-unavailable":
		return "无法核实板载 NOR 或分区布局，未开始刷写。请核对板卡和固件。只更新系统时，可选「仅刷系统盘」重新预览。"
	case "ec-target-unavailable":
		return "无法核实 EC 固件适用的板型，未开始刷写。请核对板卡型号和配套固件。"
	case "verify-unavailable":
		return "当前加载器或目标存储不支持所需的回读校验。未开始刷写。请换用支持回读的加载器或目标存储后重新预览。"
	case "capacity-mismatch":
		return "请核对镜像与目标盘的容量和扇区大小。"
	case "target-changed":
		return "目标设备或存储布局已变化，请核对板卡和 USB 连接。"
	}
	return ""
}

func finishFlashPreview(ctx context.Context, tx *sql.Tx, req flashPreviewRequest, d flashPreviewBinding,
	fields map[string]json.RawMessage, state string, now float64) error {
	result := make(map[string]json.RawMessage)
	outcome := "not-issued"
	if d.Issued {
		outcome = "unknown"
	}
	if d.StreamOptions != nil {
		result["write_result"] = json.RawMessage(`"not-started"`)
	} else if state == "failed" {
		if hint := previewFailureHint(req.FailureCode); hint != "" {
			fields["error_code"], _ = json.Marshal(req.FailureCode)
			req.Error = hint + " " + req.Error
		}
	}
	if state == "completed" {
		if !d.Issued || d.BootROM && !d.ObservedLoader || !req.Cleanup {
			return flashPreviewInvalid
		}
		if d.StreamOptions != nil {
			if err := completeBootROMStreamPreparation(req, &d, result); err != nil {
				return err
			}
		} else {
			if !mergeFlashExecuteFields(req.Result, result, "ok plan requires_prepare inspection pending_checks") {
				return flashPreviewInvalid
			}
			if err := insertFlashPreviewPlan(ctx, tx, req, d, fields, result, now); err != nil {
				return err
			}
		}
		outcome = "observed"
	} else if req.Workspace != "" || len(req.SourceWorkspaces) > 0 {
		patch, err := json.Marshal(map[string]any{"workspace": req.Workspace, "source_workspaces": req.SourceWorkspaces})
		if err != nil {
			return err
		}
		if err := updateFlashPreviewDetails(fields, patch); err != nil {
			return err
		}
	}
	d.Cleanup, d.Recovery = req.Cleanup, !req.Cleanup
	if err := saveFlashPreview(ctx, tx, d, fields); err != nil {
		return err
	}
	result["_task_outcome"], _ = json.Marshal(outcome)
	document, err := json.Marshal(result)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE tasks SET state=?,result=?,updated=?,error=? WHERE id=?",
		state, string(document), now, req.Error, d.Attempt); err != nil {
		return err
	}
	if req.Cleanup {
		if err := releaseFlashPreviewClaims(ctx, tx, d.Attempt, now); err != nil {
			return err
		}
	}
	return finishBoardHolds(ctx, tx, d.Attempt, now, req.Cleanup)
}

func recoverFlashPreview(ctx context.Context, tx *sql.Tx, req flashPreviewRequest, d flashPreviewBinding,
	fields map[string]json.RawMessage, state string, now float64) error {
	reason := strings.TrimSpace(req.Reason)
	if !req.Stopped || req.WorkerActive || !terminalForRecovery(state) || req.Attempt != d.Attempt || req.TargetID != d.TargetID ||
		req.Generation != "" && req.Generation != d.Generation && req.Generation != d.FinalGeneration || reason == "" || len(reason) > 2048 ||
		strings.ContainsFunc(reason, func(r rune) bool { return r < 32 || r >= 127 && r <= 159 }) {
		return flashPreviewStale
	}
	if d.Cleanup && !d.Recovery && len(fields["recovery_confirmation"]) != 0 {
		return nil
	}
	if !d.Recovery || d.Cleanup {
		return flashPreviewStale
	}
	if err := d.holds().validateHolds(ctx, tx, "recovery"); err != nil {
		return err
	}
	claims, err := claimedFlashExecuteArtifacts(ctx, tx, d.Attempt)
	if err != nil {
		return err
	}
	if !slices.Equal(claims, req.Claims) {
		return flashExecuteSourceChanged
	}
	if err := releaseFlashPreviewClaims(ctx, tx, d.Attempt, now); err != nil {
		return err
	}
	d.Cleanup, d.Recovery = true, false
	fields["recovery_confirmation"], _ = json.Marshal(flashProbeRecovery{Attempt: d.Attempt, Actor: req.Actor,
		Reason: reason, At: now, Stopped: true})
	if err := saveFlashPreview(ctx, tx, d, fields); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO events(serial,ts,actor,action,detail)
		VALUES(?,?,?,'flash-recovery-confirmed',?)`, d.Serial, now, req.Actor, d.Attempt+": "+reason); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE tasks SET updated=? WHERE id=?", now, d.Attempt); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "DELETE FROM flash_resource_holds WHERE task_id=? AND state='recovery'", d.Attempt)
	return err
}

func flashPreviewJournal(ctx context.Context, db *sql.Conn, req flashPreviewRequest) (flashPreviewReply, error) {
	privileged := req.Action == "accept" || req.Action == "claims" || req.Action == "recover"
	if req.Actor != "web" && (!boardGrantActor.MatchString(req.Actor) || privileged && !req.Maintainer) {
		return flashPreviewReply{}, &QueueFailure{403, "ordinary flash preview requires the web owner"}
	}
	if req.Action != "match" && !taskReceiptID.MatchString(req.TaskID) || len(req.Error) > 2048 || len(req.Selector) > 2048 ||
		len(req.Event) > 8192 || len(req.Details) > 65536 || len(req.Result) > 256<<10 || len(req.Claims) > 512 ||
		len(req.PlanDocument) > maxFlashPreviewPlanBytes || len(req.Observation) > 768<<10 || len(req.Inventory) > 64<<10 {
		return flashPreviewReply{}, flashPreviewInvalid
	}
	return boardTransaction(ctx, db, func(tx *sql.Tx) (flashPreviewReply, error) {
		now := desktopJournalTime()
		switch req.Action {
		case "match":
			id, err := findFlashPreviewRequest(ctx, tx, req)
			return flashPreviewReply{TaskID: id}, err
		case "accept":
			return acceptFlashPreview(ctx, tx, req, now)
		}
		actor := req.Actor
		if req.Actor == "web" && (req.Action == "claims" || req.Action == "recover") {
			actor = "" // The station owner can reconcile a stopped delegated task.
		}
		d, fields, state, client, cancelled, err := readFlashPreview(ctx, tx, req.TaskID, actor)
		if err != nil {
			return flashPreviewReply{}, err
		}
		changed := true
		reply := flashPreviewReply{Changed: &changed}
		switch req.Action {
		case "claims":
			if req.Actor != "web" && req.Serial != d.Serial {
				return flashPreviewReply{}, flashPreviewStale
			}
			claims, err := claimedFlashExecuteArtifacts(ctx, tx, req.TaskID)
			return flashPreviewReply{Claims: &claims}, err
		case "recover":
			if !matchesScopedFlashRecovery(req.Actor, req.Serial, req.Generation, d.Serial, d.Generation, d.FinalGeneration) {
				return flashPreviewReply{}, flashPreviewStale
			}
			return reply, recoverFlashPreview(ctx, tx, req, d, fields, state, now)
		}
		if state != "running" {
			return flashPreviewReply{}, flashPreviewStale
		}
		if err := d.holds().validateHolds(ctx, tx, "active"); err != nil {
			return flashPreviewReply{}, err
		}
		if cancelled && (req.Action == "check" || req.Action == "issue" || req.Action == "handoff" || req.Action == "loader-observation") {
			return flashPreviewReply{}, &QueueFailure{409, "task cancelled"}
		}
		switch req.Action {
		case "check":
			err = checkFlashPreviewAttachment(ctx, tx, req, d, client, now)
		case "issue":
			if d.Issued {
				return flashPreviewReply{}, flashPreviewStale
			}
			if err = checkFlashPreviewAttachment(ctx, tx, req, d, client, now); err != nil {
				return flashPreviewReply{}, err
			}
			d.Issued = true
			if err = saveFlashPreview(ctx, tx, d, fields); err == nil {
				_, err = tx.ExecContext(ctx, `UPDATE tasks SET result=json_set(result,'$._task_outcome','issued'),updated=? WHERE id=?`, now, req.TaskID)
			}
		case "handoff":
			reply.Generation, err = handoffFlashPreview(ctx, tx, req, d, fields, client, now)
		case "loader-observation":
			err = recordFlashPreviewLoader(ctx, tx, req, d, fields, client, now)
		case "event":
			if !safeFlashExecuteValue(req.Event) {
				return flashPreviewReply{}, flashPreviewInvalid
			}
			err = appendFlashPrepareEvent(ctx, tx, req.TaskID, req.Event, now)
		case "details":
			if err = updateFlashPreviewDetails(fields, req.Details); err == nil {
				err = saveFlashPreview(ctx, tx, d, fields)
			}
		case "finish":
			nextState := "completed"
			if req.Cancelled || cancelled && req.Error == "" {
				nextState = "cancelled"
				if req.Error == "" {
					req.Error = "task cancelled"
				}
			} else if req.Error != "" {
				nextState = "failed"
			} else {
				if err = checkFlashPreviewAttachment(ctx, tx, req, d, client, now); err != nil {
					var failure *QueueFailure
					if !errors.As(err, &failure) {
						return flashPreviewReply{}, err
					}
					nextState, req.Error = "failed", failure.Detail
				}
			}
			err = finishFlashPreview(ctx, tx, req, d, fields, nextState, now)
		default:
			return flashPreviewReply{}, flashPreviewInvalid
		}
		return reply, err
	})
}

func restartFlashPreview(ctx context.Context, tx *sql.Tx, id string, now float64) error {
	d, fields, state, _, _, err := readFlashPreview(ctx, tx, id, "")
	if err != nil {
		return err
	}
	if state != "running" {
		return flashPreviewStale
	}
	if err := d.holds().validateHolds(ctx, tx, "active"); err != nil {
		return err
	}
	// The host-side image-plan child can be running before the live USB probe issues.
	return finishFlashPreview(ctx, tx, flashPreviewRequest{Error: interruptedReason}, d, fields, "interrupted", now)
}
