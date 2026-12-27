//go:build decklab_registry_slice

package stationadmin

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationdb"
	"decklab/mcp-gateway/internal/stationowner"
)

func write(t *testing.T, path, data string) {
	t.Helper()
	if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(path, []byte(data), 0600); e != nil {
		t.Fatal(e)
	}
}
func read(t *testing.T, path string) string {
	t.Helper()
	raw, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	return string(raw)
}
func run(t *testing.T, base string, args ...string) object {
	t.Helper()
	var buf bytes.Buffer
	if e := Run(t.Context(), append([]string{"--base", base}, args...), &buf); e != nil {
		t.Fatal(args[0], e)
	}
	var result object
	if e := json.Unmarshal(buf.Bytes(), &result); e != nil {
		t.Fatal(e)
	}
	return result
}
func fail(t *testing.T, base string, args ...string) error {
	t.Helper()
	var buf bytes.Buffer
	e := Run(t.Context(), append([]string{"--base", base}, args...), &buf)
	var status interface{ RegistryExitCode() int }
	if !errors.As(e, &status) || status.RegistryExitCode() != 2 || buf.Len() != 0 {
		t.Fatal("expected failure without result", args[0], e)
	}
	return e
}
func fixture(t *testing.T, audit bool) string {
	t.Helper()
	base, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	db, e := stationdb.OpenRegistry(t.Context(), filepath.Join(base, "registry.sqlite3"), stationdb.AuditPolicy{Override: &audit})
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	_, e = db.Exec(`INSERT INTO boards VALUES('ONE','first','{"serial":"ONE","serial_source":"soc-sysfs","identity_status":"provisional"}',1,2,'','');
 INSERT INTO boards VALUES('TWO','second','{"serial":"TWO","serial_source":"boot-marker"}',1,2,'','');
 INSERT INTO boards VALUES('DUP','duplicate','{"serial":"DUP"}',1,2,'','');
 INSERT INTO identity_conflicts VALUES('DUP',12.5);
 INSERT INTO events(serial,ts,actor,action,detail) VALUES('ONE',1,'web','session-takeover','serial');
 INSERT INTO commands VALUES('ONE','uname',1,2,1);
 INSERT INTO connection_identities VALUES('connection','ONE',1);`)
	if e != nil {
		t.Fatal(e)
	}
	write(t, filepath.Join(base, "logs", "_provisional", "soc-sysfs", "ONE", "serial-1.log"), "archive")
	return base
}
func scalar(t *testing.T, db *sql.DB, query string) string {
	t.Helper()
	var value string
	if e := db.QueryRow(query).Scan(&value); e != nil {
		t.Fatal(e)
	}
	return value
}
func registry(t *testing.T, base string) *sql.DB {
	t.Helper()
	db, e := stationdb.ExistingRegistry(filepath.Join(base, "registry.sqlite3"), true)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { db.Close() })
	return db
}
func TestAdminUsage(t *testing.T) {
	d := filepath.Join(t.TempDir(), "absent")
	t.Setenv("DECKLAB_BASE", d)
	for _, args := range [][]string{{"--help"}, {"resolve-conflict", "--help"}} {
		var buf bytes.Buffer
		if e := Run(t.Context(), args, &buf); e != nil || !strings.Contains(buf.String(), "resolve-conflict") {
			t.Fatal("help", e)
		}
	}
	fail(t, d, "nonexistent")
	fail(t, d, "resolve-conflict", "--serial", "DUP", "--reason", " ")
	fail(t, d, "export-legacy-registry", "--output", d, "--target-schema", "14")
	fail(t, d, "confirm-serial", "--serial", "TWO", "--apply")
	if _, e := os.Stat(d); !os.IsNotExist(e) {
		t.Fatal("help or failed operation created data")
	}
}
func TestAdminOwnerAndPreviews(t *testing.T) {
	base := fixture(t, false)
	legacy := t.TempDir()
	mapping := filepath.Join(legacy, "devices.json")
	write(t, mapping, `[{"serial":"NEW","label":"another"}]`)
	cases := [][]string{
		{"correct-serial", "--old", "ONE", "--new", "NEW"},
		{"confirm-serial", "--serial", "TWO"},
		{"resolve-conflict", "--serial", "DUP", "--reason", "owner verified"},
		{"import-legacy", "--mapping", mapping, "--source", legacy},
	}
	for _, args := range cases {
		if run(t, base, args...)["applied"] != false {
			t.Fatal("preview wrote")
		}
	}
	if _, e := os.Stat(filepath.Join(base, ".collector-owner.lock")); !os.IsNotExist(e) {
		t.Fatal("preview acquired lock")
	}
	owner, e := stationowner.Acquire(base)
	if e != nil {
		t.Fatal(e)
	}
	defer owner.Close()
	for _, args := range cases {
		run(t, base, args...)
		if e := fail(t, base, append(args, "--apply")...); !strings.Contains(e.Error(), "another collector") {
			t.Fatal(e)
		}
	}
	output := filepath.Join(base, "rollback")
	fail(t, base, "export-legacy-registry", "--output", output, "--target-schema", "15")
	if _, e := os.Stat(output); !os.IsNotExist(e) {
		t.Fatal("export created a directory while busy")
	}
}
func TestAdminRepairAndAudit(t *testing.T) {
	base := fixture(t, false)
	src := filepath.Join(base, "logs", "_provisional", "soc-sysfs", "ONE")
	dst := filepath.Join(base, "logs", "NEW", "serial-1.log")
	args := []string{"correct-serial", "--old", "ONE", "--new", "NEW", "--apply"}
	write(t, dst, "unrelated")
	fail(t, base, args...)
	if read(t, dst) != "unrelated" || read(t, filepath.Join(src, "serial-1.log")) != "archive" {
		t.Fatal("overwritten archive")
	}
	write(t, dst, "archive")
	result := run(t, base, args...)
	if result["source_dirs_removed"] != float64(1) || result["files"] != float64(1) || read(t, dst) != "archive" {
		t.Fatal(result)
	}
	if _, e := os.Stat(src); !os.IsNotExist(e) {
		t.Fatal("source not retired")
	}
	run(t, base, "confirm-serial", "--serial", "TWO", "--apply")
	fail(t, base, "confirm-serial", "--serial", "TWO", "--apply")
	for _, expected := range []bool{true, false} {
		out := run(t, base, "resolve-conflict", "--serial", "DUP", "--reason", " verified ownership ", "--apply")
		if out["resolved"] != expected || out["conflicted"] != expected || out["reason"] != "verified ownership" {
			t.Fatal(out)
		}
	}
	db := registry(t, base)
	for query, want := range map[string]string{
		"SELECT json_extract(info,'$.reported_serial') FROM boards WHERE serial='NEW'":                 "ONE",
		"SELECT json_extract(info,'$.serial_source') FROM boards WHERE serial='TWO'":                   "verified-manual",
		"SELECT serial FROM events WHERE action='session-takeover'":                                    "NEW",
		"SELECT serial FROM commands":                                                                  "NEW",
		"SELECT serial FROM connection_identities":                                                     "NEW",
		"SELECT count(*) FROM events WHERE actor='admin'":                                              "3",
		"SELECT json_extract(detail,'$.reason') FROM events WHERE action='identity-conflict-resolved'": "verified ownership",
	} {
		if got := scalar(t, db, query); got != want {
			t.Fatal(query, got)
		}
	}
}
func TestAdminArchiveSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires link privileges")
	}
	base := fixture(t, false)
	target := t.TempDir()
	if e := os.Symlink(target, filepath.Join(base, "logs", "NEW")); e != nil {
		t.Fatal(e)
	}
	fail(t, base, "correct-serial", "--old", "ONE", "--new", "NEW", "--apply")
	if entries, e := os.ReadDir(target); e != nil || len(entries) > 0 {
		t.Fatal("followed target link")
	}
}
func TestAdminLegacyMapping(t *testing.T) {
	legacy := t.TempDir()
	base := filepath.Join(t.TempDir(), "new")
	root := filepath.Join(legacy, "logs", "legacy-board")
	for _, name := range []string{"serial.log", "adb-1.log", "ssh-2.log", "skip.txt"} {
		write(t, filepath.Join(root, name), name)
	}
	mapping := filepath.Join(legacy, "mapping.json")
	args := []string{"import-legacy", "--mapping", mapping, "--source", legacy}
	write(t, mapping, `[{"serial":"ONE","label":"first","log_dirs":["legacy-board"]},{"serial":"TWO","label":"second","log_dirs":["legacy-board"]}]`)
	fail(t, base, args...)
	write(t, mapping, `[{"serial":"ONE","label":"first","log_dirs":["legacy-board"]}]`)
	run(t, base, args...)
	if _, e := os.Stat(base); !os.IsNotExist(e) {
		t.Fatal("preview created destination")
	}
	for i := 0; i < 2; i++ {
		out := run(t, base, append(args, "--apply")...)
		if out["devices"] != float64(1) || out["files"] != float64(3) {
			t.Fatal(out)
		}
	}
	root, _ = filepath.EvalSymlinks(root)
	sum := sha256.Sum256([]byte(root))
	for kind, name := range map[string]string{"serial": "serial.log", "adb": "adb-1.log", "ssh": "ssh-2.log"} {
		target := fmt.Sprintf("%s-legacy-%x-%s", kind, sum[:8], name)
		if read(t, filepath.Join(base, "logs", "ONE", target)) != name || read(t, filepath.Join(root, name)) != name {
			t.Fatal("legacy copy")
		}
	}
}

func auditFixture(t *testing.T) (string, string) {
	t.Helper()
	base := fixture(t, true)
	path := filepath.Join(base, "registry.sqlite3")
	db, e := stationdb.ExistingRegistry(path, false)
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	key := strings.Repeat("a", 32)
	if _, e = db.Exec("INSERT INTO terminal_audit_routes VALUES('ONE',?)", key); e != nil {
		t.Fatal(e)
	}
	shard := filepath.Join(base, "terminal-input-audits", key+".sqlite3")
	write(t, shard, "")
	audit, e := stationdb.ExistingRegistry(shard, false)
	if e != nil {
		t.Fatal(e)
	}
	defer audit.Close()
	if _, e = audit.Exec(`PRAGMA application_id=0x444c4941;PRAGMA user_version=1;
 CREATE TABLE identity(audit_key TEXT NOT NULL PRIMARY KEY);
 CREATE TABLE input_audit(id INTEGER PRIMARY KEY,ts REAL NOT NULL,actor TEXT NOT NULL,sid TEXT NOT NULL);
 CREATE TABLE commands(serial TEXT NOT NULL,command TEXT NOT NULL,first_used REAL NOT NULL,last_used REAL NOT NULL,use_count INTEGER NOT NULL,PRIMARY KEY(serial,command));
 INSERT INTO identity VALUES(?);
 INSERT INTO input_audit VALUES(1,3,'web','serial'),(2,4,'agent','test');
 INSERT INTO commands VALUES(?,'uname',3,4,2),(?,'pwd',3,3,1);`, key, key, key); e != nil {
		t.Fatal(e)
	}
	return base, shard
}
func TestAdminExportAudits(t *testing.T) {
	base, shard := auditFixture(t)
	path := filepath.Join(base, "registry.sqlite3")
	original, inputs := read(t, path), read(t, shard)
	for _, version := range []int{13, 15, 16} {
		out := filepath.Join(t.TempDir(), "output")
		args := []string{"export-legacy-registry", "--output", out}
		if version != 16 {
			args = append(args, "--target-schema", fmt.Sprint(version))
		}
		result := run(t, base, args...)
		if result["schema"] != float64(version) || result["audited_boards"] != float64(1) || result["terminal_events"] != float64(2) || result["command_rows"] != float64(2) {
			t.Fatal(result)
		}
		if files, e := os.ReadDir(out); e != nil || len(files) != 1 {
			t.Fatal("unexpected output files")
		}
		if runtime.GOOS != "windows" {
			if st, e := os.Stat(filepath.Join(out, "registry.sqlite3")); e != nil || st.Mode().Perm() != 0600 {
				t.Fatal("snapshot permissions")
			}
		}
		fail(t, base, args...)
		target := registry(t, out)
		for query, want := range map[string]string{
			"PRAGMA user_version": fmt.Sprint(version),
			"SELECT count(*) FROM sqlite_schema WHERE name IN ('terminal_audit_routes','terminal_audit_bootstrap')": "0",
			"SELECT count(*) FROM events WHERE action='session-send'":                                               "2",
			"SELECT use_count FROM commands WHERE serial='ONE' AND command='uname'":                                 "3",
			"SELECT command FROM commands WHERE serial='ONE' AND use_count=1":                                       "pwd",
		} {
			if got := scalar(t, target, query); got != want {
				t.Fatal(query, got)
			}
		}
	}
	if read(t, path) != original || read(t, shard) != inputs {
		t.Fatal("modified source database")
	}
	if e := os.Remove(shard); e != nil {
		t.Fatal(e)
	}
	out := filepath.Join(t.TempDir(), "output")
	fail(t, base, "export-legacy-registry", "--output", out)
	if files, e := os.ReadDir(out); e == nil && len(files) != 0 {
		t.Fatal("partial snapshot published")
	}
}

func TestAdminConflictTransaction(t *testing.T) {
	base := fixture(t, false)
	db, e := stationdb.ExistingRegistry(filepath.Join(base, "registry.sqlite3"), false)
	if e != nil {
		t.Fatal(e)
	}
	_, e = db.Exec("CREATE TRIGGER block_resolution BEFORE DELETE ON identity_conflicts BEGIN SELECT RAISE(ABORT,'blocked'); END")
	db.Close()
	if e != nil {
		t.Fatal(e)
	}
	for _, reason := range []string{" ", "line\nbreak", strings.Repeat("核", 683), "ownership verified"} {
		fail(t, base, "resolve-conflict", "--serial", "DUP", "--reason", reason, "--apply")
	}
	reader := registry(t, base)
	if scalar(t, reader, "SELECT count(*) FROM identity_conflicts") != "1" || scalar(t, reader, "SELECT count(*) FROM events WHERE actor='admin'") != "0" {
		t.Fatal("unexpected partial resolution or audit")
	}
}
func TestAdminCorrectedSerialRetainsOriginalShard(t *testing.T) {
	base, shard := auditFixture(t)
	original := read(t, shard)
	run(t, base, "correct-serial", "--old", "ONE", "--new", "VERIFIED", "--apply")
	if read(t, shard) != original {
		t.Fatal("rewrote original board audit")
	}
	out := filepath.Join(t.TempDir(), "rollback")
	run(t, base, "export-legacy-registry", "--output", out)
	db := registry(t, out)
	if scalar(t, db, "SELECT use_count FROM commands WHERE serial='VERIFIED' AND command='uname'") != "3" || scalar(t, db, "SELECT count(*) FROM events WHERE serial='VERIFIED' AND action='session-send'") != "2" {
		t.Fatal("correction detached board history")
	}
}

func TestMacAdminLaunchBase(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS user Application Support directory")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, override := range []string{"", filepath.Join(home, "my data")} {
		t.Setenv("DECKLAB_BASE", override)
		want := override
		if want == "" {
			want = filepath.Join(home, "Library", "Application Support", "DeckLab")
		}
		if got, err := launchBase(); err != nil || got != want {
			t.Fatal(got, err)
		}
	}
}
