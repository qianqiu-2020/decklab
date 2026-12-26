//go:build decklab_registry_slice

package stationaccess

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// MCPJournal binds handles to authenticated principals. The task registry
// owns job execution, device reservations, receipts and logs. Do not copy
// bearer tokens, arguments, lease proofs or log bodies into this table.
type MCPJournal struct{ db *sql.DB }

func (s *Store) MCPTasks() *MCPJournal { return &MCPJournal{s.db.DB} }

type MCPTask struct {
	ID, Actor, Tool, Replay   string
	Created, Updated, Expires int64 // Unix milliseconds
	Status, Message, Receipts string
	Sealed                    []byte // only for a Web wait without a collector receipt
}

const mcpTaskColumns = "id,actor,tool,replay,created,updated,expires,status,message,receipts,sealed"

func (j *MCPJournal) read(ctx context.Context, actor, column, key string, now time.Time) (*MCPTask, error) {
	var t MCPTask
	var replay sql.NullString
	err := j.db.QueryRowContext(ctx, "SELECT "+mcpTaskColumns+" FROM mcp_tasks WHERE actor=? AND "+column+"=? AND expires>?", actor, key, now.UnixMilli()).
		Scan(&t.ID, &t.Actor, &t.Tool, &replay, &t.Created, &t.Updated, &t.Expires, &t.Status, &t.Message, &t.Receipts, &t.Sealed)
	if err != nil {
		return nil, err
	}
	t.Replay = replay.String
	return &t, nil
}

func (j *MCPJournal) Lookup(ctx context.Context, actor, id string, now time.Time) (*MCPTask, error) {
	return j.read(ctx, actor, "id", id, now)
}

func (j *MCPJournal) Replay(ctx context.Context, actor, key string, now time.Time) (*MCPTask, error) {
	return j.read(ctx, actor, "replay", key, now)
}

// Bind may race another response to an idempotent admission. Only the
// original handle may win. Never replace a binding or extend a retry's TTL.
func (j *MCPJournal) Bind(ctx context.Context, t *MCPTask) (*MCPTask, error) {
	if t.ID == "" || t.Actor == "" || t.Tool == "" || t.Created >= t.Expires {
		return nil, errors.New("invalid MCP task binding")
	}
	tx, err := j.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if t.Replay != "" {
		if _, err = tx.ExecContext(ctx, "DELETE FROM mcp_tasks WHERE replay=? AND expires<=?", t.Replay, t.Created); err != nil {
			return nil, err
		}
	}
	result, err := tx.ExecContext(ctx, "INSERT INTO mcp_tasks("+mcpTaskColumns+") VALUES(?,?,?,NULLIF(?,''),?,?,?,?,?,?,?) ON CONFLICT(replay) DO NOTHING",
		t.ID, t.Actor, t.Tool, t.Replay, t.Created, t.Updated, t.Expires, t.Status, t.Message, t.Receipts, t.Sealed)
	if err != nil {
		return nil, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	if n == 0 {
		return j.Replay(ctx, t.Actor, t.Replay, time.UnixMilli(t.Created))
	}
	return t, nil
}

// A late poll must never roll back a newer snapshot or a terminal state.
func (j *MCPJournal) Save(ctx context.Context, t *MCPTask, previous int64) (bool, error) {
	result, err := j.db.ExecContext(ctx, `UPDATE mcp_tasks SET updated=?,expires=?,status=?,message=?,sealed=?
		WHERE id=? AND actor=? AND updated=? AND status IN ('working','input_required')`,
		t.Updated, t.Expires, t.Status, t.Message, t.Sealed, t.ID, t.Actor, previous)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

func (j *MCPJournal) Expire(ctx context.Context, now time.Time) error {
	_, err := j.db.ExecContext(ctx, "DELETE FROM mcp_tasks WHERE expires<=?", now.UnixMilli())
	return err
}
