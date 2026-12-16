package stationtask

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"
	"unicode/utf8"
)

type manualRecoveryRequest struct {
	TaskID          string   `json:"task_id"`
	Actor           string   `json:"actor"`
	ExpectedUpdated *float64 `json:"expected_updated"`
	Stopped         bool     `json:"stopped"`
	Reason          string   `json:"reason"`
	WorkerActive    bool     `json:"worker_active"`
	Force           bool     `json:"force"`
}

type manualRecoveryConfirmation struct {
	Stopped         bool    `json:"confirmed_stopped"`
	Actor           string  `json:"actor"`
	Reason          string  `json:"reason"`
	ConfirmedAt     float64 `json:"confirmed_at"`
	PreviousUpdated float64 `json:"previous_updated"`
}

// recoverSupportedOperation appends the operator's observation under the sole
// registry writer. It leaves the original outcome and cleanup evidence intact.
func recoverSupportedOperation(ctx context.Context, db *sql.Conn, req manualRecoveryRequest,
	allowDesktop, allowBoard bool) (bool, error) {
	if req.Actor != "web" {
		return false, &QueueFailure{403, "only the human owner may confirm operation recovery"}
	}
	reason := strings.TrimSpace(req.Reason)
	if req.ExpectedUpdated == nil || !req.Stopped || reason == "" || len(req.Reason) > 2048 ||
		!utf8.ValidString(req.Reason) || strings.ContainsFunc(req.Reason, func(ch rune) bool { return ch < 32 }) {
		return false, &QueueFailure{400, "recovery requires the observed task revision, stopped confirmation and reason"}
	}
	if !taskReceiptID.MatchString(req.TaskID) {
		return false, &QueueFailure{404, "task not found"}
	}
	if req.Force {
		return forceTerminateOperation(ctx, db, req, allowDesktop, allowBoard)
	}
	stale := &QueueFailure{409, "operation changed or its worker has not stopped"}
	missing := &QueueFailure{409, "task has no operation cleanup recovery"}
	unready := &QueueFailure{409, "operation recovery resources changed"}
	return desktopTransaction(ctx, db, func(tx *sql.Tx) (bool, error) {
		operation := operationRecovery{}
		if math.Abs(*req.ExpectedUpdated) <= 1<<53 {
			operation.ExpectedUpdated = req.ExpectedUpdated
		}
		snapshot := recoverySnapshot{WorkerActive: req.WorkerActive, Operation: &operation}
		var saved, metadata, serial, connection sql.NullString
		err := tx.QueryRowContext(ctx, `SELECT t.kind,t.state,t.updated,t.result,d.document,x.serial,x.connection_id
			FROM tasks t LEFT JOIN flash_details d ON d.task_id=t.id LEFT JOIN `+boardSingleTarget+`
			WHERE t.id=?`, req.TaskID).Scan(&snapshot.Kind, &snapshot.State, &operation.Updated, &saved, &metadata, &serial, &connection)
		if errors.Is(err, sql.ErrNoRows) {
			return false, &QueueFailure{404, "task not found"}
		}
		if err != nil {
			return false, err
		}
		if metadata.Valid && serial.Valid && teamRunKind(snapshot.Kind) {
			if _, ok := decodeTeamDetails(metadata.String, snapshot.Kind, serial.String); ok {
				return false, missing
			}
		}
		var binding boardTaskBinding
		switch {
		case boundBoardTaskKind(snapshot.Kind) && allowBoard:
			// Legacy serial commands have no native dispatch document, but
			// their single exact board hold still supports explicit recovery.
			if !serial.Valid || !metadata.Valid && serial.String == "" ||
				(snapshot.Kind != serialBoardTask && !metadata.Valid) ||
				(metadata.Valid && (json.Unmarshal([]byte(metadata.String), &binding) != nil ||
					!binding.valid(serial.String, snapshot.Kind))) {
				return false, missing
			}
		case snapshot.Kind == desktopTaskKind && allowDesktop:
			// The existing policy does not release holds for desktop inputs.
			// Pass them through the same revision and stopped checks.
		default:
			return false, missing
		}
		document, err := readJournalResult(saved)
		if err != nil {
			return false, err
		}
		operation.NeedsCleanup = bytes.Equal(bytes.TrimSpace(document["cleanup_confirmed"]), []byte("false"))
		operation.Download = binding.ResolveDownload && binding.Download != nil
		operation.SlotControl = binding.SlotControl != nil
		operation.PendingIdentify = binding.Identify != nil
		operation.ManagedPort = binding.Port != nil
		operation.SerialRescue = binding.SerialRescue != nil && binding.Issued
		if (operation.SlotControl || operation.SerialRescue) && !taskReceiptID.MatchString(connection.String) {
			return false, missing
		}
		var previous struct {
			Updated *float64 `json:"previous_updated"`
			Reason  string   `json:"reason"`
		}
		if json.Unmarshal(document["recovery_confirmation"], &previous) == nil &&
			previous.Updated != nil && math.Abs(*previous.Updated) <= 1<<53 {
			operation.PreviousUpdated = previous.Updated
			operation.SameReason = previous.Reason == reason
		}
		snapshot.Holds, err = manualRecoveryHolds(ctx, tx, req.TaskID)
		if err != nil {
			return false, err
		}
		plan := planRecovery(snapshot)
		switch plan.Action {
		case "replay":
			return false, nil
		case "changed":
			return false, stale
		case "missing":
			return false, missing
		case "unready":
			return false, unready
		case "release":
			expected := binding.controlResources(serial.String, connection.String)
			if len(plan.Resources) != len(expected) {
				return false, unready
			}
			reader := ""
			if operation.SlotControl && binding.SlotEvidence != nil {
				reader = binding.SlotEvidence.Reader
			}
			if binding.Batch != nil && binding.Batch.Current != nil {
				reader = binding.Batch.Current.Reader
			}
			if reader != "" {
				var incomplete bool
				err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tasks WHERE id=? AND state IN ('queued','running'))
					OR EXISTS(SELECT 1 FROM flash_resource_holds WHERE task_id=?)`, reader, reader).Scan(&incomplete)
				if err != nil {
					return false, err
				}
				if incomplete {
					return false, &QueueFailure{409, "USB identity reader still requires recovery"}
				}
			}
			for _, resource := range expected {
				if !slices.Contains(plan.Resources, resource) {
					return false, unready
				}
			}
		default:
			return false, &QueueFailure{503, "task recovery registry unavailable"}
		}
		now := desktopJournalTime()
		// A failure and its confirmation can land on the same Windows clock
		// tick. Never give the changed receipt the revision we just consumed.
		if now == operation.Updated {
			now = math.Nextafter(now, math.Inf(1))
		}
		confirmation := manualRecoveryConfirmation{Stopped: true, Actor: req.Actor, Reason: reason,
			ConfirmedAt: now, PreviousUpdated: *operation.ExpectedUpdated}
		document["recovery_confirmation"], err = json.Marshal(confirmation)
		if err != nil {
			return false, err
		}
		encoded, err := json.Marshal(document)
		if err != nil {
			return false, err
		}
		result, err := tx.ExecContext(ctx, `UPDATE tasks SET result=?,updated=?
			WHERE id=? AND updated=? AND result IS ? AND state IN ('failed','cancelled','interrupted','completed')
			AND json_type(result,'$.cleanup_confirmed')='false'`,
			string(encoded), now, req.TaskID, *operation.ExpectedUpdated, saved)
		if err != nil {
			return false, err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return false, err
		}
		if count != 1 {
			return false, stale
		}
		if snapshot.Kind == shellBoardTask {
			if !binding.RecoveryRequired {
				return false, unready
			}
			binding.RecoveryRequired = false
			raw, err := json.Marshal(binding)
			if err != nil {
				return false, err
			}
			if _, err := tx.ExecContext(ctx, "UPDATE flash_details SET document=? WHERE task_id=?",
				string(raw), req.TaskID); err != nil {
				return false, err
			}
		}
		for _, resource := range plan.Resources {
			result, err = tx.ExecContext(ctx, `DELETE FROM flash_resource_holds
				WHERE resource=? AND task_id=? AND state='recovery'`, resource, req.TaskID)
			if err != nil {
				return false, err
			}
			count, err = result.RowsAffected()
			if err != nil {
				return false, err
			}
			if count != 1 {
				return false, &QueueFailure{409, "task recovery resources changed"}
			}
		}
		for _, target := range plan.Audit {
			if _, err := tx.ExecContext(ctx, `INSERT INTO events(serial,ts,actor,action,detail)
				VALUES(?,?,?,'operation-recovery-confirmed',?)`, target, now, req.Actor, req.TaskID+": "+reason); err != nil {
				return false, err
			}
		}
		return true, nil
	})
}

// forceTerminateOperation records an operator's decision to end a task whose
// worker has stopped without writing its final state. The collector passes
// WorkerActive=false only after its own worker table no longer holds the task,
// so this never replaces a live worker's receipt.
func forceTerminateOperation(ctx context.Context, db *sql.Conn, req manualRecoveryRequest,
	allowDesktop, allowBoard bool) (bool, error) {
	if req.WorkerActive {
		return false, &QueueFailure{409, "task worker is still active; cancel it first"}
	}
	reason := strings.TrimSpace(req.Reason)
	stale := &QueueFailure{409, "operation changed or its worker has not stopped"}
	return desktopTransaction(ctx, db, func(tx *sql.Tx) (bool, error) {
		var kind, state string
		var saved sql.NullString
		err := tx.QueryRowContext(ctx, `SELECT kind,state,result FROM tasks WHERE id=?`, req.TaskID).
			Scan(&kind, &state, &saved)
		if errors.Is(err, sql.ErrNoRows) {
			return false, &QueueFailure{404, "task not found"}
		}
		if err != nil {
			return false, err
		}
		if state != "queued" && state != "running" {
			return false, &QueueFailure{409, "task is already finished; confirm its recovery instead"}
		}
		if !forceTerminableKind(kind, allowDesktop, allowBoard) {
			return false, &QueueFailure{409, "task has no operation cleanup recovery"}
		}
		document, err := readJournalResult(saved)
		if err != nil {
			return false, err
		}
		now := desktopJournalTime()
		// A queued task never entered its adapter, so ending it is a plain
		// cancellation. A dispatched task keeps an honest unknown outcome and
		// its holds move to recovery, which is how a collector restart records
		// the same uncertainty.
		nextState, nextOutcome := "interrupted", "unknown"
		if journalOutcome(document) == "not-issued" {
			// Nothing was dispatched, so the active holds can be released and
			// no recovery confirmation is owed.
			nextState, nextOutcome = "cancelled", "not-issued"
			document["cleanup_confirmed"] = json.RawMessage("true")
		} else {
			document["cleanup_confirmed"] = json.RawMessage("false")
		}
		document["_task_outcome"] = json.RawMessage(`"` + nextOutcome + `"`)
		confirmation, err := json.Marshal(manualRecoveryConfirmation{Stopped: true, Actor: req.Actor,
			Reason: reason, ConfirmedAt: now, PreviousUpdated: *req.ExpectedUpdated})
		if err != nil {
			return false, err
		}
		document["force_termination"] = confirmation
		encoded, err := json.Marshal(document)
		if err != nil {
			return false, err
		}
		result, err := tx.ExecContext(ctx, `UPDATE tasks SET state=?,result=?,error=?,updated=?
			WHERE id=? AND updated=? AND state IN ('queued','running')`,
			nextState, string(encoded), terminationMessage, now, req.TaskID, *req.ExpectedUpdated)
		if err != nil {
			return false, err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return false, err
		}
		if count != 1 {
			return false, stale
		}
		if nextState == "interrupted" {
			if _, err := tx.ExecContext(ctx, `UPDATE flash_resource_holds SET state='recovery',updated=?
				WHERE task_id=? AND state='active'`, now, req.TaskID); err != nil {
				return false, err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE flash_details SET document=json_set(document,
				'$.recovery_required',json('true'),'$.cleanup_confirmed',json('false'))
				WHERE task_id=? AND json_valid(document)
				AND json_type(document,'$.recovery_required') IS NOT NULL`, req.TaskID); err != nil {
				return false, err
			}
		} else if _, err := tx.ExecContext(ctx, `DELETE FROM flash_resource_holds
			WHERE task_id=? AND state='active'`, req.TaskID); err != nil {
			return false, err
		}
		audit, err := forceTerminationBoards(ctx, tx, req.TaskID)
		if err != nil {
			return false, err
		}
		for _, serial := range audit {
			if _, err := tx.ExecContext(ctx, `INSERT INTO events(serial,ts,actor,action,detail)
				VALUES(?,?,?,'operation-force-terminated',?)`, serial, now, req.Actor, req.TaskID+": "+reason); err != nil {
				return false, err
			}
		}
		return true, nil
	})
}

const terminationMessage = "operator terminated the task; execution outcome may be partial"

func forceTerminableKind(kind string, allowDesktop, allowBoard bool) bool {
	switch kind {
	case flashPrepareKind, flashProbeKind, flashPreviewKind, imagePrepareKind, ramBootKind,
		shellBoardTask, "team-plan", imageDownloadKind:
		return allowBoard
	case desktopTaskKind:
		return allowDesktop
	}
	return boundBoardTaskKind(kind) && allowBoard
}

// forceTerminationBoards names the boards the task targeted, so the audit row
// lands on the board timeline instead of being invented for an unattached task.
func forceTerminationBoards(ctx context.Context, tx *sql.Tx, taskID string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT serial FROM task_targets
		WHERE task_id=? AND serial IS NOT NULL AND serial<>'' ORDER BY serial`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var serials []string
	for rows.Next() {
		var serial string
		if err := rows.Scan(&serial); err != nil {
			return nil, err
		}
		serials = append(serials, serial)
	}
	return serials, rows.Err()
}

func manualRecoveryHolds(ctx context.Context, tx *sql.Tx, taskID string) ([]recoveryHold, error) {
	rows, err := tx.QueryContext(ctx, `SELECT resource,state FROM flash_resource_holds
		WHERE task_id=? ORDER BY resource`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var holds []recoveryHold
	for rows.Next() {
		var hold recoveryHold
		if err := rows.Scan(&hold.Resource, &hold.State); err != nil {
			return nil, err
		}
		holds = append(holds, hold)
	}
	return holds, rows.Err()
}
