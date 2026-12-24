package store

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
)

var tokenID = regexp.MustCompile(`^[a-f0-9]{24}$`)

func (s *Store) TokenIDs(ctx context.Context, project string) ([]string, error) {
	if !validText(project, 128) {
		return nil, invalid("invalid-text")
	}
	rows, err := s.db.QueryContext(ctx, "SELECT substr(token,1,24) FROM projects WHERE project=? ORDER BY rowid", project)
	return readRows(rows, err, func(row *sql.Rows) (string, error) {
		var token string
		err := row.Scan(&token)
		return token, err
	})
}

func (s *Store) RevokeToken(ctx context.Context, project, id string) error {
	if !tokenID.MatchString(id) {
		return invalid("invalid-token-id")
	}
	if !validText(project, 128) {
		return invalid("invalid-text")
	}
	_, err := transaction(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		out := struct{}{}
		result, err := tx.ExecContext(ctx, "DELETE FROM projects WHERE project=? AND substr(token,1,24)=?", project, id)
		if err != nil {
			return out, err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return out, err
		}
		if count == 0 {
			return out, &Error{404, "project-token-not-found"}
		}
		var remaining bool
		err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM projects WHERE project=?)", project).Scan(&remaining)
		if err != nil || remaining {
			return out, err
		}
		type active struct {
			id, state string
			node      *string
			revoked   bool
		}
		rows, err := tx.QueryContext(ctx, `SELECT a.id,a.state,a.node,COALESCE(n.revoked,0) FROM allocations a
			LEFT JOIN nodes n ON n.id=a.node WHERE a.project=? AND a.state!='released'`, project)
		items, err := readRows(rows, err, func(row *sql.Rows) (active, error) {
			var item active
			err := row.Scan(&item.id, &item.state, &item.node, &item.revoked)
			return item, err
		})
		if err != nil {
			return out, err
		}
		for _, item := range items {
			pending, err := pendingClaim(ctx, tx, item.id)
			if err != nil {
				return out, err
			}
			if pending != "" {
				if err := unissued(ctx, tx, item.id, pending); err != nil {
					return out, err
				}
			}
			if pending != "" || item.state == "queued" {
				if _, err := tx.ExecContext(ctx, "UPDATE allocations SET state='released' WHERE id=?", item.id); err != nil {
					return out, err
				}
			} else if !item.revoked {
				if err := s.releaseRevokedProject(ctx, tx, item.id, item.node); err != nil {
					return out, err
				}
			}
		}
		return out, nil
	})
	return err
}

func pendingClaim(ctx context.Context, tx *sql.Tx, id string) (string, error) {
	var pending string
	err := tx.QueryRowContext(ctx, "SELECT id FROM commands WHERE allocation=? AND kind='claim' AND status='queued'", id).Scan(&pending)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return pending, err
}

func (s *Store) releaseRevokedProject(ctx context.Context, tx *sql.Tx, id string, node *string) error {
	if _, err := tx.ExecContext(ctx, "UPDATE allocations SET state='recovery' WHERE id=?", id); err != nil {
		return err
	}
	if err := s.expire(ctx, tx); err != nil {
		return err
	}
	var pending bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM commands WHERE allocation=?
		AND kind='release' AND status IN ('queued','sent'))`, id).Scan(&pending); err != nil {
		return err
	}
	if !pending {
		if _, err := s.enqueue(ctx, tx, id, node, "release", map[string]any{}, nil, "queued"); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, "UPDATE allocations SET state='releasing' WHERE id=?", id)
	return err
}

func (s *Store) RevokeNode(ctx context.Context, id string) error {
	if !validText(id, 128) {
		return invalid("invalid-text")
	}
	_, err := transaction(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		out := struct{}{}
		var project string
		err := tx.QueryRowContext(ctx, "SELECT project FROM nodes WHERE id=?", id).Scan(&project)
		if errors.Is(err, sql.ErrNoRows) {
			return out, &Error{404, "node-not-found"}
		}
		if err != nil {
			return out, err
		}
		if err := retireNode(ctx, tx, id, s.now().Unix()); err != nil {
			return out, err
		}
		rows, err := tx.QueryContext(ctx, "SELECT id FROM allocations WHERE node=? AND state!='released'", id)
		items, err := readRows(rows, err, func(row *sql.Rows) (string, error) {
			var aid string
			err := row.Scan(&aid)
			return aid, err
		})
		if err != nil {
			return out, err
		}
		for _, aid := range items {
			pending, err := pendingClaim(ctx, tx, aid)
			if err != nil {
				return out, err
			}
			if pending != "" {
				if err := unissued(ctx, tx, aid, pending); err != nil {
					return out, err
				}
				continue
			}
			if _, err := tx.ExecContext(ctx, `UPDATE commands SET status=CASE status WHEN 'sent' THEN 'unknown' ELSE 'failed' END,
				result='{"error":"access-revoked"}',args='{}' WHERE allocation=? AND status IN ('queued','sent')`, aid); err != nil {
				return out, err
			}
			if _, err := tx.ExecContext(ctx, "UPDATE allocations SET state='recovery' WHERE id=?", aid); err != nil {
				return out, err
			}
		}
		if err := releaseRetiredName(ctx, tx, id, s.now().Unix(), false); err != nil {
			return out, err
		}
		return out, s.schedule(ctx, tx, project)
	})
	return err
}

func (s *Store) ResolveRetired(ctx context.Context, id, reason string, stopped bool) error {
	if !validText(id, 128) || !validText(reason, 500) {
		return invalid("invalid-text")
	}
	_, err := transaction(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		out := struct{}{}
		var node, state string
		var revoked bool
		err := tx.QueryRowContext(ctx, `SELECT a.node,a.state,n.revoked FROM allocations a JOIN nodes n ON a.node=n.id
			WHERE a.id=?`, id).Scan(&node, &state, &revoked)
		if errors.Is(err, sql.ErrNoRows) || err == nil && (state != "recovery" || !revoked || !stopped) {
			return out, &Error{409, "confirm-stopped-on-revoked-node"}
		}
		if err != nil {
			return out, err
		}
		cid, err := s.enqueue(ctx, tx, id, node, "operator-recovery", map[string]any{}, nil, "ok")
		if err != nil {
			return out, err
		}
		value, err := canonicalJSON(map[string]any{"stopped": true, "reason": reason})
		if err != nil {
			return out, err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE commands SET result=? WHERE id=?", value, cid); err != nil {
			return out, err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE allocations SET state='released' WHERE id=?", id); err != nil {
			return out, err
		}
		return out, releaseRetiredName(ctx, tx, node, s.now().Unix(), false)
	})
	return err
}
