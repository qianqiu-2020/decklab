//go:build decklab_registry_slice

package stationdb

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

func openTest(t *testing.T, path string, policy AuditPolicy) *Database {
	t.Helper()
	d, err := OpenRegistry(t.Context(), path, policy)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func rawTest(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", dsn(path, "rwc"))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	return db
}

func execTest(t *testing.T, db *sql.DB, statements ...string) {
	t.Helper()
	for _, statement := range statements {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
}

func TestBootstrapChoiceAndOldRegistry(t *testing.T) {
	enabled, disabled := true, false
	for _, entry := range []string{"fresh", "empty", "logs", "backups", "terminal-input-audits", "collector-handoff.json", "grants-only", "override"} {
		t.Run(entry, func(t *testing.T) {
			base := t.TempDir()
			p := filepath.Join(base, "registry.sqlite3")
			opts := AuditPolicy{FreshDefault: true}
			var dir, name string
			switch entry {
			case "empty":
				name = "registry.sqlite3"
			case "logs":
				dir = "logs"
				name = "test.log"
			case "backups":
				dir = "backups"
				name = "registry.sqlite3.previous"
			case "grants-only":
				dir = "backups"
				name = "agent-grants.sqlite3.previous"
			case "terminal-input-audits":
				dir = entry
			case "collector-handoff.json":
				name = entry
			case "override":
				opts.Override = &disabled
			}
			if dir != "" {
				if err := os.Mkdir(filepath.Join(base, dir), 0700); err != nil {
					t.Fatal(err)
				}
			}
			if name != "" {
				if err := os.WriteFile(filepath.Join(base, dir, name), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			d := openTest(t, p, opts)
			def := entry == "fresh" || entry == "empty" || entry == "grants-only"
			if d.WriteAudit != def || (d.Version == 17) != def || d.Backup != "" {
				t.Fatal(d)
			}
			d.Close()
			d = openTest(t, p, AuditPolicy{Override: &enabled})
			if d.Version != 17 || !d.WriteAudit || (d.Backup != "") == def {
				t.Fatal(d)
			}
			d.Close()
			d = openTest(t, p, AuditPolicy{})
			if d.WriteAudit != def || d.Version != 17 {
				t.Fatal(d)
			}
			d.Close()
			d = openTest(t, p, AuditPolicy{Override: &disabled})
			if d.WriteAudit || d.Version != 17 {
				t.Fatal(d)
			}
			d.Close()
		})
	}
	d := openTest(t, ":memory:", AuditPolicy{Override: &enabled})
	if d.Version != 16 || d.WriteAudit {
		t.Fatal(d)
	}
	d.Close()
}

func TestUpgradeRefusesWrongLayoutAndKeepsTransaction(t *testing.T) {
	for name, q := range map[string]string{"unknown": "CREATE TABLE unexpected(x)", "newer": "PRAGMA user_version=18", "other": "PRAGMA application_id=1", "broken": "CREATE TABLE boards(bad TEXT)", "incomplete": "PRAGMA user_version=16"} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			p := filepath.Join(root, "registry.sqlite3")
			db := rawTest(t, p)
			execTest(t, db, q)
			var before, after int
			if err := db.QueryRow("PRAGMA schema_version").Scan(&before); err != nil {
				t.Fatal(err)
			}
			d, err := OpenRegistry(t.Context(), p, AuditPolicy{})
			if err == nil || d != nil {
				t.Fatal("unexpected successful migration")
			}
			if err := db.QueryRow("PRAGMA schema_version").Scan(&after); err != nil || before != after {
				t.Fatal("schema changed", before, after, err)
			}
			files, _ := filepath.Glob(filepath.Join(root, "backups", "*"))
			if name == "broken" {
				if len(files) != 1 || !strings.Contains(err.Error(), files[0]) {
					t.Fatal(files, err)
				}
			} else if len(files) != 0 {
				t.Fatal(files)
			}
		})
	}
}

func TestCommittedWALSnapshotAndSingleUpgrade(t *testing.T) {
	p := filepath.Join(t.TempDir(), "registry #?.sqlite3")
	old := rawTest(t, p)
	execTest(t, old, "PRAGMA journal_mode=WAL")
	execTest(t, old, registry.revisions[0]...)
	execTest(t, old, "PRAGMA user_version=1", "INSERT INTO boards VALUES('first','one','{}',1,2,'path','dev')")
	var wg sync.WaitGroup
	backups := make(chan string, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d, err := OpenRegistry(t.Context(), p, AuditPolicy{})
			if err != nil {
				t.Error(err)
				return
			}
			defer d.Close()
			if d.Backup != "" {
				backups <- d.Backup
			}
		}()
	}
	wg.Wait()
	close(backups)
	if len(backups) != 1 {
		t.Fatalf("got %d backups", len(backups))
	}
	path := <-backups
	if fi, err := os.Stat(path); err != nil || runtime.GOOS != "windows" && fi.Mode().Perm() != 0600 {
		t.Fatal(fi, err)
	}
	copy := rawTest(t, path)
	var version int
	var label string
	if err := copy.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 1 {
		t.Fatal(err, version)
	}
	if err := copy.QueryRow("SELECT label FROM boards WHERE serial='first'").Scan(&label); err != nil || label != "one" {
		t.Fatal("missing WAL data", err)
	}
}

func TestBackupFailureCannotAdoptOrSkipForeignKeyCheck(t *testing.T) {
	for _, blocked := range []bool{false, true} {
		root := t.TempDir()
		p := filepath.Join(root, "registry.sqlite3")
		old := rawTest(t, p)
		execTest(t, old, registry.revisions[0]...)
		execTest(t, old, "PRAGMA foreign_keys=OFF", "INSERT INTO events VALUES(1,'missing',3,'actor','a','x')")
		if blocked {
			if err := os.WriteFile(filepath.Join(root, "backups"), nil, 0600); err != nil {
				t.Fatal(err)
			}
		}
		_, err := OpenRegistry(t.Context(), p, AuditPolicy{})
		if err == nil || !blocked && !strings.Contains(err.Error(), "invalid board references") {
			t.Fatal(err)
		}
		var n int
		if err = old.QueryRow("PRAGMA user_version").Scan(&n); err != nil || n != 0 {
			t.Fatal(n, err)
		}
	}
}

// Exercise real historical migrations, then let the previous reader open each
// upgraded file and compare all tables and indexes. The interpreter here is
// only a test oracle and is never started by the station.
func TestCrossVersionSchemas(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("Python reference unavailable")
	}
	root := t.TempDir()
	reference := func(script string) {
		t.Helper()
		cmd := exec.CommandContext(context.Background(), python, "-IB", "-c", `
import sys,sqlite3
from pathlib import Path
sys.path.insert(0, str(Path.cwd()))
from decklab_core.schema import _SCHEMAS,initialize
root=Path(sys.argv[1])
def entries():
 for prefix,name in [('boards','registry'),('access','grants'),('audit','registry-terminal-audit')]:
  app,migrations,_=_SCHEMAS[name]
  for v in range(len(migrations)+1):
   yield root/(prefix+str(v)),name,v,app,migrations
`+script, root)
		cmd.Dir = filepath.Join("..", "..", "..", "..")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatal(err, string(out))
		}
	}
	reference(`
for path,name,v,app,steps in entries():
 db=sqlite3.connect(path)
 for migrate in steps[:max(1,v)]: migrate(db)
 if v: db.execute('pragma application_id='+str(app))
 db.execute('pragma user_version='+str(v))
 if name=='grants':
  db.execute("insert into grants(id,actor,token_hash,scope,serial,created) values('g','a','digest','device','first',1)")
 else:
  db.execute("insert into boards values('first','one','{}',1,2,'port','dev')")
 db.commit()
 db.close()
`)
	for group, n := range map[string]int{"boards": 16, "access": 6, "audit": 17} {
		for version := 0; version <= n; version++ {
			p := filepath.Join(root, fmt.Sprintf("%s%d", group, version))
			var d *Database
			var err error
			if group == "access" {
				d, err = OpenGrants(t.Context(), p)
			} else {
				audit := group == "audit"
				d, err = OpenRegistry(t.Context(), p, AuditPolicy{Override: &audit})
			}
			if err != nil {
				t.Fatal(p, err)
			}
			if d.Version != n || (version < n) != (d.Backup != "") {
				t.Fatal(p, d)
			}
			if err = d.Close(); err != nil {
				t.Fatal(err)
			}
		}
	}
	reference(`
def schema(db):
 return sorted((kind,name,' '.join(sql.lower().split())) for kind,name,sql in db.execute("select type,name,sql from sqlite_master where sql not null"))
for path,name,v,app,steps in entries():
 old=sqlite3.connect(path)
 fresh=sqlite3.connect(':memory:')
 initialize(fresh,':memory:',name)
 assert old.execute('pragma user_version').fetchone()[0]==len(steps)
 assert old.execute('pragma application_id').fetchone()[0]==app
 assert schema(old)==schema(fresh), (path,set(schema(old)) ^ set(schema(fresh)))
 assert initialize(old,str(path),name) is None
 if name=='grants': assert old.execute("select token_hash from grants").fetchone()[0]=='digest'
 else: assert old.execute("select label from boards").fetchone()[0]=='one'
 old.close()
 fresh.close()
`)
}
