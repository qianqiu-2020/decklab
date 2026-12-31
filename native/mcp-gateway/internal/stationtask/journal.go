package stationtask

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"
)

// QueueRequest carries the authenticated request already validated by the caller.
type QueueRequest struct {
	TaskID        string `json:"task_id"`
	Operation     string `json:"operation"`
	Requester     string `json:"requester"`
	TracksOutcome bool   `json:"tracks_outcome"`
}

type QueueFailure struct {
	Status int
	Detail string
}

func (q *QueueFailure) Error() string { return q.Detail }

type resourceTaskConflict struct {
	*QueueFailure
	TaskID string
}

func (e *resourceTaskConflict) Unwrap() error { return e.QueueFailure }

var ErrJournalConnection = errors.New("task journal connection must close")

// A stopped task can still require confirmed cleanup before its actor's
// resources may be reused. Include historical holds from every task kind.
func actorStopped(ctx context.Context, conn *sql.Conn, actor string) (bool, error) {
	var active bool
	err := conn.QueryRowContext(ctx, `SELECT
		EXISTS (SELECT 1 FROM tasks WHERE actor=? AND kind IS NOT 'command-session' AND
			(state IN ('queued','running') OR (
				json_extract(result,'$.cleanup_confirmed')=0 AND
				COALESCE(json_extract(result,'$.recovery_confirmation.confirmed_stopped'),0)!=1)))
		OR EXISTS (SELECT 1 FROM flash_resource_holds h JOIN tasks t ON t.id=h.task_id
			WHERE t.actor=? AND h.state IN ('active','recovery'))
		OR EXISTS (SELECT 1 FROM link_leases WHERE actor=? AND state!='released')`, actor, actor, actor).Scan(&active)
	return err == nil && !active, err
}

// VerifyRegistry checks the on-disk identity without changing the schema.
// Both shipped WAL layout versions are supported.
func VerifyRegistry(ctx context.Context, db *sql.Conn) error {
	var application, version int
	var journal string
	if err := db.QueryRowContext(ctx, "PRAGMA application_id").Scan(&application); err != nil {
		return fmt.Errorf("read registry identity: %w", err)
	}
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return fmt.Errorf("read registry schema: %w", err)
	}
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journal); err != nil {
		return fmt.Errorf("read registry journal mode: %w", err)
	}
	if application != 0x444C5247 || (version != 16 && version != 17) || journal != "wal" {
		return errors.New("unsupported DeckLab registry identity, schema or journal mode")
	}
	return nil
}

// Schedule adapts the canonical queue plan to the existing SQLite journal.
// The caller configures the driver to start BEGIN IMMEDIATE so reading the
// current task and committing its transition are one write transaction.
func Schedule(ctx context.Context, db *sql.Conn, request QueueRequest) (changedTask bool, err error) {
	if !taskReceiptID.MatchString(request.TaskID) {
		return false, &QueueFailure{404, "task not found"}
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin task transition: %w", err)
	}
	defer func() {
		if rollback := tx.Rollback(); rollback != nil && !errors.Is(rollback, sql.ErrTxDone) {
			err = errors.Join(err, ErrJournalConnection, fmt.Errorf("roll back task transition: %w", rollback))
		}
	}()

	row := queueSnapshot{
		Operation: request.Operation, Requester: request.Requester, TracksOutcome: request.TracksOutcome,
	}
	var saved sql.NullString
	var cancelled int64
	var kind string
	err = tx.QueryRowContext(ctx,
		"SELECT actor,state,result,cancel_requested,kind FROM tasks WHERE id=?", request.TaskID).
		Scan(&row.Actor, &row.State, &saved, &cancelled, &kind)
	if errors.Is(err, sql.ErrNoRows) {
		return false, &QueueFailure{404, "task not found"}
	}
	if err != nil {
		return false, fmt.Errorf("read task transition: %w", err)
	}
	if kind == commandSessionKind {
		return false, &QueueFailure{409, "请用 active_command_id 取消当前命令。核对命令结果后归还板卡，命令会话将自动结束"}
	}
	result, err := readJournalResult(saved)
	if err != nil {
		return false, err
	}
	row.CancelRequested = cancelled != 0
	row.Outcome = journalOutcome(result)
	row.CleanupUncertain = bytes.Equal(bytes.TrimSpace(result["cleanup_confirmed"]), []byte("false"))
	plan, err := planQueue(row)
	if err != nil {
		return false, &QueueFailure{503, "native task policy unavailable"}
	}
	switch plan.Action {
	case "forbidden":
		return false, &QueueFailure{403, "cannot cancel another actor task"}
	case "unchanged":
		return false, nil
	}

	// Revalidate the original row just as the Python transaction does.
	const expected = " WHERE id=? AND state=? AND result IS ? AND cancel_requested=?"
	now := time.Now()
	updated := float64(now.Unix()) + float64(now.Nanosecond())/1e9
	var changed sql.Result
	if plan.Action == "signal" {
		// Personal MCP has no stop-plan tool. Decide in the same
		// transaction as issue so the UI never reports a fictitious stop.
		if (row.Outcome == "issued" || row.Outcome == "observed") &&
			string(result["source"]) == `"titanx"` && string(result["personal"]) == "true" {
			return false, &QueueFailure{409, "个人计划已派发，请在 TitanX 停止原计划。DeckLab 会继续跟踪结果"}
		}
		changed, err = tx.ExecContext(ctx, "UPDATE tasks SET cancel_requested=1,updated=?"+expected,
			updated, request.TaskID, row.State, saved, cancelled)
	} else {
		result["_task_outcome"] = json.RawMessage(strconv.Quote(plan.Outcome))
		encoded, encodeErr := json.Marshal(result)
		if encodeErr != nil {
			return false, encodeErr
		}
		message := ""
		if plan.Action == "cancel" {
			message = "task cancelled"
		}
		changed, err = tx.ExecContext(ctx,
			"UPDATE tasks SET state=?,result=?,error=?,cancel_requested=?,updated=?"+expected,
			plan.State, string(encoded), message, plan.Action == "cancel", updated,
			request.TaskID, row.State, saved, cancelled)
	}
	if err != nil {
		return false, fmt.Errorf("write task transition: %w", err)
	}
	count, err := changed.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("verify task transition: %w", err)
	}
	if count != 1 {
		return false, errors.New("task row changed during its write transaction")
	}
	// updated and progress can both change while the executor is winding
	// down. Preserve the first accepted cancellation in this transaction.
	if request.Operation == "cancel" && !row.CancelRequested {
		if _, err := tx.ExecContext(ctx, "INSERT INTO task_cancellations(task_id,requested_at) VALUES(?,?)", request.TaskID, updated); err != nil {
			return false, fmt.Errorf("record cancellation time: %w", err)
		}
	}
	if plan.Hold == "release-active" {
		_, err = tx.ExecContext(ctx,
			"DELETE FROM flash_resource_holds WHERE task_id=? AND state='active'", request.TaskID)
		if err != nil {
			return false, fmt.Errorf("release unstarted task holds: %w", err)
		}
	}
	if plan.Action == "cancel" {
		// The task becomes terminal even when cleanup is uncertain, so the
		// station enumeration hold must not outlive it. No worker remains to
		// release it, and a leaked shared hold would block identification
		// forever. Physical holds stay in 'active' for manual recovery.
		if err = releaseUSBEnumeration(ctx, tx, request.TaskID); err != nil {
			return false, fmt.Errorf("release cancelled task enumeration hold: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		// A driver error can leave the SQLite transaction alive even though
		// database/sql has already marked the Tx done. Drop this connection.
		return false, errors.Join(ErrJournalConnection,
			fmt.Errorf("commit task transition, query the original row: %w", err))
	}
	return request.Operation != "claim" || plan.Action == "start", nil
}

func readJournalResult(saved sql.NullString) (map[string]json.RawMessage, error) {
	result := make(map[string]json.RawMessage)
	if !saved.Valid {
		return result, nil
	}
	raw := bytes.TrimSpace([]byte(saved.String))
	if !json.Valid(raw) {
		return nil, errors.New("invalid task result JSON")
	}
	if raw[0] != '{' {
		return result, nil
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, err
	}
	return result, nil
}

func journalOutcome(result map[string]json.RawMessage) string {
	var value string
	_ = json.Unmarshal(result["_task_outcome"], &value)
	switch value {
	case "not-issued", "issued", "acknowledged", "observed", "verified", "unknown":
		return value
	default:
		return "unknown"
	}
}
