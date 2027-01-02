package stationtask

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/strictjson"
)

const imagePrepareKind = "image-prepare"
const imagePrepareTarget = "image-prepare:"
const imageCacheResource = "flash-image:"
const imageWorkspaceTarget = "image-workspace:"

var (
	badImagePrepare   = &QueueFailure{400, "invalid image preparation request"}
	staleImagePrepare = &QueueFailure{409, "image preparation task or artifact changed"}
)

type imagePrepareRequest struct {
	desktopAdmission
	LibraryOwner  bool            `json:"-"`
	TrackedWorker bool            `json:"-"`
	RetryOf       string          `json:"-"`
	Action        string          `json:"action"`
	Event         string          `json:"event"`
	TaskID        string          `json:"task_id"`
	ArtifactID    string          `json:"artifact_id"`
	CacheDigest   string          `json:"cache_digest"`
	AttemptID     string          `json:"attempt_id"`
	Workspace     string          `json:"workspace"`
	Error         string          `json:"error"`
	Reason        string          `json:"reason"`
	Cancelled     bool            `json:"cancelled"`
	Entered       bool            `json:"entered"`
	Stopped       bool            `json:"stopped"`
	Result        json.RawMessage `json:"result"`
	Progress      json.RawMessage `json:"progress"`
}

type imagePrepareReply struct {
	TaskID   *string             `json:"task_id,omitempty"`
	Replayed bool                `json:"replayed"`
	Changed  bool                `json:"changed"`
	Cache    *imageCacheSnapshot `json:"cache,omitempty"`
}

type imagePrepareDetails struct {
	TrackedWorker        bool                      `json:"tracked_worker,omitempty"`
	RetryOf              string                    `json:"retry_of,omitempty"`
	PreviewProgress      json.RawMessage           `json:"preview_progress,omitempty"`
	NativeImagePrepare   bool                      `json:"native_image_prepare"`
	AttemptID            string                    `json:"attempt_id"`
	Operation            string                    `json:"operation"`
	ArtifactID           string                    `json:"artifact_id"`
	OutputArtifactID     string                    `json:"output_artifact_id,omitempty"`
	ImageSHA256          string                    `json:"image_sha256"`
	Workspace            string                    `json:"workspace,omitempty"`
	Dispatched           bool                      `json:"dispatched,omitempty"`
	RecoveryRequired     bool                      `json:"recovery_required"`
	CleanupConfirmed     bool                      `json:"cleanup_confirmed"`
	WriteResult          string                    `json:"write_result"`
	RecoveryConfirmation *imagePrepareConfirmation `json:"recovery_confirmation,omitempty"`
}

type imagePrepareConfirmation struct {
	RetryTaskID string  `json:"retry_task_id,omitempty"`
	AttemptID   string  `json:"attempt_id"`
	Actor       string  `json:"actor"`
	Reason      string  `json:"reason"`
	ConfirmedAt float64 `json:"confirmed_at"`
	Stopped     bool    `json:"process_stopped_confirmed"`
}

func (d imagePrepareDetails) valid(id string) bool {
	if !d.NativeImagePrepare || d.AttemptID != id || d.WriteResult != "not-started" {
		return false
	}
	if d.Operation == controllerImageImport {
		return !d.Dispatched && d.CleanupConfirmed && !d.RecoveryRequired && d.Workspace == "" &&
			d.ImageSHA256 == "" && (d.ArtifactID == "" || taskReceiptID.MatchString(d.ArtifactID))
	}
	return taskReceiptID.MatchString(d.ArtifactID) && desktopDigest.MatchString(d.ImageSHA256) &&
		(d.Operation == "image-preparation" && d.OutputArtifactID == "" ||
			d.Operation == "image-workspace" && (d.OutputArtifactID == "" || taskReceiptID.MatchString(d.OutputArtifactID)))
}

// ImageRecoveryScope identifies the grant that can confirm a stopped cache
// worker. Its serial scopes access to the package, not use of a physical board.
// A station-wide or ambiguous package can only be recovered by its owner.
func (t *TaskReceipt) ImageRecoveryScope() []string {
	if t.Kind != imagePrepareKind || len(t.Targets) != 1 || len(t.FlashTargets) != 0 {
		return nil
	}
	var d imagePrepareDetails
	if json.Unmarshal(t.Flash, &d) != nil || !d.valid(t.ID) {
		return nil
	}
	prefix := imagePrepareTarget
	if d.Operation == "image-workspace" {
		prefix = imageWorkspaceTarget
	}
	target := t.Targets[0]
	if target.Serial == "" || target.ResolvedSerial != nil || target.ConnectionID != prefix+d.ArtifactID ||
		d.Operation == controllerImageImport {
		return nil
	}
	for _, serial := range t.BoardTargets {
		if serial != target.Serial {
			return nil
		}
	}
	return []string{target.Serial}
}

func nativeImagePrepareBinding(ctx context.Context, db artifactQueryer, id string) (imagePrepareDetails, error) {
	var raw string
	var details imagePrepareDetails
	err := db.QueryRowContext(ctx, `SELECT d.document FROM flash_details d JOIN tasks t ON t.id=d.task_id
		JOIN task_targets s ON s.task_id=t.id AND s.connection_id=CASE json_extract(d.document,'$.operation')
		WHEN 'image-import' THEN 'image-import' WHEN 'image-workspace' THEN 'image-workspace:' || json_extract(d.document,'$.artifact_id')
		ELSE 'image-prepare:' || json_extract(d.document,'$.artifact_id') END
		WHERE t.id=? AND t.kind='image-prepare'`, id).Scan(&raw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return details, err
	}
	if err != nil || json.Unmarshal([]byte(raw), &details) != nil || !details.valid(id) {
		return details, &QueueFailure{404, "task not found"}
	}
	return details, nil
}

func imagePreparationBlocked(ctx context.Context, db artifactQueryer) error {
	var held bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM flash_resource_holds
		WHERE resource='flash-cache-pool:local' OR (resource LIKE 'flash-image:%' AND state='recovery'))`).Scan(&held); err != nil {
		return err
	}
	if held {
		return &QueueFailure{423, "flash image cache is waiting for recovery"}
	}
	return nil
}

func lookupImagePreparation(ctx context.Context, db artifactQueryer, actor, requestID, digest, connectionID string) (*string, error) {
	var id, stored, kind string
	var bound bool
	err := db.QueryRowContext(ctx, `SELECT r.task_id,r.input_digest,t.kind,
		EXISTS(SELECT 1 FROM task_targets WHERE task_id=t.id AND connection_id=?)
		FROM flash_requests r JOIN tasks t ON t.id=r.task_id AND t.actor=r.actor
		WHERE r.actor=? AND r.request_id=?`, connectionID, actor, requestID).Scan(&id, &stored, &kind, &bound)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !bound || kind != imagePrepareKind || subtle.ConstantTimeCompare([]byte(stored), []byte(digest)) != 1 {
		return nil, boardRequestConflict()
	}
	return &id, nil
}

func saveImagePreparation(ctx context.Context, tx *sql.Tx, id string, d imagePrepareDetails, insert bool) error {
	raw, err := json.Marshal(d)
	if err != nil {
		return err
	}
	if insert {
		_, err = tx.ExecContext(ctx, `INSERT INTO flash_details(task_id,document,next_event) VALUES(?,?,1)`, id, string(raw))
	} else {
		_, err = tx.ExecContext(ctx, `UPDATE flash_details SET document=? WHERE task_id=?`, string(raw), id)
	}
	return err
}

func validWorkspaceScope(actor, serial string) bool {
	if actor == "web" {
		return serial == ""
	}
	return boardGrantActor.MatchString(actor) && serial != "" && utf8.ValidString(serial) && len(serial) <= 100
}

func acceptImagePreparation(ctx context.Context, db *sql.Conn, req imagePrepareRequest) (imagePrepareReply, error) {
	if !taskReceiptID.MatchString(req.ArtifactID) || !utf8.ValidString(req.Serial) || len(req.Serial) > 100 ||
		!requestIDPattern.MatchString(req.RequestID) || !desktopDigest.MatchString(req.InputDigest) ||
		(req.ClientID != "" && (!desktopToken.MatchString(req.ClientID) || len(req.ClientID) > 80)) || req.Active < 0 || req.Limit < 1 {
		return imagePrepareReply{}, badImagePrepare
	}
	operation, target := "image-preparation", imagePrepareTarget
	if req.Action == "accept-workspace" {
		if !validWorkspaceScope(req.Actor, req.Serial) {
			return imagePrepareReply{}, badImagePrepare
		}
		operation, target = "image-workspace", imageWorkspaceTarget
	}
	return boardTransaction(ctx, db, func(tx *sql.Tx) (reply imagePrepareReply, err error) {
		prior, err := lookupImagePreparation(ctx, tx, req.Actor, req.RequestID, req.InputDigest, target+req.ArtifactID)
		if prior != nil || err != nil {
			return imagePrepareReply{TaskID: prior, Replayed: prior != nil}, err
		}
		plan, err := admit(admissionSnapshot{Active: req.Active, Limit: req.Limit, Closing: req.Closing, SubmittedDigest: req.InputDigest})
		if err != nil {
			return reply, err
		}
		switch plan.Action {
		case "stopping":
			return reply, &QueueFailure{503, "collector is stopping"}
		case "busy":
			return reply, &QueueFailure{429, "too many active tasks"}
		case "create":
		default:
			return reply, badImagePrepare
		}
		if err := imagePreparationBlocked(ctx, tx); err != nil {
			return reply, err
		}
		row, err := readArtifact(ctx, tx, req.ArtifactID)
		if err != nil {
			return reply, err
		}
		if !ownsArtifact(row, req.Actor, &req.Serial) || row.Serial != req.Serial || row.Direction != "upload" ||
			(row.State != "ready" && row.State != "claimed") || !desktopDigest.MatchString(row.SHA256) {
			return reply, staleImagePrepare
		}
		if req.RetryOf != "" {
			if err = linkImageRetry(ctx, tx, req, plan.TaskID, row); err != nil {
				return reply, err
			}
		}
		now := desktopJournalTime()
		if _, err = tx.ExecContext(ctx, `INSERT INTO tasks(id,kind,actor,client_id,state,progress,result,error,created,updated,cancel_requested)
			VALUES (?,?,?,?,'queued','{}','{"_task_outcome":"not-issued"}','',?,?,0)`,
			plan.TaskID, imagePrepareKind, req.Actor, req.ClientID, now, now); err != nil {
			return reply, err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO task_targets(task_id,serial,connection_id) VALUES(?,?,?)`,
			plan.TaskID, req.Serial, target+req.ArtifactID); err != nil {
			return reply, err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO flash_requests(actor,request_id,input_digest,task_id) VALUES(?,?,?,?)`,
			req.Actor, req.RequestID, req.InputDigest, plan.TaskID); err != nil {
			return reply, err
		}
		details := imagePrepareDetails{NativeImagePrepare: true, AttemptID: plan.TaskID, Operation: operation, RetryOf: req.RetryOf,
			ArtifactID: row.ID, ImageSHA256: row.SHA256, WriteResult: "not-started", CleanupConfirmed: true}
		if err = saveImagePreparation(ctx, tx, plan.TaskID, details, true); err != nil {
			return reply, err
		}
		return imagePrepareReply{TaskID: &plan.TaskID}, nil
	})
}

func imagePrepareJournal(ctx context.Context, db *sql.Conn, req imagePrepareRequest) (imagePrepareReply, error) {
	if req.Actor == "" || utf8.RuneCountInString(req.Actor) > 80 {
		return imagePrepareReply{}, badImagePrepare
	}
	switch req.Action {
	case "cache":
		snapshot, err := readImageCache(ctx, db, req.CacheDigest, req.Workspace)
		return imagePrepareReply{Cache: &snapshot}, err
	case "accept", "accept-workspace":
		return acceptImagePreparation(ctx, db, req)
	case "accept-import":
		return acceptControllerImageImport(ctx, db, req)
	case "match", "match-import", "match-workspace":
		if !requestIDPattern.MatchString(req.RequestID) || !desktopDigest.MatchString(req.InputDigest) ||
			(req.Action == "match-import" && req.Actor != "web") ||
			(req.Action == "match-workspace" && !validWorkspaceScope(req.Actor, req.Serial)) {
			return imagePrepareReply{}, badImagePrepare
		}
		connection := controllerImageImport
		if req.Action != "match-import" {
			if !taskReceiptID.MatchString(req.ArtifactID) {
				return imagePrepareReply{}, badImagePrepare
			}
			prefix := imagePrepareTarget
			if req.Action == "match-workspace" {
				prefix = imageWorkspaceTarget
			}
			connection = prefix + req.ArtifactID
		}
		id, err := lookupImagePreparation(ctx, db, req.Actor, req.RequestID, req.InputDigest, connection)
		return imagePrepareReply{TaskID: id}, err
	case "latest":
		if !taskReceiptID.MatchString(req.ArtifactID) {
			return imagePrepareReply{}, badImagePrepare
		}
		var id string
		// The station owner can already read delegated uploads and their
		// history. Join the same receipts in the library after a reconnect.
		err := db.QueryRowContext(ctx, `SELECT t.id FROM tasks t JOIN task_targets s ON s.task_id=t.id
			WHERE t.kind='image-prepare' AND (t.actor=? OR ?) AND s.connection_id=? ORDER BY t.created DESC,t.id DESC LIMIT 1`,
			req.Actor, req.Actor == "web" && req.LibraryOwner, imagePrepareTarget+req.ArtifactID).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return imagePrepareReply{}, nil
		}
		return imagePrepareReply{TaskID: &id}, err
	case "state", "recover":
		if !taskReceiptID.MatchString(req.TaskID) {
			return imagePrepareReply{}, badImagePrepare
		}
		changed, err := boardTransaction(ctx, db, func(tx *sql.Tx) (bool, error) {
			return changeImagePreparation(ctx, tx, req)
		})
		return imagePrepareReply{Changed: changed}, err
	default:
		return imagePrepareReply{}, badImagePrepare
	}
}

func changeImagePreparation(ctx context.Context, tx *sql.Tx, req imagePrepareRequest) (bool, error) {
	d, err := nativeImagePrepareBinding(ctx, tx, req.TaskID)
	if err != nil {
		return false, err
	}
	var state, actor, serial string
	var cancelled bool
	var saved sql.NullString
	if err = tx.QueryRowContext(ctx, `SELECT t.state,t.actor,s.serial,t.cancel_requested,t.result FROM tasks t
		JOIN task_targets s ON s.task_id=t.id WHERE t.id=?`, req.TaskID).Scan(&state, &actor, &serial, &cancelled, &saved); err != nil {
		return false, err
	}
	if req.Action == "recover" {
		if d.Operation == controllerImageImport {
			return false, staleImagePrepare
		}
		return recoverImagePreparation(ctx, tx, req, d, state)
	}
	if actor != req.Actor {
		return false, &QueueFailure{404, "task not found"}
	}
	if state != "running" && (state != "queued" || req.Event != "fail") {
		return false, nil
	}
	if d.Operation == controllerImageImport {
		return changeControllerImageImport(ctx, tx, req, d, state, cancelled)
	}
	now := desktopJournalTime()
	value, err := readJournalResult(saved)
	if err != nil {
		return false, err
	}
	outcome := journalOutcome(value)
	switch req.Event {
	case "preview-progress":
		if d.Operation != "image-preparation" || !d.Dispatched || d.CleanupConfirmed || d.RecoveryRequired || len(req.Progress) == 0 || len(req.Progress) > 8192 || req.Progress[0] != '{' || !safeFlashExecuteValue(req.Progress) {
			return false, badImagePrepare
		}
		d.PreviewProgress = req.Progress
		err = saveImagePreparation(ctx, tx, req.TaskID, d, false)
		return err == nil, err
	case "bind-workspace-output", "discard-workspace-output":
		if d.Operation != "image-workspace" || !d.Dispatched || d.CleanupConfirmed {
			return false, staleImagePrepare
		}
		return changeWorkspaceOutput(ctx, tx, req, d, serial, now)
	case "update":
		if len(req.Progress) > 0 && req.Result == nil && json.Valid(req.Progress) && len(req.Progress) < 8192 && req.Progress[0] == '{' {
			_, err = tx.ExecContext(ctx, `UPDATE tasks SET progress=?,updated=? WHERE id=?`, string(req.Progress), now, req.TaskID)
			return err == nil, err
		}
		var result struct {
			Image struct {
				Name string `json:"name"`
			} `json:"image"`
		}
		if req.Progress != nil || !decodeTransferDocument(req.Result, &result) || !validImagePrepareName(result.Image.Name) {
			return false, badImagePrepare
		}
		var image struct {
			Name string `json:"name"`
		}
		image.Name = result.Image.Name
		value["image"], err = json.Marshal(image)
		if err != nil {
			return false, err
		}
	case "begin":
		if state != "running" || d.Dispatched || outcome != "not-issued" || !validPreparationWorkspace(req.Workspace, d.ImageSHA256) {
			return false, staleImagePrepare
		}
		if cancelled {
			return false, &QueueFailure{409, "task cancelled"}
		}
		if err = imagePreparationBlocked(ctx, tx); err != nil {
			return false, err
		}
		row, err := readArtifact(ctx, tx, d.ArtifactID)
		if err != nil {
			return false, err
		}
		if !ownsArtifact(row, actor, &serial) || row.Serial != serial || row.SHA256 != d.ImageSHA256 || row.Direction != "upload" ||
			(row.State != "ready" && row.State != "claimed") {
			return false, staleImagePrepare
		}
		var held bool
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM flash_resource_holds WHERE resource=?)`,
			imageCacheResource+d.ImageSHA256).Scan(&held); err != nil {
			return false, err
		}
		if held {
			return false, &QueueFailure{423, "flash image cache is waiting for recovery"}
		}
		if d.Operation == "image-workspace" {
			if row.State != "ready" || row.TaskID != nil {
				return false, staleImagePrepare
			}
			if _, err = tx.ExecContext(ctx, `UPDATE transfer_artifacts SET state='claimed',task_id=?,updated=? WHERE id=?`,
				req.TaskID, now, d.ArtifactID); err != nil {
				return false, err
			}
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO flash_resource_holds VALUES(?,?,'active',?)`, imageCacheResource+d.ImageSHA256, req.TaskID, now); err != nil {
			return false, err
		}
		d.Dispatched, d.CleanupConfirmed, d.Workspace = true, false, req.Workspace
		d.TrackedWorker = req.TrackedWorker
		outcome = "issued"
		if err = saveImagePreparation(ctx, tx, req.TaskID, d, false); err != nil {
			return false, err
		}
	case "release", "retain":
		if d.Operation == "image-workspace" || !d.Dispatched || d.CleanupConfirmed || d.RecoveryRequired {
			return false, staleImagePrepare
		}
		if req.Event == "retain" && req.Workspace != "" {
			if !validPreparationWorkspace(req.Workspace, d.ImageSHA256) || (d.Workspace != "" && req.Workspace != d.Workspace) {
				return false, staleImagePrepare
			}
			d.Workspace = req.Workspace
		}
		if err = finalizeImagePrepareHold(ctx, tx, req.TaskID, d, req.Event == "release", now); err != nil {
			return false, err
		}
	case "complete":
		var result map[string]json.RawMessage
		if d.Operation == "image-workspace" {
			if !d.Dispatched || d.CleanupConfirmed || d.RecoveryRequired || d.OutputArtifactID == "" {
				return false, staleImagePrepare
			}
			result, err = controllerImageResult(ctx, tx, req.Result, d.OutputArtifactID, actor, serial)
			if err != nil {
				return false, err
			}
			if err = finalizeWorkspaceEdit(ctx, tx, req.TaskID, d, now); err != nil {
				return false, err
			}
		} else if !d.Dispatched || !d.CleanupConfirmed || !validImagePrepareResult(req.Result, d, serial, &result) {
			return false, staleImagePrepare
		}
		value = result
		state = "completed"
		outcome = "acknowledged"
	case "fail":
		if d.Dispatched && !d.CleanupConfirmed && !d.RecoveryRequired {
			if d.Operation == "image-workspace" && !req.Stopped {
				// An unconfirmed edit still owns its source after an interrupted worker.
				err = finalizeImagePrepareHold(ctx, tx, req.TaskID, d, false, now)
			} else if d.Operation == "image-workspace" {
				err = finalizeWorkspaceEdit(ctx, tx, req.TaskID, d, now)
				d.CleanupConfirmed = err == nil
			} else {
				err = finalizeImagePrepareHold(ctx, tx, req.TaskID, d, false, now)
			}
			if err != nil {
				return false, err
			}
		}
		plan, err := decide(request{Event: "fail", Kind: imagePrepareKind, State: state, Outcome: outcome,
			CleanupConfirmed: &d.CleanupConfirmed, Entered: req.Entered, Cancelled: req.Cancelled})
		if err != nil {
			return false, err
		}
		state, outcome = plan.State, plan.Outcome
	default:
		return false, badImagePrepare
	}
	err = updateImagePreparationTask(ctx, tx, req.TaskID, state, outcome, req.Error, value, now)
	return err == nil, err
}

func validImagePrepareName(s string) bool {
	return s != "" && utf8.ValidString(s) && len(s) <= 255 && !strings.ContainsFunc(s, func(r rune) bool { return r < 32 || r == 127 || r == '/' || r == '\\' })
}

func validPreparationWorkspace(path, sha string) bool {
	return path == "" || len(path) <= 2048 && filepath.IsAbs(path) && filepath.Clean(path) == path && filepath.Base(path) == sha
}

func validImagePrepareResult(raw json.RawMessage, d imagePrepareDetails, serial string, result *map[string]json.RawMessage) bool {
	var shape struct {
		Artifact struct {
			ID     string `json:"id"`
			Name   string `json:"name"`
			Size   uint64 `json:"size"`
			SHA256 string `json:"sha256"`
			Serial string `json:"serial"`
			State  string `json:"state"`
		} `json:"artifact"`
		Preparation map[string]json.RawMessage `json:"preparation"`
	}
	if _, err := strictjson.Decode(raw); err != nil {
		return false
	}
	return json.Unmarshal(raw, &shape) == nil && json.Unmarshal(raw, result) == nil &&
		len(*result) == 2 && shape.Preparation != nil &&
		shape.Artifact.ID == d.ArtifactID && shape.Artifact.SHA256 == d.ImageSHA256 && shape.Artifact.Serial == serial &&
		validImagePrepareName(shape.Artifact.Name) && (shape.Artifact.State == "claimed" || shape.Artifact.State == "ready")
}

func finalizeImagePrepareHold(ctx context.Context, tx *sql.Tx, id string, d imagePrepareDetails, release bool, now float64) error {
	d.RecoveryRequired, d.CleanupConfirmed = !release, release
	query := `UPDATE flash_resource_holds SET state='recovery',updated=? WHERE task_id=? AND resource=? AND state='active'`
	args := []any{now, id, imageCacheResource + d.ImageSHA256}
	if release {
		query = `DELETE FROM flash_resource_holds WHERE task_id=? AND resource=? AND state='active'`
		args = args[1:]
	}
	row, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return err
	}
	changed, err := row.RowsAffected()
	if err != nil {
		return err
	}
	if changed != 1 {
		return staleImagePrepare
	}
	return saveImagePreparation(ctx, tx, id, d, false)
}

func updateImagePreparationTask(ctx context.Context, tx *sql.Tx, id, state, outcome, message string,
	value map[string]json.RawMessage, now float64) error {
	if len(message) > 2048 || !utf8.ValidString(message) {
		message = "image preparation failed"
	}
	value["_task_outcome"], _ = json.Marshal(outcome)
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE tasks SET state=?,result=?,error=?,updated=? WHERE id=?`, state, string(raw), message, now, id)
	return err
}

func recoverImagePreparation(ctx context.Context, tx *sql.Tx, req imagePrepareRequest, d imagePrepareDetails, state string) (bool, error) {
	if req.Actor != "web" {
		return false, &QueueFailure{403, "only the human owner may recover image preparation"}
	}
	reason := strings.TrimSpace(req.Reason)
	if !req.Stopped || reason == "" || len(reason) > 2048 || strings.ContainsFunc(reason, func(r rune) bool { return r < 32 }) {
		return false, badImagePrepare
	}
	if req.AttemptID != d.AttemptID || state == "queued" || state == "running" {
		return false, staleImagePrepare
	}
	if !d.RecoveryRequired {
		if d.RecoveryConfirmation != nil && d.RecoveryConfirmation.AttemptID == req.AttemptID {
			return false, nil
		}
		return false, staleImagePrepare
	}
	return releaseImagePreparation(ctx, tx, d, req.Actor, reason)
}

func releaseImagePreparation(ctx context.Context, tx *sql.Tx, d imagePrepareDetails, actor, reason string) (bool, error) {
	now := desktopJournalTime()
	result, err := tx.ExecContext(ctx, `DELETE FROM flash_resource_holds WHERE task_id=? AND resource=? AND state='recovery'`,
		d.AttemptID, imageCacheResource+d.ImageSHA256)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if count != 1 {
		return false, staleImagePrepare
	}
	if d.Operation == "image-workspace" {
		err = releaseWorkspaceArtifacts(ctx, tx, d.AttemptID, d, now)
	} else {
		_, err = tx.ExecContext(ctx, `UPDATE transfer_artifacts SET state='ready',task_id=NULL,updated=?
			WHERE id=? AND task_id=? AND state='claimed' AND sha256=?`, now, d.ArtifactID, d.AttemptID, d.ImageSHA256)
	}
	if err != nil {
		return false, err
	}
	d.RecoveryRequired, d.CleanupConfirmed = false, true
	d.RecoveryConfirmation = &imagePrepareConfirmation{AttemptID: d.AttemptID, Actor: actor, Reason: reason, ConfirmedAt: now, Stopped: true}
	if err = saveImagePreparation(ctx, tx, d.AttemptID, d, false); err != nil {
		return false, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE tasks SET updated=? WHERE id=?`, now, d.AttemptID)
	return err == nil, err
}

func restartImagePreparation(ctx context.Context, tx *sql.Tx, id string) error {
	d, err := nativeImagePrepareBinding(ctx, tx, id)
	if err != nil {
		return err
	}
	now := desktopJournalTime()
	if d.Dispatched && !d.CleanupConfirmed && !d.RecoveryRequired {
		if err = finalizeImagePrepareHold(ctx, tx, id, d, false, now); err != nil {
			return err
		}
	}
	var saved sql.NullString
	if err = tx.QueryRowContext(ctx, `SELECT result FROM tasks WHERE id=?`, id).Scan(&saved); err != nil {
		return err
	}
	value, err := readJournalResult(saved)
	if err != nil {
		return err
	}
	outcome := "not-issued"
	if d.Dispatched {
		outcome = "unknown"
	}
	reason := interruptedReason
	if d.Operation == "image-preparation" {
		reason = "collector restarted during image preparation"
	}
	return updateImagePreparationTask(ctx, tx, id, "interrupted", outcome, reason, value, now)
}
