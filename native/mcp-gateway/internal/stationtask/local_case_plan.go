//go:build decklab_registry_slice

package stationtask

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
)

// A plan owns only the order of its children. The original child journals
// still own the board, USB generation, leases, cancellation and recovery.
// This is deliberately not a second queue or a second set of board holds.
type PlanAdmission struct {
	Actor, Client, RequestID, TaskID, Digest, Serial, ConnectionID string
	Definition                                                     json.RawMessage
	Steps                                                          int
}

func (r *LocalRegistry) AdmitPlan(ctx context.Context, p PlanAdmission) (Accepted, error) {
	if p.Actor == "" || !requestIDPattern.MatchString(p.RequestID) || !taskReceiptID.MatchString(p.TaskID) ||
		!desktopDigest.MatchString(p.Digest) || len(p.Definition) > 24<<10 || !json.Valid(p.Definition) || p.Steps < 1 || p.Steps > 32 {
		return Accepted{}, &QueueFailure{400, "invalid test plan"}
	}
	return useLocal(ctx, r, true, func(ctx context.Context, db *sql.Conn) (Accepted, error) {
		return desktopTransaction(ctx, db, func(tx *sql.Tx) (Accepted, error) {
			var id, digest, kind string
			err := tx.QueryRowContext(ctx, boardSavedRequest, p.Actor, p.RequestID).Scan(&id, &digest, &kind)
			if err == nil {
				if kind != "case-plan" || subtle.ConstantTimeCompare([]byte(digest), []byte(p.Digest)) != 1 {
					return Accepted{}, boardRequestConflict()
				}
				return Accepted{TaskID: id, Replayed: true}, nil
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return Accepted{}, err
			}
			if err = checkTeamAttachment(ctx, tx, teamRunPlan{Serial: p.Serial, ConnectionID: p.ConnectionID}); err != nil {
				return Accepted{}, err
			}
			var busy bool
			err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM tasks t JOIN task_board_targets b ON b.task_id=t.id
        WHERE t.kind='case-plan' AND t.state='running' AND b.serial=?)`, p.Serial).Scan(&busy)
			if err != nil {
				return Accepted{}, err
			}
			if busy {
				return Accepted{}, &QueueFailure{423, "当前板卡已有测试计划在执行"}
			}
			if err = requireTeamBoardIdle(ctx, tx, p.Serial, ""); err != nil {
				return Accepted{}, err
			}
			now := desktopJournalTime()
			result, _ := json.Marshal(map[string]any{"_task_outcome": "not-issued", "case_plan": p.Definition})
			progress, _ := json.Marshal(map[string]any{"phase": "case-plan", "done": 0, "total": p.Steps})
			for _, q := range []struct {
				sql  string
				args []any
			}{
				{`INSERT INTO tasks (id,kind,actor,client_id,state,progress,result,error,created,updated,cancel_requested)
        VALUES(?,'case-plan',?,?,'running',?,?,'',?,?,0)`, []any{p.TaskID, p.Actor, p.Client, string(progress), string(result), now, now}},
				{"INSERT INTO task_board_targets(task_id,serial) VALUES(?,?)", []any{p.TaskID, p.Serial}},
				{"INSERT INTO task_targets(task_id,serial,connection_id) VALUES(?,?,?)", []any{p.TaskID, p.Serial, p.ConnectionID}},
				{"INSERT INTO flash_requests(actor,request_id,input_digest,task_id) VALUES(?,?,?,?)", []any{p.Actor, p.RequestID, p.Digest, p.TaskID}},
			} {
				if _, err = tx.ExecContext(ctx, q.sql, q.args...); err != nil {
					return Accepted{}, err
				}
			}
			return Accepted{TaskID: p.TaskID}, nil
		})
	})
}

// A false return means stop dispatch. Even a cancelled plan may still need
// the final receipt of a child that crossed the dispatch boundary.
func (r *LocalRegistry) PlanCheckpoint(ctx context.Context, id, actor, state, outcome, message string, progress, report json.RawMessage) (bool, error) {
	if !taskReceiptID.MatchString(id) || actor == "" || len(message) > 512 ||
		state != "running" && state != "completed" && state != "cancelled" && state != "failed" && state != "interrupted" ||
		outcome != "not-issued" && outcome != "issued" && outcome != "observed" && outcome != "verified" && outcome != "unknown" ||
		state == "completed" && outcome != "verified" || len(progress) > 4096 || len(report) > 128<<10 ||
		!json.Valid(progress) || !json.Valid(report) {
		return false, &QueueFailure{400, "invalid test plan checkpoint"}
	}
	return useLocal(ctx, r, true, func(ctx context.Context, db *sql.Conn) (bool, error) {
		return desktopTransaction(ctx, db, func(tx *sql.Tx) (bool, error) {
			var cancel bool
			e := tx.QueryRowContext(ctx, `SELECT cancel_requested FROM tasks WHERE id=? AND actor=? AND kind='case-plan' AND state='running'`, id, actor).Scan(&cancel)
			if errors.Is(e, sql.ErrNoRows) {
				return false, &QueueFailure{409, "test plan no longer active"}
			}
			if e != nil {
				return false, e
			}
			if cancel && state == "completed" {
				state = "cancelled"
				outcome = "observed"
				message = "已取消后续步骤，请核对最后一项回执"
			}
			_, e = tx.ExecContext(ctx, `UPDATE tasks SET state=?,progress=?,result=json_set(result,'$._task_outcome',?,'$.report',json(?)),updated=?,error=? WHERE id=?`,
				state, string(progress), outcome, string(report), desktopJournalTime(), message, id)
			return !cancel, e
		})
	})
}

// Web can be restarted independently of the collector. An abandoned runner
// cannot advance past the next checkpoint. Do not touch its child tasks.
func (r *LocalRegistry) ExpirePlans(ctx context.Context) error {
	_, err := useLocal(ctx, r, true, func(ctx context.Context, db *sql.Conn) (sql.Result, error) {
		now := desktopJournalTime()
		return db.ExecContext(ctx, `UPDATE tasks SET state='interrupted',updated=?,result=json_set(result,'$._task_outcome','unknown'),
      error='计划协调已中断，请核对原步骤的回执' WHERE kind='case-plan' AND state='running' AND updated<?`, now, now-300)
	})
	return err
}
