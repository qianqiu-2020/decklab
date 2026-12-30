package stationtask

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

	"decklab/mcp-gateway/internal/stationpath"
)

const terminalAuditApplicationID = 0x444c4941

// The directory comes from the verified station startup path, never from
// a registry request. The per-board key is allocated by the main registry.
type terminalAuditFiles struct {
	directory string
}

type terminalAuditFileSnapshot struct {
	path string
	dir  os.FileInfo
	file os.FileInfo
}

func terminalAuditURI(path, mode string) string {
	path = filepath.ToSlash(path)
	if runtime.GOOS == "windows" && !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	value := url.URL{Scheme: "file", Path: path, OmitHost: true}
	options := url.Values{"mode": {mode}, "_pragma": {"busy_timeout(150)", "trusted_schema(OFF)"}}
	value.RawQuery = options.Encode()
	return value.String()
}

func terminalAuditWritableByOthers(info os.FileInfo) bool {
	return runtime.GOOS != "windows" && info.Mode().Perm()&0o022 != 0
}

func terminalAuditFileInfo(path string, directory bool) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if directory && !info.IsDir() || !directory && !info.Mode().IsRegular() || terminalAuditWritableByOthers(info) {
		return nil, terminalAuditUnavailable
	}
	if runtime.GOOS != "windows" {
		// Closing an unrelated fd can release SQLite's POSIX process locks.
		return info, nil
	}
	if !stationpath.Physical(path) {
		return nil, terminalAuditUnavailable
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	pinned, err := file.Stat()
	if err := errors.Join(err, file.Close()); err != nil {
		return nil, err
	}
	if !os.SameFile(info, pinned) {
		return nil, terminalAuditUnavailable
	}
	return pinned, nil
}

// SQLite can remove a WAL or shared-memory file when the last connection
// closes. Check its type in one lookup under the validated directory. Opening
// it here can race with deletion or cause a Windows sharing violation.
func checkTerminalSidecar(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !stationpath.Regular(info) || terminalAuditWritableByOthers(info) {
		return terminalAuditUnavailable
	}
	return nil
}

func (files terminalAuditFiles) path(key string) (string, error) {
	if !filepath.IsAbs(files.directory) || !terminalAuditKey.MatchString(key) {
		return "", terminalAuditUnavailable
	}
	return filepath.Join(files.directory, key+".sqlite3"), nil
}

func (files terminalAuditFiles) check(key string) (terminalAuditFileSnapshot, error) {
	var snapshot terminalAuditFileSnapshot
	path, err := files.path(key)
	if err != nil {
		return snapshot, err
	}
	dir, err := terminalAuditFileInfo(files.directory, true)
	if err != nil {
		return snapshot, err
	}
	file, err := terminalAuditFileInfo(path, false)
	if err != nil {
		return snapshot, err
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if err := checkTerminalSidecar(path + suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
			return snapshot, err
		}
	}
	return terminalAuditFileSnapshot{path, dir, file}, nil
}

func (files terminalAuditFiles) recheck(before terminalAuditFileSnapshot, key string) error {
	after, err := files.check(key)
	if err != nil {
		return err
	}
	if !os.SameFile(before.dir, after.dir) || !os.SameFile(before.file, after.file) {
		return terminalAuditUnavailable
	}
	return nil
}

func verifyTerminalAudit(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, key string) error {
	var app, version, tableCount int
	if err := db.QueryRowContext(ctx, "PRAGMA application_id").Scan(&app); err != nil {
		return err
	}
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if app != terminalAuditApplicationID || version != 1 {
		return terminalAuditUnavailable
	}
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_schema
		WHERE name IN ('identity','input_audit','commands') AND type='table' AND sql LIKE 'CREATE TABLE %'`).Scan(&tableCount); err != nil {
		return err
	}
	if tableCount != 3 {
		return terminalAuditUnavailable
	}
	var rows int
	var identity sql.NullString
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*),min(audit_key) FROM identity").Scan(&rows, &identity); err != nil {
		return err
	}
	if rows != 1 || !identity.Valid || identity.String != key {
		return terminalAuditUnavailable
	}
	return nil
}

func (files terminalAuditFiles) open(ctx context.Context, key, mode string) (*sql.DB, error) {
	snapshot, err := files.check(key)
	if err != nil {
		return nil, err
	}
	return files.openChecked(ctx, key, mode, snapshot)
}

func (files terminalAuditFiles) openChecked(ctx context.Context, key, mode string, snapshot terminalAuditFileSnapshot) (*sql.DB, error) {
	db, err := sql.Open("sqlite", terminalAuditURI(snapshot.path, mode))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err = verifyTerminalAudit(ctx, db, key); err == nil {
		err = files.recheck(snapshot, key)
	}
	if err == nil && mode == "rw" {
		_, err = db.ExecContext(ctx, "PRAGMA synchronous=FULL")
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func (files terminalAuditFiles) discard(key string) {
	if snapshot, err := files.check(key); err == nil {
		_ = os.Remove(snapshot.path)
	}
}

func (files terminalAuditFiles) provision(ctx context.Context, key string) (err error) {
	path, err := files.path(key)
	if err != nil {
		return err
	}
	if err := os.Mkdir(files.directory, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	if _, err := terminalAuditFileInfo(files.directory, true); err != nil {
		return err
	}
	fd, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			files.discard(key)
		}
	}()
	if err := fd.Close(); err != nil {
		return err
	}
	snapshot, err := files.check(key)
	if err != nil {
		return err
	}
	db, err := sql.Open("sqlite", terminalAuditURI(path, "rw"))
	if err != nil {
		return err
	}
	db.SetMaxOpenConns(1)
	if err := initializeTerminalAudit(ctx, db, key); err != nil {
		db.Close()
		return err
	}
	if err := db.Close(); err != nil {
		return err
	}
	if err := files.recheck(snapshot, key); err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		for _, name := range []string{files.directory, filepath.Dir(files.directory)} {
			dir, err := os.Open(name)
			if err != nil {
				return err
			}
			if err := errors.Join(dir.Sync(), dir.Close()); err != nil {
				return err
			}
		}
	}
	return nil
}

func initializeTerminalAudit(ctx context.Context, db *sql.DB, key string) error {
	var journal string
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode=WAL").Scan(&journal); err != nil {
		return err
	}
	if journal != "wal" {
		return terminalAuditUnavailable
	}
	if _, err := db.ExecContext(ctx, "PRAGMA synchronous=FULL"); err != nil {
		return err
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	_, err = desktopTransaction(ctx, conn, func(tx *sql.Tx) (bool, error) {
		for _, statement := range []string{
			fmt.Sprintf("PRAGMA application_id=%d", terminalAuditApplicationID),
			"PRAGMA user_version=1",
			"CREATE TABLE identity (audit_key TEXT NOT NULL PRIMARY KEY)",
			"CREATE TABLE input_audit (id INTEGER PRIMARY KEY, ts REAL NOT NULL, actor TEXT NOT NULL, sid TEXT NOT NULL)",
			`CREATE TABLE commands (serial TEXT NOT NULL, command TEXT NOT NULL, first_used REAL NOT NULL,
				last_used REAL NOT NULL, use_count INTEGER NOT NULL, PRIMARY KEY(serial, command))`,
		} {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return false, err
			}
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO identity VALUES (?)", key)
		return err == nil, err
	})
	return err
}
