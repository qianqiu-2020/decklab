//go:build decklab_registry_slice

package stationtask

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

// LinkRecord is keyed by the authenticated client and original request ID.
// Receipts contain only the public operation, its result and status, never
// request parameters. Keep the digest after archiving a result so an older
// client cannot dispatch the same request again.
type LinkRecord struct {
	Caller, RequestID, Digest, State string
	Created, Updated                 float64
	Receipt                          json.RawMessage
}

func readLinkRecord(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, caller, id string) (LinkRecord, error) {
	rec := LinkRecord{Caller: caller, RequestID: id}
	var payload string
	err := db.QueryRowContext(ctx, `SELECT digest,state,created,updated,receipt FROM link_requests WHERE caller=? AND request_id=?`, caller, id).Scan(&rec.Digest, &rec.State, &rec.Created, &rec.Updated, &payload)
	if errors.Is(err, sql.ErrNoRows) {
		return LinkRecord{}, nil
	}
	rec.Receipt = json.RawMessage(payload)
	return rec, err
}

func (r *LocalRegistry) LinkRequest(ctx context.Context, caller, id string) (LinkRecord, error) {
	return useLocal(ctx, r, false, func(ctx context.Context, c *sql.Conn) (LinkRecord, error) { return readLinkRecord(ctx, c, caller, id) })
}

// StartLinkRequest commits 'running' before any driver or wiring change.
// Only a newly inserted row can issue the operation.
func (r *LocalRegistry) StartLinkRequest(ctx context.Context, q LinkRecord) (bool, error) {
	if !requestIDPattern.MatchString(q.RequestID) || !desktopDigest.MatchString(q.Caller) || !desktopDigest.MatchString(q.Digest) || len(q.Receipt) > 8192 || !json.Valid(q.Receipt) {
		return false, &QueueFailure{400, "invalid channel request"}
	}
	return useLocal(ctx, r, true, func(ctx context.Context, c *sql.Conn) (bool, error) {
		now := desktopJournalTime()
		result, err := c.ExecContext(ctx, `INSERT INTO link_requests(caller,request_id,digest,state,created,updated,receipt)
 VALUES(?,?,?,'running',?,?,?) ON CONFLICT(caller,request_id) DO NOTHING`, q.Caller, q.RequestID, q.Digest, now, now, string(q.Receipt))
		if err != nil {
			return false, err
		}
		n, err := result.RowsAffected()
		return n == 1, err
	})
}

func (r *LocalRegistry) CompleteLinkRequest(ctx context.Context, q LinkRecord) error {
	if q.State != "completed" && q.State != "failed" && q.State != "unknown" || len(q.Receipt) > 65536 || !json.Valid(q.Receipt) {
		return &QueueFailure{400, "invalid channel receipt"}
	}
	_, err := useLocal(ctx, r, true, func(ctx context.Context, c *sql.Conn) (bool, error) {
		result, err := c.ExecContext(ctx, `UPDATE link_requests SET receipt=?, state=?,updated=?
 WHERE caller=? AND request_id=? AND digest=? AND state='running'`, string(q.Receipt), q.State, desktopJournalTime(), q.Caller, q.RequestID, q.Digest)
		if err != nil {
			return false, err
		}
		n, err := result.RowsAffected()
		if err == nil && n != 1 {
			return false, &QueueFailure{409, "channel request already finalized"}
		}
		return true, err
	})
	return err
}

type LinkBinding struct {
	Resource, Definition, Revision, Serial, Display string
}

func (r *LocalRegistry) LinkBindings(ctx context.Context) (map[string]LinkBinding, error) {
	return useLocal(ctx, r, false, func(ctx context.Context, c *sql.Conn) (map[string]LinkBinding, error) {
		rows, e := c.QueryContext(ctx, "SELECT resource,definition,revision,serial,display FROM link_bindings")
		if e != nil {
			return nil, e
		}
		defer rows.Close()
		out := map[string]LinkBinding{}
		for rows.Next() {
			var b LinkBinding
			if e := rows.Scan(&b.Resource, &b.Definition, &b.Revision, &b.Serial, &b.Display); e != nil {
				return nil, e
			}
			out[b.Resource] = b
		}
		return out, rows.Err()
	})
}

// The collector serializes a revision change against admission. The registry
// additionally fences held resources (including aliases and orphaned drivers)
// and validates the target in the same transaction as the binding.
func (r *LocalRegistry) SetLinkBinding(ctx context.Context, b LinkBinding, connection string) error {
	_, e := useLocal(ctx, r, true, func(ctx context.Context, c *sql.Conn) (bool, error) {
		return desktopTransaction(ctx, c, func(tx *sql.Tx) (bool, error) {
			var held bool
			if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM link_leases WHERE resource=? AND state!='released')", b.Resource).Scan(&held); err != nil {
				return false, err
			}
			if held {
				return false, &QueueFailure{423, "请先关闭该资源的所有通路会话"}
			}
			if b.Serial != "" {
				stmt := "SELECT 1 FROM boards WHERE serial=?"
				args := []any{b.Serial}
				if IsPortControlKey(b.Serial) {
					stmt = "SELECT 1 FROM managed_ports WHERE id=? AND connection_id=?"
					args = []any{b.Serial[len(PortControlPrefix):], connection}
				}
				var one int
				err := tx.QueryRowContext(ctx, stmt, args...).Scan(&one)
				if errors.Is(err, sql.ErrNoRows) {
					return false, &QueueFailure{409, "目标设备已变化，请重新选择"}
				}
				if err != nil {
					return false, err
				}
			}
			_, err := tx.ExecContext(ctx, `INSERT INTO link_bindings(resource,definition,revision,serial,display) VALUES(?,?,?,?,?)
 ON CONFLICT(resource) DO UPDATE SET definition=excluded.definition,revision=excluded.revision,serial=excluded.serial,display=excluded.display`, b.Resource, b.Definition, b.Revision, b.Serial, b.Display)
			return true, err
		})
	})
	return e
}
