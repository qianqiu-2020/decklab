package stationtask

import (
	"context"
	"database/sql"
	"encoding/json"

	"decklab/mcp-gateway/internal/strictjson"
)

const controllerImageImport = "image-import"

func acceptControllerImageImport(ctx context.Context, db *sql.Conn, req imagePrepareRequest) (imagePrepareReply, error) {
	if req.Actor != "web" || req.Serial != "" || !requestIDPattern.MatchString(req.RequestID) ||
		!desktopDigest.MatchString(req.InputDigest) || req.Active < 0 || req.Limit < 1 ||
		(req.ClientID != "" && (!desktopToken.MatchString(req.ClientID) || len(req.ClientID) > 80)) {
		return imagePrepareReply{}, badImagePrepare
	}
	return boardTransaction(ctx, db, func(tx *sql.Tx) (imagePrepareReply, error) {
		saved, err := lookupImagePreparation(ctx, tx, "web", req.RequestID, req.InputDigest, controllerImageImport)
		if saved != nil || err != nil {
			return imagePrepareReply{TaskID: saved, Replayed: saved != nil}, err
		}
		if err := imagePreparationBlocked(ctx, tx); err != nil {
			return imagePrepareReply{}, err
		}
		admitted, err := hostedImageTask(ctx, tx, imageDownloadRequest{Actor: "web", ClientID: req.ClientID,
			RequestID: req.RequestID, InputDigest: req.InputDigest, Active: req.Active, Limit: req.Limit,
			Closing: req.Closing}, "", imagePrepareKind, controllerImageImport)
		if err != nil {
			return imagePrepareReply{}, err
		}
		id := *admitted.TaskID
		details := imagePrepareDetails{NativeImagePrepare: true, AttemptID: id, Operation: controllerImageImport,
			WriteResult: "not-started", CleanupConfirmed: true}
		if err := saveImagePreparation(ctx, tx, id, details, true); err != nil {
			return imagePrepareReply{}, err
		}
		return imagePrepareReply{TaskID: &id}, nil
	})
}

func changeControllerImageImport(ctx context.Context, tx *sql.Tx, req imagePrepareRequest, details imagePrepareDetails,
	state string, cancelled bool) (bool, error) {
	now := desktopJournalTime()
	value := map[string]json.RawMessage{}
	outcome := "not-issued"
	switch req.Event {
	case "update":
		if req.Result != nil || !validateImageProgress(req.Progress, func(phase string) bool { return phase == "importing-image" }) {
			return false, badImagePrepare
		}
		_, err := tx.ExecContext(ctx, `UPDATE tasks SET progress=?,updated=? WHERE id=?`, string(req.Progress), now, req.TaskID)
		return err == nil, err
	case "bind-import-output":
		if cancelled {
			return false, &QueueFailure{409, "task cancelled"}
		}
		row, err := readArtifact(ctx, tx, req.ArtifactID)
		if err != nil {
			return false, err
		}
		if details.ArtifactID != "" || row.Actor != "web" || row.Serial != "" || row.Direction != "upload" ||
			row.State != "receiving" || row.TaskID == nil || *row.TaskID != req.TaskID {
			return false, staleImagePrepare
		}
		details.ArtifactID = row.ID
		err = saveImagePreparation(ctx, tx, req.TaskID, details, false)
		return err == nil, err
	case "complete":
		var err error
		value, err = controllerImageResult(ctx, tx, req.Result, details.ArtifactID, "web", "")
		if err != nil {
			return false, err
		}
		state, outcome = "completed", "acknowledged"
	case "fail":
		confirmed := true
		plan, err := decide(request{Event: "fail", Kind: imagePrepareKind, State: state, Outcome: outcome,
			CleanupConfirmed: &confirmed, Entered: req.Entered, Cancelled: req.Cancelled})
		if err != nil {
			return false, err
		}
		state, outcome = plan.State, plan.Outcome
	default:
		return false, badImagePrepare
	}
	err := updateImagePreparationTask(ctx, tx, req.TaskID, state, outcome, req.Error, value, now)
	return err == nil, err
}

// Accept only a published upload and the preparation receipt associated with it.
func controllerImageResult(ctx context.Context, tx *sql.Tx, raw json.RawMessage, artifactID, actor, serial string) (map[string]json.RawMessage, error) {
	var value map[string]json.RawMessage
	var result struct {
		Artifact cachedImage     `json:"artifact"`
		Prepare  json.RawMessage `json:"preparation_task"`
	}
	if _, err := strictjson.Decode(raw); err != nil || json.Unmarshal(raw, &result) != nil ||
		json.Unmarshal(raw, &value) != nil || len(value) != 2 || result.Artifact.ID == "" ||
		result.Artifact.ID != artifactID || len(result.Prepare) == 0 {
		return nil, badImagePrepare
	}
	row, err := readArtifact(ctx, tx, artifactID)
	if err != nil {
		return nil, err
	}
	if row.Actor != actor || row.Serial != serial || result.Artifact.Serial != serial || row.Direction != "upload" ||
		(row.State != "ready" && row.State != "claimed") || !desktopDigest.MatchString(row.SHA256) ||
		row.SHA256 != result.Artifact.SHA256 || row.Size != result.Artifact.Size || row.Name != result.Artifact.Name {
		return nil, staleImagePrepare
	}
	if string(result.Prepare) != "null" {
		var follow struct {
			ID   string `json:"id"`
			Kind string `json:"kind"`
		}
		if json.Unmarshal(result.Prepare, &follow) != nil || follow.Kind != imagePrepareKind || !taskReceiptID.MatchString(follow.ID) {
			return nil, badImagePrepare
		}
		binding, err := nativeImagePrepareBinding(ctx, tx, follow.ID)
		if err != nil {
			return nil, err
		}
		if binding.Operation != "image-preparation" || binding.ArtifactID != row.ID || binding.ImageSHA256 != row.SHA256 {
			return nil, staleImagePrepare
		}
	}
	return value, nil
}
