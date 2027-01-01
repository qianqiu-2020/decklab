//go:build decklab_registry_slice

package stationtask

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"

	"decklab/mcp-gateway/internal/stationcases"
)

// A plan owns only the order of its children. The original child journals
// still own the board, USB generation, leases, cancellation and recovery.
// This is deliberately not a second queue or a second set of board holds.
type PlanAdmission struct {
	Actor, Client, RequestID, TaskID, Digest, Serial, ConnectionID string
	Definition, Expanded                                           json.RawMessage
	Steps                                                          int
}

// Check the reviewed image and bind uploads in the admission transaction.
// Replaying the original parent returns above this check. Keep the upload
// receipt immutable and use existing plan rows as the record of its use.
func checkPlanInputs(ctx context.Context, tx *sql.Tx, p PlanAdmission) error {
	var refs stationcases.StepPlan
	if json.Unmarshal(p.Definition, &refs) != nil {
		return &QueueFailure{400, "invalid test plan"}
	}
	if len(refs.Steps) > 0 && refs.Steps[0].ImageTaskID != "" {
		image, err := latestPlanImage(ctx, tx, p.Serial)
		if err != nil {
			return err
		}
		if !image.Matches(refs.Steps) {
			return &QueueFailure{409, "板卡镜像或核对记录已变化，请重新生成计划"}
		}
	}
	seen := make(map[string]bool)
	for _, step := range refs.Steps {
		u := step.Temporary
		if u == nil {
			continue
		}
		if seen[u.RequestID] || !boardLeaseID.MatchString(u.RequestID) {
			return &QueueFailure{400, "invalid temporary upload request"}
		}
		seen[u.RequestID] = true
		var ok bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS (
            SELECT 1 FROM flash_requests r JOIN tasks t ON t.id=r.task_id JOIN task_targets d ON t.id=d.task_id
            WHERE r.actor=? AND r.request_id=? AND t.kind='file-upload' AND t.state='completed'
              AND t.cancel_requested=0 AND d.serial=? AND d.connection_id=?
              AND json_extract(t.result,'$._task_outcome')='verified'
              AND json_extract(t.result,'$.channel')='adb' AND json_type(t.result,'$.overwrite')='false'
              AND json_extract(t.result,'$.path')=? AND json_extract(t.result,'$.boot_id')=?
              AND json_extract(t.result,'$.sha256')=? AND json_extract(t.result,'$.size')=?
        ) AND NOT EXISTS (
            SELECT 1 FROM tasks t, json_each(t.result,'$.case_plan.steps') s
            WHERE t.actor=? AND t.kind='case-plan' AND json_extract(s.value,'$.temporary_upload.request_id')=?
        )`, p.Actor, u.RequestID, p.Serial, p.ConnectionID, "/run/decklab-"+u.RequestID, u.BootID, u.SHA256, u.Size, p.Actor, u.RequestID).Scan(&ok)
		if err != nil {
			return err
		}
		if !ok {
			return &QueueFailure{409, "本次上传未核实或已用于其他计划，请按原请求号核对"}
		}
	}
	return nil
}

func (r *LocalRegistry) AdmitPlan(ctx context.Context, p PlanAdmission) (Accepted, error) {
	if p.Actor == "" || !requestIDPattern.MatchString(p.RequestID) || !taskReceiptID.MatchString(p.TaskID) ||
		!desktopDigest.MatchString(p.Digest) || len(p.Definition) > 24<<10 || !json.Valid(p.Definition) || p.Expanded != nil && (len(p.Expanded) > 24<<10 || !json.Valid(p.Expanded)) || p.Steps < 1 || p.Steps > stationcases.MaxPlanSteps || p.Expanded != nil && p.Steps > 32 {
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
			if err = checkPlanInputs(ctx, tx, p); err != nil {
				return Accepted{}, err
			}
			if err = requireTeamBoardIdle(ctx, tx, p.Serial, ""); err != nil {
				return Accepted{}, err
			}
			now := desktopJournalTime()
			data := map[string]any{"_task_outcome": "not-issued", "case_plan": p.Definition}
			if p.Expanded != nil {
				data["expanded_steps"] = p.Expanded
			}
			result, _ := json.Marshal(data)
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
		state == "completed" && outcome != "verified" || len(progress) > 4096 || len(report) > 384<<10 ||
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

const expirePlansSQL = `UPDATE tasks SET state='interrupted',updated=?,result=json_set(result,'$._task_outcome','unknown'),
	error='计划协调已中断，请核对原步骤的回执' WHERE kind='case-plan' AND state='running' AND updated<?`

// Web can be restarted independently of the collector. An abandoned runner
// cannot advance past the next checkpoint. Do not touch its child tasks.
func (r *LocalRegistry) ExpirePlans(ctx context.Context) error {
	_, err := useLocalOp(ctx, r, true, "expire-plans", func(ctx context.Context, db *sql.Conn) (sql.Result, error) {
		now := desktopJournalTime()
		return db.ExecContext(ctx, expirePlansSQL, now, now-300)
	})
	return err
}
