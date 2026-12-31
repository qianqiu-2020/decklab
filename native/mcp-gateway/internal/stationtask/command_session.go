package stationtask

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
)

// The lease is the session lifetime. A serial reconnection starts a separate
// history, even if the owner retained its board lease across enumeration.
// Never use this display ID as a credential.
const commandSessionKind = "command-session"

func commandSessionID(q boardAdmission, client string) string {
	raw, _ := json.Marshal([]any{q.Actor, client, q.Serial, q.ConnectionID, q.Proof.ID, q.Proof.Generation})
	key := sha256.Sum256(raw)
	return hex.EncodeToString(key[:12])
}

// Called in the ordinary command admission transaction, after checking the
// lease and the attachment. Only the in-flight command owns resources or
// counts towards worker capacity. The session itself never issues anything.
func appendCommand(ctx context.Context, tx *sql.Tx, q boardAdmission, client, id string, now float64, binding *boardTaskBinding) error {
	session := commandSessionID(q, client)
	var seq int64
	err := tx.QueryRowContext(ctx, `SELECT json_extract(t.result,'$.command_count') FROM tasks t
		JOIN task_targets x ON x.task_id=t.id WHERE t.id=? AND t.kind='command-session'
		AND t.state='running' AND t.actor=? AND t.client_id=? AND x.serial=? AND x.connection_id=?
		AND json_extract(t.result,'$.reservation_id')=? AND json_extract(t.result,'$.lease_generation')=?`,
		session, q.Actor, client, q.Serial, q.ConnectionID, q.Proof.ID, q.Proof.Generation).Scan(&seq)
	if errors.Is(err, sql.ErrNoRows) {
		_, err = tx.ExecContext(ctx, `INSERT INTO tasks(id,kind,actor,client_id,state,progress,result,error,created,updated,cancel_requested)
			VALUES (?,'command-session',?,?,'running','{}',json_object('_task_outcome','issued','reservation_id',?,
				'lease_generation',?,'command_count',1,'last_command_id',?),'',?,?,0)`,
			session, q.Actor, client, q.Proof.ID, q.Proof.Generation, id, now, now)
		if err == nil && q.Proof.Channel != "" {
			_, err = tx.ExecContext(ctx, `UPDATE tasks SET result=json_set(result,'$.lease_channel',?) WHERE id=?`, q.Proof.Channel, session)
		}
		if err == nil && binding.SessionName != "" {
			_, err = tx.ExecContext(ctx, `UPDATE tasks SET result=json_set(result,'$.session_name',?) WHERE id=?`, binding.SessionName, session)
		}
		if err == nil {
			_, err = tx.ExecContext(ctx, "INSERT INTO task_targets(task_id,serial,connection_id) VALUES(?,?,?)", session, q.Serial, q.ConnectionID)
		}
		if err == nil {
			_, err = tx.ExecContext(ctx, "INSERT INTO task_board_targets(task_id,serial) VALUES(?,?)", session, q.Serial)
		}
	} else if err == nil {
		_, err = tx.ExecContext(ctx, `UPDATE tasks SET updated=?,result=json_set(result,'$.command_count',?,'$.last_command_id',?) WHERE id=?`,
			now, seq+1, id, session)
	}
	if err != nil {
		return err
	}
	binding.CommandSessionID, binding.CommandIndex = session, seq+1
	_, err = tx.ExecContext(ctx, `INSERT INTO command_steps(id,session_id,seq,request_id,kind,created) VALUES(?,?,?,?,?,?)`,
		id, session, seq+1, q.RequestID, q.Kind, now)
	return err
}

// A failed, cancelled, interrupted or still protected command keeps its
// ordinary task row and the original recovery/cancellation path. Fold only
// confirmed exits. All changes, including the request index and any sealed
// files, commit with the terminal transition. There is no read-after-delete
// gap and no second dispatcher.
func archiveCommand(ctx context.Context, tx *sql.Tx, id string, b boardTaskBinding, exit uint8) error {
	var safe bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tasks WHERE id=? AND state='completed'
		AND cancel_requested=0) AND NOT EXISTS(SELECT 1 FROM flash_resource_holds WHERE task_id=?)
		AND NOT EXISTS(SELECT 1 FROM transfer_artifacts WHERE task_id=? AND state NOT IN ('available','consumed','deleted','failed','expired'))`,
		id, id, id).Scan(&safe); err != nil || !safe {
		return err
	}
	session := b.CommandSessionID
	writes := []struct {
		query string
		args  []any
		one   bool
	}{
		// These fields are indexed or shared by the parent. Restore them
		// only for an individual receipt. Keep all other binding evidence.
		{`UPDATE command_steps SET (updated,exit_code,result,progress,document)=
			(SELECT t.updated,?,t.result,t.progress,json_remove(d.document,'$.command_session_id','$.command_index',
				'$.attempt_id','$.board_lease_id','$.board_lease_generation')
				FROM tasks t JOIN flash_details d ON d.task_id=t.id WHERE t.id=?)
			WHERE session_id=? AND id=? AND seq=? AND request_id=? AND result IS NULL`,
			[]any{exit, id, session, id, b.CommandIndex, b.Attempt}, true},
		{"UPDATE flash_requests SET task_id=? WHERE task_id=? AND request_id=?", []any{session, id, b.Attempt}, true},
		{"UPDATE transfer_artifacts SET task_id=? WHERE task_id=?", []any{session, id}, false},
		{"DELETE FROM flash_details WHERE task_id=?", []any{id}, true},
		{"DELETE FROM task_targets WHERE task_id=?", []any{id}, true},
		{"DELETE FROM task_board_targets WHERE task_id=?", []any{id}, true},
		{"DELETE FROM tasks WHERE id=?", []any{id}, true},
	}
	for _, w := range writes {
		done, err := tx.ExecContext(ctx, w.query, w.args...)
		if err != nil {
			return err
		}
		if w.one {
			n, err := done.RowsAffected()
			if err != nil || n != 1 {
				return errors.New("inconsistent command session journal")
			}
		}
	}
	return nil
}

// This is also the source for legacy round evidence and private serial
// windows. Keep original IDs and original timestamps; only the target row
// belongs to the parent after compaction.
const commandHistory = `(SELECT id,kind,actor,created,updated,state,result,id AS owner_id
	FROM tasks WHERE kind IN ('adb-command','ssh-command','serial-command')
	UNION ALL SELECT c.id,c.kind,p.actor,c.created,c.updated,'completed',c.result,c.session_id
	FROM command_steps c JOIN tasks p ON p.id=c.session_id WHERE c.result IS NOT NULL)`

type commandStats struct {
	Count      int64
	Succeeded  int64
	Unknown    int64
	Cancelled  int64
	Active     string
	Cancelling bool
	Updated    float64
}

func (c commandStats) failed() int64 {
	n := c.Count - c.Succeeded - c.Unknown - c.Cancelled
	if c.Active != "" {
		n--
	}
	return n
}

// Only exceptional and currently running steps need a join to the full
// journal. A nonzero exit is an observed failure, never a successful step.
// exit_code precedes the potentially large output in the table. Reading
// summaries and pages never has to parse an archived command's output.
const commandRows = ` FROM command_steps c LEFT JOIN tasks t ON c.exit_code IS NULL AND t.id=c.id WHERE c.session_id=?`
const stepExit = `coalesce(c.exit_code,json_extract(t.result,'$.serial_receipt.exit_code'),
	json_extract(t.result,'$.adb_receipt.exit_code'),json_extract(t.result,'$.ssh_receipt.exit_code'))`

func readCommandStats(ctx context.Context, db journalReader, id string) (commandStats, error) {
	var s commandStats
	err := db.QueryRowContext(ctx, `SELECT count(*),
		count(CASE WHEN c.exit_code=0 OR (t.state='completed' AND json_extract(t.result,'$._task_outcome')='observed'
			AND json_extract(t.result,'$.cleanup_confirmed')=1 AND `+stepExit+`=0) THEN 1 END),
		count(CASE WHEN t.state NOT IN ('queued','running') AND coalesce(json_extract(t.result,'$._task_outcome'),'unknown')='unknown' THEN 1 END),
		count(CASE WHEN t.state='cancelled' AND json_extract(t.result,'$._task_outcome')<>'unknown' THEN 1 END),
		coalesce(max(CASE WHEN t.state IN ('queued','running') THEN t.id END),''),
		coalesce(max(CASE WHEN t.state IN ('queued','running') THEN t.cancel_requested END),0),
		max(coalesce(c.updated,t.updated))`+commandRows, id).Scan(&s.Count, &s.Succeeded, &s.Unknown, &s.Cancelled, &s.Active, &s.Cancelling, &s.Updated)
	return s, err
}

func sessionSummary(ctx context.Context, db journalReader, record *TaskReceipt) error {
	var result map[string]json.RawMessage
	if err := json.Unmarshal(record.Result, &result); err != nil {
		return err
	}
	if channel := result["lease_channel"]; channel != nil {
		if err := json.Unmarshal(channel, &record.LeaseChannel); err != nil {
			return err
		}
		if err := json.Unmarshal(result["lease_generation"], &record.LeaseGeneration); err != nil {
			return err
		}
		if name := result["session_name"]; name != nil {
			if err := json.Unmarshal(name, &record.SessionName); err != nil {
				return err
			}
		}
	}
	if record.State != "running" && string(result["lease_released"]) == "true" {
		// Release freezes the summary together with the last command.
		return nil
	}
	s, err := readCommandStats(ctx, db, record.ID)
	if err != nil {
		return err
	}
	var total int64
	if json.Unmarshal(result["command_count"], &total) != nil || total != s.Count || total < 1 {
		return errors.New("command session history incomplete")
	}
	for name, v := range map[string]any{"successful_commands": s.Succeeded, "failed_commands": s.failed(), "unknown_commands": s.Unknown, "cancelled_commands": s.Cancelled} {
		result[name], _ = json.Marshal(v)
	}
	phase, lease := "closed", "released"
	if record.State == "running" {
		// Admission has already verified the caller and its proof. A fleet
		// lease belongs to the allocator, not the delegated command actor.
		// Follow the exact board, lease ID and generation for status only.
		err = db.QueryRowContext(ctx, `SELECT CASE WHEN o.state='active' AND o.expires>? THEN 'active' ELSE 'recovery' END
			FROM tasks t JOIN task_board_targets b ON b.task_id=t.id JOIN `+executionOwners+` o ON o.serial=b.serial
			WHERE t.id=? AND o.id=json_extract(t.result,'$.reservation_id') AND o.generation=json_extract(t.result,'$.lease_generation')`,
			desktopJournalTime(), record.ID).Scan(&lease)
		if errors.Is(err, sql.ErrNoRows) {
			lease = "changed"
		} else if err != nil {
			return err
		}
		phase = "waiting"
		if lease != "active" {
			record.State, record.Outcome, phase = "interrupted", json.RawMessage(`"unknown"`), "recovery"
		}
	}
	result["lease_state"], _ = json.Marshal(lease)
	if s.Active != "" {
		phase = "executing"
		result["active_command_id"], _ = json.Marshal(s.Active)
		if s.Cancelling {
			result["active_cancel_requested"] = json.RawMessage("true")
		}
	}
	record.Progress, _ = json.Marshal(map[string]any{"phase": phase, "done": s.Succeeded + s.failed() + s.Cancelled + s.Unknown, "total": s.Count})
	record.Result, err = json.Marshal(result)
	record.Updated = max(record.Updated, s.Updated)
	return err
}

func closeCommandSessions(ctx context.Context, tx *sql.Tx, serial string, owner *boardLeaseRow, interrupted bool, now float64) error {
	ids, err := readStrings(ctx, tx, `SELECT t.id FROM tasks t JOIN task_board_targets b ON b.task_id=t.id
		WHERE t.kind='command-session' AND t.state='running' AND b.serial=? AND json_extract(t.result,'$.reservation_id')=?
		AND json_extract(t.result,'$.lease_generation')=?`, serial, owner.ID, owner.Generation)
	if err != nil {
		return err
	}
	for _, id := range ids {
		s, err := readCommandStats(ctx, tx, id)
		if err != nil {
			return err
		}
		if s.Active != "" || s.Count == 0 {
			return &QueueFailure{423, "command session is still active"}
		}
		state, outcome := "completed", "observed"
		if s.Succeeded != s.Count {
			state = "failed"
		}
		if s.Unknown > 0 {
			outcome = "unknown"
		}
		if interrupted {
			state, outcome = "interrupted", "unknown"
		}
		updated, err := tx.ExecContext(ctx, `UPDATE tasks SET state=?,updated=?,
			progress=json_object('phase','closed','done',?,'total',?),
			result=json_set(result,'$._task_outcome',?,'$.lease_released',json('true'),'$.lease_state','released',
				'$.successful_commands',?,'$.failed_commands',?,'$.unknown_commands',?,'$.cancelled_commands',?)
			WHERE id=? AND json_extract(result,'$.command_count')=?`,
			state, now, s.Count, s.Count, outcome, s.Succeeded, s.failed(), s.Unknown, s.Cancelled, id, s.Count)
		if err != nil {
			return err
		}
		if n, err := updated.RowsAffected(); err != nil || n != 1 {
			return errors.New("command session history incomplete")
		}
	}
	return nil
}

// Metadata only. Full, redacted output is fetched with the immutable command
// ID, never duplicated across every page or every poll of the session.
type commandItem struct {
	Index     int64   `json:"index"`
	ID        string  `json:"id"`
	RequestID string  `json:"request_id"`
	Kind      string  `json:"kind"`
	State     string  `json:"state"`
	Outcome   string  `json:"outcome"`
	ExitCode  *uint8  `json:"exit_code"`
	Created   float64 `json:"created"`
	Updated   float64 `json:"updated"`
	Elapsed   int64   `json:"elapsed_seconds"`
	Cleanup   *bool   `json:"cleanup_confirmed,omitempty"`
	Recovered bool    `json:"recovery_confirmed,omitempty"`
	Cancelled bool    `json:"cancel_requested,omitempty"`
	Error     string  `json:"error,omitempty"`
}

type commandPage struct {
	Commands []commandItem `json:"commands"`
	Next     int64         `json:"next_after"`
	More     bool          `json:"has_more"`
}

func readCommandPage(ctx context.Context, db journalReader, id string, after int64, limit int) (*commandPage, error) {
	rows, err := db.QueryContext(ctx, `SELECT c.seq,c.id,c.request_id,c.kind,c.created,coalesce(c.updated,t.updated),
		CASE WHEN c.exit_code IS NOT NULL THEN 'completed' ELSE t.state END,
		CASE WHEN c.exit_code IS NOT NULL THEN 'observed' ELSE coalesce(json_extract(t.result,'$._task_outcome'),'unknown') END,
		`+stepExit+`,
		CASE WHEN c.exit_code IS NOT NULL THEN 1 ELSE json_extract(t.result,'$.cleanup_confirmed') END,
		coalesce(json_extract(t.result,'$.recovery_confirmation.confirmed_stopped'),0),
		coalesce(t.cancel_requested,0),coalesce(t.error,'')`+commandRows+` AND c.seq>? ORDER BY c.seq LIMIT ?`, id, after, limit+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	page := commandPage{Commands: []commandItem{}, Next: after}
	now := desktopJournalTime()
	for rows.Next() {
		if len(page.Commands) == limit {
			page.More = true
			break
		}
		var c commandItem
		if err := rows.Scan(&c.Index, &c.ID, &c.RequestID, &c.Kind, &c.Created, &c.Updated, &c.State, &c.Outcome, &c.ExitCode, &c.Cleanup, &c.Recovered, &c.Cancelled, &c.Error); err != nil {
			return nil, err
		}
		end := c.Updated
		if c.State == "running" || c.State == "queued" {
			end = now
		}
		c.Elapsed = int64(max(0, end-c.Created))
		page.Commands = append(page.Commands, c)
		page.Next = c.Index
	}
	return &page, rows.Err()
}
