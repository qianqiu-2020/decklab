//go:build decklab_registry_slice

package stationdb

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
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

func TestFirstStartWALWithConcurrentGrantCheck(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent-grants.sqlite3")
	owner, peer := rawTest(t, path), rawTest(t, path)
	execTest(t, owner, "CREATE TABLE marker (n INTEGER)", "BEGIN IMMEDIATE", "INSERT INTO marker VALUES (1)")
	// Force an immediate busy result on every supported SQLite build.
	execTest(t, peer, "PRAGMA busy_timeout=0")
	short, cancel := context.WithTimeout(t.Context(), 40*time.Millisecond)
	defer cancel()
	if err := enableWAL(short, peer); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("blocked switch ignored the caller's deadline: %v", err)
	}

	done := make(chan error, 1)
	go func() { done <- enableWAL(t.Context(), peer) }()
	select {
	case err := <-done:
		t.Fatalf("journal switch returned while another process held the write lock: %v", err)
	case <-time.After(30 * time.Millisecond):
	}
	execTest(t, owner, "COMMIT")
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var mode string
	var count int
	if err := peer.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil || mode != "wal" {
		t.Fatal(mode, err)
	}
	if err := peer.QueryRow("SELECT count(*) FROM marker").Scan(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}
}

func TestWindowsStartupBusyBeginHonorsCancellation(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows station startup")
	}
	path := filepath.Join(t.TempDir(), "agent-grants.sqlite3")
	owner, peer := rawTest(t, path), rawTest(t, path)
	execTest(t, owner, "BEGIN IMMEDIATE")
	execTest(t, peer, "PRAGMA busy_timeout=0")
	db := &Database{DB: peer}
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Millisecond)
	defer cancel()
	err := db.upgrade(ctx, path, &grants, false, nil)
	if !errors.Is(err, context.DeadlineExceeded) || !sqliteBusy(err) || db.Backup != "" {
		t.Fatalf("blocked BEGIN should stop before migration: %v", err)
	}
	execTest(t, owner, "ROLLBACK")
	if err := db.upgrade(t.Context(), path, &grants, false, nil); err != nil {
		t.Fatal(err)
	}
}

func TestCommittedWALSnapshotAndSingleUpgrade(t *testing.T) {
	name := "registry #?.sqlite3"
	if runtime.GOOS == "windows" {
		// Windows forbids '?' in file names. Keep exercising URI escaping.
		name = "registry #%.sqlite3"
	}
	p := filepath.Join(t.TempDir(), name)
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

// Use the normalized sqlite_master digests captured from v1.19.185 to
// independently check every input schema as well as the upgraded database.
// This covers the unversioned case, both audit policies and old grants without
// importing or executing any code from an old release.
func checkSchema(t *testing.T, db *sql.DB, want, upgradedGroup string) {
	t.Helper()
	rows, err := db.Query("SELECT type,name,sql FROM sqlite_master WHERE sql IS NOT NULL ORDER BY type,name")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	h := sha256.New()
	var foundCancellations, foundPorts, foundCaseDebugGrants, foundDefinitions bool
	var foundMCPTasks, foundMCPExpiry bool
	withExtensions := upgradedGroup == "boards" || upgradedGroup == "audit"
	linkTables := map[string]string{
		"link_leases":   LinkLeasesTable,
		"link_bindings": LinkBindingsTable,
		"link_requests": LinkRequestsTable,
	}
	recoveryIndexes := map[string]string{
		"link_occupied":    "create index link_occupied on link_leases(serial,resource) where state!='released'",
		"adb_path_events":  "create index adb_path_events on events(serial,id desc) where action='adb-usb-path'",
		"collector_events": "create index collector_events on events(detail) where actor='collector'",
		"switch_events":    "create index switch_events on events(detail,id desc) where action in ('switch-armed','switch-port','attachment-bound','identified','identified-usb-link')",
		"task_connection":  "create index task_connection on task_targets(connection_id,task_id)",
		"task_state_kind":  "create index task_state_kind on tasks(state,kind)",
	}
	for rows.Next() {
		var kind, name, ddl string
		if err = rows.Scan(&kind, &name, &ddl); err != nil {
			t.Fatal(err)
		}
		normalized := strings.Join(strings.Fields(strings.ToLower(ddl)), " ")
		// Preserve every historical digest. Verify new additive tables
		// separately on both fresh upgrades and reopens of current files.
		if expected, ok := linkTables[name]; ok {
			expected = strings.Replace(strings.Join(strings.Fields(strings.ToLower(expected)), " "), "if not exists ", "", 1)
			if !withExtensions || kind != "table" || normalized != expected {
				t.Fatal(ddl)
			}
			delete(linkTables, name)
			continue
		}
		if expected, ok := recoveryIndexes[name]; ok {
			if !withExtensions || kind != "index" || normalized != expected {
				t.Fatal(ddl)
			}
			delete(recoveryIndexes, name)
			continue
		}
		if name == "mcp_tasks" {
			if kind != "table" || normalized != "create table mcp_tasks (id text primary key, actor text not null, tool text not null, replay text unique, created integer not null, updated integer not null, expires integer not null, status text not null, message text not null, receipts text not null, sealed blob)" {
				t.Fatal(ddl)
			}
			foundMCPTasks = true
			continue
		}
		if name == "mcp_tasks_expiry" {
			if kind != "index" || normalized != "create index mcp_tasks_expiry on mcp_tasks(expires)" {
				t.Fatal(ddl)
			}
			foundMCPExpiry = true
			continue
		}
		if name == "board_case_definitions" {
			if kind != "table" || normalized != "create table board_case_definitions ( case_id text primary key references board_test_cases(id) on delete cascade, revision integer not null, prerequisite text not null, steps text not null)" {
				t.Fatal(ddl)
			}
			foundDefinitions = true
			continue
		}
		if name == "case_debug_grants" {
			if kind != "table" || normalized != "create table case_debug_grants (grant_id text primary key, case_code text not null, pc_script_sha256 text not null)" {
				t.Fatal(ddl)
			}
			foundCaseDebugGrants = true
			continue
		}
		if name == "managed_ports" {
			if kind != "table" || normalized != "create table managed_ports(path text primary key, id text unique not null, connection_id text unique not null)" {
				t.Fatal(ddl)
			}
			foundPorts = true
			continue
		}
		if name == "task_cancellations" {
			if kind != "table" || normalized != "create table task_cancellations(task_id text primary key references tasks(id) on delete cascade, requested_at real not null)" {
				t.Fatal(ddl)
			}
			foundCancellations = true
			continue
		}
		fmt.Fprintln(h, kind, name, normalized)
	}
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
	if wantGrants := upgradedGroup == "access"; foundCaseDebugGrants != wantGrants {
		t.Fatalf("case_debug_grants present=%t, wanted %t", foundCaseDebugGrants, wantGrants)
	}
	if access := upgradedGroup == "access"; foundMCPTasks != access || foundMCPExpiry != access {
		t.Fatalf("mcp_tasks present=%t, mcp_tasks_expiry present=%t, wanted both %t", foundMCPTasks, foundMCPExpiry, access)
	}
	if withExtensions && len(recoveryIndexes) != 0 {
		t.Fatalf("missing recovery indexes %v", recoveryIndexes)
	}
	if withExtensions && len(linkTables) != 0 {
		t.Fatalf("missing link tables %v", linkTables)
	}
	if foundDefinitions != withExtensions {
		t.Fatalf("board_case_definitions present=%t, wanted %t", foundDefinitions, withExtensions)
	}
	if foundCancellations != withExtensions || foundPorts != withExtensions {
		t.Fatalf("task_cancellations present=%t, managed_ports present=%t, wanted both %t", foundCancellations, foundPorts, withExtensions)
	}
	if got := fmt.Sprintf("%x", h.Sum(nil)); got != want {
		t.Fatalf("schema digest %s, expected %s", got, want)
	}
}

func TestCrossVersionSchemas(t *testing.T) {
	var fixtures map[string]struct {
		Application int
		Active      string
		Revisions   []string
	}
	data, err := os.ReadFile(filepath.Join("testdata", "schema-v185.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(data, &fixtures); err != nil {
		t.Fatal(err)
	}
	for group, n := range map[string]int{"boards": 16, "access": 6, "audit": 17} {
		l, hist := &registry, fixtures["audit"].Revisions
		seed := "INSERT INTO boards VALUES('first','one','{}',1,2,'port','dev')"
		verify := "SELECT count(*) FROM boards WHERE label='one'"
		if group == "access" {
			l, hist = &grants, fixtures[group].Revisions
			seed = "INSERT INTO grants(id,actor,token_hash,scope,serial,created) VALUES('g','a','digest','device','first',1)"
			verify = "SELECT count(*) FROM grants WHERE token_hash='digest'"
		}
		for version := 0; version <= n; version++ {
			t.Run(fmt.Sprintf("%s%d", group, version), func(t *testing.T) {
				p := filepath.Join(t.TempDir(), "station.sqlite3")
				old := rawTest(t, p)
				for _, step := range l.revisions[:max(version, 1)] {
					execTest(t, old, step...)
				}
				checkSchema(t, old, hist[max(version, 1)-1], "")
				if version > 0 {
					execTest(t, old, fmt.Sprintf("PRAGMA application_id=%d", fixtures[group].Application))
				}
				execTest(t, old, fmt.Sprintf("PRAGMA user_version=%d", version), seed)
				if err := old.Close(); err != nil {
					t.Fatal(err)
				}
				for pass := range 2 {
					var d *Database
					var err error
					if group == "access" {
						d, err = OpenGrants(t.Context(), p)
					} else {
						audit := group == "audit"
						d, err = OpenRegistry(t.Context(), p, AuditPolicy{Override: &audit})
					}
					if err != nil {
						t.Fatal(err)
					}
					if d.Version != n || (pass == 0 && version < n) != (d.Backup != "") {
						t.Fatal(d)
					}
					if err = d.Close(); err != nil {
						t.Fatal(err)
					}
					db := rawTest(t, p)
					checkSchema(t, db, fixtures[group].Active, group)
					for q, want := range map[string]int{"PRAGMA user_version": n, "PRAGMA application_id": fixtures[group].Application, verify: 1} {
						var v int
						if err = db.QueryRow(q).Scan(&v); err != nil || v != want {
							t.Fatal(q, err, v)
						}
					}
					if err = db.Close(); err != nil {
						t.Fatal(err)
					}
				}
			})
		}
	}
}
