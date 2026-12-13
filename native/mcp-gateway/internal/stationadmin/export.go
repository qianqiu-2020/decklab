//go:build decklab_registry_slice

package stationadmin

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"decklab/mcp-gateway/internal/stationdb"
	"decklab/mcp-gateway/internal/stationtask"
)

type report struct {
	Path                             string
	Schema, Boards, Events, Commands int
}

func (c command) export(ctx context.Context) (object, error) {
	source, e := stationdb.ExistingRegistry(c.database(), true)
	if e != nil {
		return nil, e
	}
	defer source.Close()
	var app, version int
	if e = source.QueryRowContext(ctx, "PRAGMA application_id").Scan(&app); e != nil {
		return nil, e
	}
	if e = source.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); e != nil {
		return nil, e
	}
	if app != 0x444c5247 || (version != 16 && version != 17) || version <= c.schema {
		return nil, errors.New("注册表版本不支持导出到所选回退版本")
	}
	directory, e := filepath.Abs(c.output)
	if e != nil {
		return nil, e
	}
	if e = os.Mkdir(directory, 0700); e != nil {
		return nil, e
	}
	stage, e := os.MkdirTemp(directory, ".registry-export-*")
	if e != nil {
		return nil, e
	}
	defer os.RemoveAll(stage)
	path := filepath.Join(stage, "registry.sqlite3")
	f, e := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if e != nil {
		return nil, e
	}
	if e = f.Close(); e != nil {
		return nil, e
	}
	if e = stationdb.CopyRegistry(ctx, source, path); e != nil {
		return nil, e
	}
	r := report{Path: filepath.Join(directory, "registry.sqlite3"), Schema: c.schema}
	if e = r.convert(ctx, c.base, path, version); e != nil {
		return nil, e
	}
	f, e = os.OpenFile(path, os.O_RDWR, 0600)
	if e != nil {
		return nil, e
	}
	if e = errors.Join(f.Sync(), f.Close()); e != nil {
		return nil, e
	}
	if e = os.Link(path, r.Path); e != nil {
		return nil, e
	}
	return object{"path": r.Path, "schema": r.Schema, "audited_boards": r.Boards, "terminal_events": r.Events, "command_rows": r.Commands}, nil
}
func integrity(ctx context.Context, tx *sql.Tx) error {
	var result string
	if e := tx.QueryRowContext(ctx, "PRAGMA quick_check").Scan(&result); e != nil {
		return e
	}
	if result != "ok" {
		return errors.New("数据库未通过完整性检查")
	}
	return nil
}
func each(ctx context.Context, tx *sql.Tx, query string, args []any, handle func(*sql.Rows) error) error {
	rows, e := tx.QueryContext(ctx, query, args...)
	if e != nil {
		return e
	}
	defer rows.Close()
	for rows.Next() {
		if e = handle(rows); e != nil {
			return e
		}
	}
	return rows.Err()
}
func (r *report) convert(ctx context.Context, base, path string, version int) error {
	db, e := stationdb.ExistingRegistry(path, false)
	if e != nil {
		return e
	}
	defer db.Close()
	if _, e = db.ExecContext(ctx, "PRAGMA journal_mode=DELETE;PRAGMA synchronous=FULL;PRAGMA trusted_schema=OFF"); e != nil {
		return e
	}
	tx, e := db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	if version == 17 {
		e = each(ctx, tx, "SELECT serial,audit_key FROM terminal_audit_routes ORDER BY serial", nil, func(rows *sql.Rows) error {
			var serial, key string
			if e := rows.Scan(&serial, &key); e != nil {
				return e
			}
			return r.copyAudit(ctx, base, serial, key, tx)
		})
		if e != nil {
			return e
		}
		if _, e = tx.ExecContext(ctx, "DROP TABLE terminal_audit_routes;DROP TABLE IF EXISTS terminal_audit_bootstrap"); e != nil {
			return e
		}
	}
	// Revisions 14 through 16 added tables. Keep those histories so a later
	// upgrade can discover them again, just as the earlier export did.
	if _, e = tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version=%d", r.Schema)); e != nil {
		return e
	}
	if e = integrity(ctx, tx); e != nil {
		return e
	}
	if e = each(ctx, tx, "PRAGMA foreign_key_check", nil, func(*sql.Rows) error { return errors.New("回退副本未通过外键检查") }); e != nil {
		return e
	}
	return tx.Commit()
}
func (r *report) copyAudit(ctx context.Context, base, serial, key string, dst *sql.Tx) error {
	audit, e := stationtask.ReadBoardAudit(ctx, base, key)
	if e != nil {
		return e
	}
	defer audit.Close()
	tx, e := audit.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	if e = integrity(ctx, tx); e != nil {
		return e
	}
	e = each(ctx, tx, "SELECT ts,actor,sid FROM input_audit ORDER BY id", nil, func(row *sql.Rows) error {
		var ts float64
		var actor, sid string
		if e := row.Scan(&ts, &actor, &sid); e != nil {
			return e
		}
		_, e := dst.ExecContext(ctx, "INSERT INTO events(serial,ts,actor,action,detail) VALUES(?,?,?,'session-send',?)", serial, ts, actor, "request: sid="+sid)
		r.Events++
		return e
	})
	if e != nil {
		return e
	}
	e = each(ctx, tx, "SELECT command,first_used,last_used,use_count FROM commands WHERE serial=?", []any{key}, func(row *sql.Rows) error {
		var command string
		var first, last float64
		var count int64
		if e := row.Scan(&command, &first, &last, &count); e != nil {
			return e
		}
		_, e := dst.ExecContext(ctx, `INSERT INTO commands(serial,command,first_used,last_used,use_count) VALUES(?,?,?,?,?)
 ON CONFLICT(serial,command) DO UPDATE SET first_used=MIN(commands.first_used,excluded.first_used),
 last_used=MAX(commands.last_used,excluded.last_used),use_count=commands.use_count+excluded.use_count`, serial, command, first, last, count)
		r.Commands++
		return e
	})
	r.Boards++
	return e
}
