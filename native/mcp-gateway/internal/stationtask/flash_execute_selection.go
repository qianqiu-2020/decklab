package stationtask

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"unicode/utf8"
)

var flashSelectionStale = &QueueFailure{409, "flash partition selection is no longer available"}
var flashSelectionAlreadySubmitted = &QueueFailure{409, "flash selection already submitted with different input"}
var flashSelectionLayoutChanged = &QueueFailure{409, "flash target layout changed; refresh selection"}

type flashSelectionRequest struct {
	PlanID       string `json:"plan_id"`
	RequestID    string `json:"request_id"`
	LayoutDigest string `json:"layout_digest"`
	RetainBackup bool   `json:"retain_backup,omitempty"`
}

func selectionInput(req flashPrepareRequest) flashSelectionRequest {
	return flashSelectionRequest{PlanID: req.PlanID, RequestID: req.RequestID,
		LayoutDigest: req.LayoutDigest, RetainBackup: req.RetainBackup}
}

func sameFlashSelection(req flashPrepareRequest, d flashExecuteBinding, saved json.RawMessage) bool {
	var original flashSelectionRequest
	return d.SelectionWorkspace && req.TargetID == d.TargetID && req.Generation == d.effectiveGeneration() &&
		json.Unmarshal(saved, &original) == nil && original == selectionInput(req)
}

func beginFlashSelection(ctx context.Context, tx *sql.Tx, req flashPrepareRequest, d flashExecuteBinding,
	details map[string]json.RawMessage, client string, now float64) (float64, error) {
	if !d.SelectionWorkspace || d.Issued || d.SelectionDeadline != 0 || d.PlanID != "" ||
		len(details["nor_before"]) == 0 || req.LayoutDigest == "" || !utf8.ValidString(req.LayoutDigest) ||
		!desktopDigest.MatchString(req.InputDigest) {
		return 0, flashSelectionStale
	}
	if err := checkFlashExecuteAttachment(ctx, tx, req, d, client, now); err != nil {
		return 0, err
	}
	var fields = make(map[string]json.RawMessage)
	if !mergeFlashExecuteFields(req.Details, fields, "payload_candidates confirmation_mode prepared_plan") {
		return 0, flashExecuteInvalid
	}
	var inspection, backup struct {
		Layout string `json:"layout_digest"`
	}
	if json.Unmarshal(details["inspection"], &inspection) != nil || inspection.Layout != req.LayoutDigest ||
		json.Unmarshal(details["nor_before"], &backup) != nil || backup.Layout != req.LayoutDigest ||
		string(fields["confirmation_mode"]) != `"partitions"` {
		return 0, flashSelectionLayoutChanged
	}
	for key, raw := range fields {
		details[key] = raw
	}
	d.SelectionDeadline, d.SelectionLayout, d.SelectionBinding = now+600, req.LayoutDigest, req.InputDigest
	if err := saveFlashExecute(ctx, tx, d, details); err != nil {
		return 0, err
	}
	_, err := tx.ExecContext(ctx, `UPDATE tasks SET progress='{"done":0,"total":0,"phase":"awaiting-selection"}',updated=?
		WHERE id=?`, now, d.Attempt)
	return d.SelectionDeadline, err
}

func validateFlashSelectionPlan(raw string, d flashExecuteBinding, actor string) (flashExecutePlan, error) {
	var plan flashExecutePlan
	if raw == "" || len(raw) > maxFlashPreviewPlanBytes || !safeFlashExecuteValue(json.RawMessage(raw)) ||
		json.Unmarshal([]byte(raw), &plan) != nil || plan.Actor != actor || plan.Serial != d.Serial ||
		plan.TargetID != d.TargetID || plan.Generation != d.effectiveGeneration() || plan.Revision != d.Revision ||
		plan.Operation != "" || plan.BindingDigest != d.SelectionBinding || plan.SelectionTask != d.Attempt ||
		plan.RequiresPrepare == nil || *plan.RequiresPrepare || !plan.readyForPreview() ||
		!artifactID.MatchString(plan.Intent.Artifact) || len(plan.Intent.Selections) > 128 ||
		(plan.Intent.Mode != "full" && plan.Intent.Mode != "partitions") ||
		!validFlashPreviewWorkspace(plan.Workspace) || len(plan.SourceWorkspaces) > 128 ||
		slices.ContainsFunc(plan.SourceWorkspaces, func(path string) bool { return path == "" || !validFlashPreviewWorkspace(path) }) {
		return plan, flashSelectionStale
	}
	if !flashSelectionWriteScope(plan) {
		return plan, flashSelectionLayoutChanged
	}
	if d.K1NOROnly && !validK1NORSelection(plan) {
		return plan, flashSelectionLayoutChanged
	}
	if d.WorkspaceBootROM || len(plan.ExecutionDevice) > 0 && string(plan.ExecutionDevice) != "null" {
		fingerprint, err := flashExecuteFingerprint(string(plan.ExecutionDevice))
		_, _, expected := d.workspaceLoader().selected()
		if err != nil || fingerprint != expected {
			return plan, flashSelectionStale
		}
	}
	return plan, nil
}

func validK1NORSelection(plan flashExecutePlan) bool {
	if plan.Intent.Mode != "partitions" || plan.Intent.Verify != "required" ||
		plan.Intent.Firmware != "" || plan.Intent.FirmwareTable != "" || plan.Intent.TargetStorage != "" ||
		len(plan.Intent.Selections) != 1 || len(plan.ExecutorPlan.Writes) != 1 {
		return false
	}
	selection := plan.Intent.Selections[0]
	if selection.Storage != "active" || selection.Partition != "opensbi" {
		return false
	}
	var write struct {
		Kind     string `json:"kind"`
		Target   string `json:"target"`
		Offset   int64  `json:"offset"`
		Capacity int64  `json:"capacity"`
		Size     int64  `json:"write_size"`
	}
	return json.Unmarshal(plan.ExecutorPlan.Writes[0], &write) == nil && write.Kind == "partition" &&
		validK1NORPartition(flashWorkspacePartition{Name: write.Target, Offset: write.Offset, Size: write.Capacity}) &&
		write.Size > 0 && write.Size <= write.Capacity
}

func flashSelectionWriteScope(plan flashExecutePlan) bool {
	if plan.Intent.Mode == "full" {
		return len(plan.Intent.Selections) == 0
	}
	if plan.ExecutorPlan.WriteLayout == nil || *plan.ExecutorPlan.WriteLayout {
		return false
	}
	expected := make(map[[2]string]bool, len(plan.Intent.Selections))
	for _, selection := range plan.Intent.Selections {
		key := [2]string{selection.Storage, selection.Partition}
		if key[0] == "" || key[1] == "" || expected[key] {
			return false
		}
		expected[key] = true
	}
	for _, raw := range plan.ExecutorPlan.Writes {
		var write struct {
			Storage   string `json:"storage"`
			Partition string `json:"partition"`
			Kind      string `json:"kind"`
		}
		if json.Unmarshal(raw, &write) != nil || write.Kind == "layout" || write.Kind == "disk" {
			return false
		}
		if len(plan.Intent.Selections) > 0 {
			key := [2]string{write.Storage, write.Partition}
			if !expected[key] {
				return false
			}
			delete(expected, key)
		}
	}
	return len(expected) == 0
}

func persistFlashSelectionPlan(ctx context.Context, tx *sql.Tx, req flashPrepareRequest, d flashExecuteBinding, now float64) error {
	if !taskReceiptID.MatchString(req.PlanID) {
		return flashExecuteInvalid
	}
	if _, err := validateFlashSelectionPlan(req.PlanDocument, d, req.Actor); err != nil {
		return err
	}
	hash := sha256.Sum256([]byte(req.PlanDocument))
	digest := hex.EncodeToString(hash[:])
	if req.PlanDigest != digest {
		return flashExecuteInvalid
	}
	_, err := tx.ExecContext(ctx, "INSERT INTO flash_plans VALUES(?,?,?,?,?,?,?)", req.PlanID, req.Actor,
		d.Serial, digest, req.PlanDocument, now, d.TargetID)
	return err
}

func loadFlashSelectionPlan(ctx context.Context, tx *sql.Tx, req flashPrepareRequest,
	d flashExecuteBinding, now float64) (json.RawMessage, error) {
	if !taskReceiptID.MatchString(req.PlanID) {
		return nil, flashExecuteInvalid
	}
	var raw, digest string
	var created float64
	err := tx.QueryRowContext(ctx, `SELECT document,digest,created FROM flash_plans
		WHERE id=? AND actor=? AND serial=? AND target_id=?`, req.PlanID, req.Actor, d.Serial, d.TargetID).
		Scan(&raw, &digest, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, flashSelectionStale
	}
	if err != nil {
		return nil, err
	}
	hash := sha256.Sum256([]byte(raw))
	if created < d.SelectionDeadline-600 || now-created > 600 || hex.EncodeToString(hash[:]) != digest {
		return nil, flashSelectionStale
	}
	if _, err := validateFlashSelectionPlan(raw, d, req.Actor); err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &fields); err != nil {
		return nil, err
	}
	fields["plan_id"], _ = json.Marshal(req.PlanID)
	fields["digest"], _ = json.Marshal(digest)
	return json.Marshal(fields)
}

func claimFlashSelectionSources(ctx context.Context, tx *sql.Tx, task string, plan flashExecutePlan, now float64) error {
	sources := map[string]bool{plan.Intent.Artifact: true}
	if plan.Intent.Firmware != "" {
		sources[plan.Intent.Firmware] = true
	}
	for _, selection := range plan.Intent.Selections {
		sources[selection.Artifact] = true
	}
	for id := range sources {
		result, err := tx.ExecContext(ctx, `UPDATE transfer_artifacts SET state='claimed',task_id=?,updated=?
			WHERE id=? AND direction='upload' AND size>0 AND received=size AND
			(state='ready' OR state='claimed' AND task_id=?) AND (?='web' OR actor=? AND serial=?)`,
			task, now, id, task, plan.Actor, plan.Actor, plan.Serial)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if count != 1 {
			return flashExecuteSourceChanged
		}
	}
	return verifyFlashExecuteClaims(ctx, tx, task, plan)
}

func applyFlashSelection(ctx context.Context, tx *sql.Tx, req flashPrepareRequest, d flashExecuteBinding,
	details map[string]json.RawMessage, client string, now float64) (json.RawMessage, error) {
	if !d.SelectionWorkspace || d.Issued || d.PlanID != "" || now >= d.SelectionDeadline ||
		req.TargetID != d.TargetID || req.Generation != d.effectiveGeneration() {
		return nil, flashSelectionStale
	}
	if req.LayoutDigest != d.SelectionLayout {
		return nil, flashSelectionLayoutChanged
	}
	if err := checkFlashExecuteAttachment(ctx, tx, req, d, client, now); err != nil {
		return nil, err
	}
	switch req.Action {
	case "execute-selection-check":
		return nil, nil
	case "execute-selection-plan":
		return nil, persistFlashSelectionPlan(ctx, tx, req, d, now)
	case "execute-selection-load":
		return loadFlashSelectionPlan(ctx, tx, req, d, now)
	case "execute-select":
		if !requestIDPattern.MatchString(req.RequestID) || !taskReceiptID.MatchString(req.PlanID) ||
			!desktopDigest.MatchString(req.PlanDigest) || req.RetainBackup && bytes.Equal(details["nor_before"], []byte("null")) {
			return nil, flashExecuteInvalid
		}
		if _, err := loadFlashSelectionPlan(ctx, tx, req, d, now); err != nil {
			return nil, err
		}
		d.PlanID, d.PlanDigest = req.PlanID, req.PlanDigest
		plan, _, err := readyFlashPlan(ctx, tx, &d, req.Actor)
		if err != nil {
			return nil, err
		}
		if err := claimFlashSelectionSources(ctx, tx, d.Attempt, plan, now); err != nil {
			return nil, err
		}
		details["selection_request"], _ = json.Marshal(selectionInput(req))
		details["workspace"], _ = json.Marshal(plan.Workspace)
		details["source_workspaces"], _ = json.Marshal(plan.SourceWorkspaces)
		details["requested_verification"], _ = json.Marshal(plan.Intent.Verify)
		var displayed struct {
			ID     string `json:"plan_id"`
			Digest string `json:"digest"`
		}
		if !safeFlashExecuteValue(req.Details) || json.Unmarshal(req.Details, &displayed) != nil ||
			displayed.ID != d.PlanID || displayed.Digest != d.PlanDigest {
			return nil, flashExecuteInvalid
		}
		details["plan"] = req.Details
		return nil, saveFlashExecute(ctx, tx, d, details)
	}
	return nil, flashExecuteInvalid
}
