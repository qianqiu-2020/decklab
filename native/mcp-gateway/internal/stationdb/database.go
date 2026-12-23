//go:build decklab_registry_slice

// Package stationdb owns schema selection and transactional upgrades for the
// two existing workstation databases. The collector still holds the station
// lock for the lifetime of the registry.
package stationdb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

const busyTimeout = 10 * time.Second

type layout struct {
	application int
	root        string
	revisions   [][]string
	additions   []string
	columns     map[string]string
}

type Database struct {
	*sql.DB
	Backup     string
	Version    int
	WriteAudit bool
}

// AuditPolicy selects the existing v16/v17 behaviour. Without an explicit
// override, only a new station with the per-board default may opt in.
type AuditPolicy struct {
	FreshDefault bool
	Override     *bool
}

func OpenGrants(ctx context.Context, path string) (*Database, error) {
	return open(ctx, path, &grants, AuditPolicy{})
}

func OpenRegistry(ctx context.Context, path string, policy AuditPolicy) (*Database, error) {
	return open(ctx, path, &registry, policy)
}

// OpenRegistryReaders reuses the collector's WAL without opening another
// writer, changing the schema or running any of the startup migrations.
func OpenRegistryReaders(ctx context.Context, writer *sql.Conn) (*sql.DB, error) {
	var path string
	if err := writer.QueryRowContext(ctx, "SELECT file FROM pragma_database_list WHERE name='main'").Scan(&path); err != nil {
		return nil, err
	}
	if !filepath.IsAbs(path) {
		return nil, errors.New("missing registry file")
	}
	db, err := sql.Open("sqlite", dsn(path, "ro")+"&_pragma=query_only(1)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(4)
	return db, nil
}

func dsn(path, mode string) string {
	if path == ":memory:" {
		return ":memory:?_pragma=foreign_keys(1)&_txlock=immediate"
	}
	name := filepath.ToSlash(path)
	if !strings.HasPrefix(name, "/") {
		name = "/" + name
	}
	options := url.Values{"mode": {mode}, "_pragma": {fmt.Sprintf("busy_timeout(%d)", busyTimeout.Milliseconds()), "foreign_keys(1)"}}
	if mode != "ro" {
		options.Set("_txlock", "immediate")
	}
	return (&url.URL{Scheme: "file", Path: name, OmitHost: true, RawQuery: options.Encode()}).String()
}

// Never open and close an extra file descriptor for an existing database.
// That can drop the process's SQLite record locks on POSIX.
func private(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	for _, suffix := range []string{"", "-shm", "-wal", "-journal"} {
		name := path + suffix
		fi, err := os.Lstat(name)
		if os.IsNotExist(err) {
			if suffix != "" {
				continue
			}
			file, e := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if e == nil {
				if err = file.Close(); err != nil {
					return err
				}
				continue
			}
			if !os.IsExist(e) {
				return e
			}
			fi, err = os.Lstat(name)
		}
		if err != nil {
			return err
		}
		if !fi.Mode().IsRegular() {
			return errors.New("station database must be a regular file")
		}
		if err = os.Chmod(name, 0600); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

func freshDirectory(path string) bool {
	root := filepath.Dir(path)
	for _, item := range []string{"terminal-input-audits", "collector-handoff.json"} {
		if _, err := os.Lstat(filepath.Join(root, item)); !os.IsNotExist(err) {
			return false
		}
	}
	if info, err := os.Lstat(path); os.IsNotExist(err) {
		for _, suffix := range []string{"-shm", "-wal", "-journal"} {
			if _, err = os.Lstat(path + suffix); !os.IsNotExist(err) {
				return false
			}
		}
	} else if err != nil || !info.Mode().IsRegular() {
		return false
	}
	for _, basename := range []string{"logs", "backups"} {
		dir := filepath.Join(root, basename)
		fi, err := os.Lstat(dir)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil || !fi.IsDir() {
			return false
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return false
		}
		for _, entry := range entries {
			if basename == "logs" || strings.HasPrefix(entry.Name(), filepath.Base(path)+".") {
				return false
			}
		}
	}
	return true
}

func open(ctx context.Context, path string, l *layout, policy AuditPolicy) (*Database, error) {
	if path == "" {
		return nil, errors.New("missing station database path")
	}
	fresh := false
	if path != ":memory:" {
		abs, err := filepath.Abs(path)
		if err != nil {
			return nil, err
		}
		path = abs
		fresh = l == &registry && policy.FreshDefault && policy.Override == nil && freshDirectory(path)
		if err = private(path); err != nil {
			return nil, err
		}
	}
	db, err := sql.Open("sqlite", dsn(path, "rw"))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	d := &Database{DB: db}
	err = d.upgrade(ctx, path, l, fresh, policy.Override)
	if err == nil {
		err = enableWAL(ctx, db)
	}
	if err == nil && path != ":memory:" {
		err = private(path)
	}
	if err != nil {
		db.Close()
		if d.Backup != "" {
			err = fmt.Errorf("%w; pre-upgrade backup: %s", err, d.Backup)
		}
		return nil, fmt.Errorf("%s database upgrade failed: %w", l.root, err)
	}
	return d, nil
}

func sqliteBusy(err error) bool {
	var dbErr *sqlite.Error
	return errors.As(err, &dbErr) && dbErr.Code() == sqlite3.SQLITE_BUSY
}

// On first launch, another process can begin its schema check between our
// commit and this journal switch. SQLite may then return BUSY immediately,
// without invoking busy_timeout. Retry only the idempotent switch.
func enableWAL(ctx context.Context, db *sql.DB) error {
	ctx, cancel := context.WithTimeout(ctx, busyTimeout)
	defer cancel()
	for {
		_, err := db.ExecContext(ctx, "PRAGMA journal_mode=WAL")
		if !sqliteBusy(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return errors.Join(ctx.Err(), err)
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func names(ctx context.Context, tx *sql.Tx, query string, args ...any) (map[string]bool, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := map[string]bool{}
	for rows.Next() {
		var name string
		if err = rows.Scan(&name); err != nil {
			return nil, err
		}
		result[name] = true
	}
	return result, rows.Err()
}

func columns(ctx context.Context, tx *sql.Tx, table string) (map[string]bool, error) {
	return names(ctx, tx, "SELECT name FROM pragma_table_info(?)", table)
}

func apply(ctx context.Context, tx *sql.Tx, group []string) error {
	// Old unversioned databases can already contain a subset of these
	// columns. A pre-existing role must not be overwritten by the backfill.
	for _, q := range group {
		if strings.HasPrefix(q, "ALTER TABLE ") && strings.Contains(q, " ADD COLUMN ") {
			parts := strings.Fields(q)
			current, err := columns(ctx, tx, parts[2])
			if err != nil {
				return err
			}
			if current[parts[5]] {
				if parts[2] == "grants" && parts[5] == "role" {
					return nil
				}
				continue
			}
		}
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	return nil
}

func (d *Database) upgrade(ctx context.Context, path string, l *layout, fresh bool, override *bool) error {
	tx, err := d.BeginTx(ctx, nil)
	// A Windows launch opens the registry and grants in sequence. Allow one
	// more busy window only if BEGIN IMMEDIATE did not acquire the writer.
	// Never repeat the migration, a backup or a commit.
	if runtime.GOOS == "windows" && sqliteBusy(err) {
		select {
		case <-ctx.Done():
			return errors.Join(ctx.Err(), err)
		case <-time.After(100 * time.Millisecond):
		}
		tx, err = d.BeginTx(ctx, nil)
	}
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version, owner, revision int
	for pragma, v := range map[string]*int{"user_version": &version, "application_id": &owner, "schema_version": &revision} {
		if err = tx.QueryRowContext(ctx, "PRAGMA "+pragma).Scan(v); err != nil {
			return err
		}
	}
	if owner != 0 && owner != l.application {
		return errors.New("database belongs to a different application")
	}
	tables, err := names(ctx, tx, "SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'")
	if err != nil {
		return err
	}
	target := len(l.revisions)
	if version > target || version < 0 {
		return fmt.Errorf("database schema %d is outside the supported range, refusing downgrade", version)
	}
	if version == 0 && len(tables) > 0 {
		for table := range tables {
			if !tables[l.root] || l.columns[table] == "" || table == "terminal_audit_routes" && (override == nil || !*override || path == ":memory:") {
				return errors.New("unrecognized unversioned database layout")
			}
		}
	}
	fresh = fresh && version == 0 && owner == 0 && revision == 0 && len(tables) == 0
	if l == &registry {
		if path != ":memory:" {
			if override != nil {
				d.WriteAudit = *override
			} else if fresh {
				d.WriteAudit = true
			} else if version == target && tables["terminal_audit_bootstrap"] {
				var n, valid int
				if err = tx.QueryRowContext(ctx, "SELECT count(*),count(CASE WHEN policy='per-board' THEN 1 END) FROM terminal_audit_bootstrap").Scan(&n, &valid); err != nil {
					return err
				}
				if n != 1 || valid != 1 {
					return errors.New("invalid terminal audit bootstrap choice")
				}
				d.WriteAudit = true
			}
		}
		if !d.WriteAudit && version < target {
			target--
		}
	}
	if version < target && len(tables) > 0 && path != ":memory:" {
		d.Backup, err = snapshot(ctx, path, version, target)
		if err != nil {
			return err
		}
	}
	for i := version; i < target; i++ {
		if err = apply(ctx, tx, l.revisions[i]); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version=%d", i+1)); err != nil {
			return err
		}
	}
	if err = apply(ctx, tx, l.additions); err != nil {
		return err
	}
	for table, required := range l.columns {
		if table == "terminal_audit_routes" && target < len(l.revisions) {
			continue
		}
		current, err := columns(ctx, tx, table)
		if err != nil {
			return err
		}
		for column := range strings.FieldsSeq(required) {
			if !current[column] {
				return fmt.Errorf("incomplete %s schema: %s", l.root, table)
			}
		}
	}
	if version < target {
		var bad bool
		if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pragma_foreign_key_check)").Scan(&bad); err != nil {
			return err
		}
		if bad {
			return errors.New("database contains invalid board references")
		}
	}
	if fresh {
		if err = apply(ctx, tx, []string{
			"CREATE TABLE terminal_audit_bootstrap (policy TEXT PRIMARY KEY NOT NULL CHECK (policy='per-board'))",
			"INSERT INTO terminal_audit_bootstrap VALUES ('per-board')",
		}); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, fmt.Sprintf("PRAGMA application_id=%d", l.application)); err != nil {
		return err
	}
	d.Version = target
	return tx.Commit()
}

// Use a separate, read-only SQLite connection under the migration's write
// reservation. A plain file copy can omit committed WAL pages.
func snapshot(ctx context.Context, path string, version, target int) (string, error) {
	dir := filepath.Join(filepath.Dir(path), "backups")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
		return "", errors.New("invalid station backup directory")
	}
	prefix := fmt.Sprintf("%s.v%d-to-v%d.%s.", filepath.Base(path), version, target, time.Now().Format("20060102-150405"))
	tmp, err := os.CreateTemp(dir, prefix+"*.sqlite3.tmp")
	if err != nil {
		return "", err
	}
	name := tmp.Name()
	defer func() {
		for _, suffix := range []string{"", "-shm", "-wal", "-journal"} {
			os.Remove(name + suffix)
		}
	}()
	if err = tmp.Close(); err != nil {
		return "", err
	}
	reader, err := sql.Open("sqlite", dsn(path, "ro"))
	if err != nil {
		return "", err
	}
	defer reader.Close()
	if err = CopyRegistry(ctx, reader, name); err != nil {
		return "", err
	}
	check, err := sql.Open("sqlite", dsn(name, "ro"))
	if err != nil {
		return "", err
	}
	var result string
	err = check.QueryRowContext(ctx, "PRAGMA quick_check").Scan(&result)
	err = errors.Join(err, check.Close())
	if err != nil {
		return "", err
	}
	if result != "ok" {
		return "", errors.New("pre-upgrade backup failed integrity check")
	}
	file, err := os.OpenFile(name, os.O_RDWR, 0600)
	if err != nil {
		return "", err
	}
	if err = errors.Join(file.Sync(), file.Close()); err != nil {
		return "", err
	}
	final := strings.TrimSuffix(name, ".tmp")
	if err = os.Rename(name, final); err != nil {
		return "", err
	}
	return final, nil
}

// CopyRegistry copies an open registry, including committed WAL records,
// to a fresh private database prepared by the caller.
func CopyRegistry(ctx context.Context, reader *sql.DB, name string) error {
	conn, err := reader.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	return conn.Raw(func(raw any) error {
		source, ok := raw.(interface {
			NewBackup(string) (*sqlite.Backup, error)
		})
		if !ok {
			return errors.New("SQLite backup API unavailable")
		}
		copy, err := source.NewBackup(dsn(name, "rw"))
		if err != nil {
			return err
		}
		for more := true; more && err == nil && ctx.Err() == nil; {
			more, err = copy.Step(256)
		}
		return errors.Join(err, ctx.Err(), copy.Finish())
	})
}
