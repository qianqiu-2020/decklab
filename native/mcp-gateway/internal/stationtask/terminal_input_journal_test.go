//go:build decklab_registry_slice

package stationtask

import (
	"context"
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

	_ "modernc.org/sqlite"
)

func terminalAuditFixture(t *testing.T, version int, enabled bool) *terminalInputAudit {
	t.Helper()
	// The registry requires a resolved root. Windows may supply a short
	// TEMP name or a redirected parent for the test runner.
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(base, "registry.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	terminalAuditExec(t, conn, "PRAGMA journal_mode=WAL", "PRAGMA locking_mode=EXCLUSIVE", "PRAGMA foreign_keys=ON",
		fmt.Sprintf("PRAGMA user_version=%d", version),
		"CREATE TABLE boards(serial TEXT PRIMARY KEY,first_seen REAL)",
		"INSERT INTO boards VALUES('BOARD-A',1),('BOARD-B',2)",
		"CREATE TABLE events(id INTEGER PRIMARY KEY,serial TEXT,ts REAL,actor TEXT,action TEXT,detail TEXT)",
		`CREATE TABLE commands(serial TEXT REFERENCES boards(serial) ON UPDATE CASCADE, command TEXT, first_used REAL,
			last_used REAL,use_count INT,PRIMARY KEY(serial,command))`)
	if version == 17 {
		terminalAuditExec(t, conn, `CREATE TABLE terminal_audit_routes(serial TEXT PRIMARY KEY REFERENCES boards(serial) ON UPDATE CASCADE,
			audit_key TEXT NOT NULL UNIQUE)`)
	}
	return newTerminalInputAudit(conn, base, enabled)
}

func terminalAuditExec(t *testing.T, conn interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, statements ...string) {
	t.Helper()
	for _, statement := range statements {
		if _, err := conn.ExecContext(context.Background(), statement); err != nil {
			t.Fatal(err)
		}
	}
}

func terminalAuditPrepare(t *testing.T, audit *terminalInputAudit, serial string) string {
	t.Helper()
	result, err := audit.handle(context.Background(), terminalInputAuditRequest{Serial: serial, Action: "prepare"})
	if err != nil {
		t.Fatal(err)
	}
	return result.AuditKey
}

func terminalAuditRecord(t *testing.T, audit *terminalInputAudit, serial, token string, commands ...string) {
	t.Helper()
	if _, err := audit.handle(context.Background(), terminalInputAuditRequest{Serial: serial, Action: "record", AuditKey: token,
		SID: "adb-1", Actor: "web", Commands: commands}); err != nil {
		t.Fatal(err)
	}
}

func terminalAuditCommandRows(t *testing.T, audit *terminalInputAudit, serial string) []terminalInputCommand {
	t.Helper()
	result, err := audit.handle(context.Background(), terminalInputAuditRequest{Serial: serial, Action: "commands"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Commands == nil {
		t.Fatal("expected command rows")
	}
	return *result.Commands
}

func TestTerminalInputLegacyRecordsFilteredCommandsAndAudit(t *testing.T) {
	audit := terminalAuditFixture(t, 16, false)
	if ticket := terminalAuditPrepare(t, audit, "BOARD-A"); ticket != "" {
		t.Fatalf("legacy prepared unexpected ticket: %q", ticket)
	}
	terminalAuditRecord(t, audit, "BOARD-A", "", "uname", "uname", "pwd", " token=do-not-save", "token\u00a0=secret",
		"sshpass -p secret ssh user@example.test", "echo https://user:pass@example.test", "echo __decklab_read", "{",
		"stty echoctl rows 32 cols 120 && printf '\\033[8;32;120t'", "echo\rsecret", " echo retained-only-in-shell")
	commands := terminalAuditCommandRows(t, audit, "BOARD-A")
	if len(commands) != 2 || commands[0].Command != "uname" || commands[0].UseCount != 2 || commands[1].Command != "pwd" {
		t.Fatalf("unexpected input commands: %+v", commands)
	}
	var count int
	var detail, actor string
	if err := audit.main.QueryRowContext(context.Background(), "SELECT COUNT(*),detail,actor FROM events WHERE action='session-send'").
		Scan(&count, &detail, &actor); err != nil || count != 1 || detail != "request: sid=adb-1" || actor != "web" {
		t.Fatalf("event count=%d detail=%q actor=%q err=%v", count, detail, actor, err)
	}
	if _, err := os.Stat(audit.files.directory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("schema16 modified filesystem: %v", err)
	}
}

func TestTerminalSessionHistoryKeepsOriginalActorAndCredentialRevision(t *testing.T) {
	audit := terminalAuditFixture(t, 16, false)
	conn := audit.main
	terminalAuditExec(t, conn, "CREATE TABLE sessions(sid TEXT PRIMARY KEY,serial,actor,title,ip,started,ended,status,completed,exit_code)")
	terminalAuditExec(t, conn, "CREATE TABLE ssh_credentials(serial TEXT PRIMARY KEY,ssh_user,ssh_password,revision)")
	terminalAuditExec(t, conn, "CREATE TABLE identity_conflicts(serial TEXT PRIMARY KEY)")
	terminalAuditExec(t, conn, "CREATE TABLE connection_identities(connection_id TEXT PRIMARY KEY,serial)")
	terminalAuditExec(t, conn, "INSERT INTO boards VALUES('TERMINAL-BOARD',1)")
	terminalAuditExec(t, conn, "INSERT INTO connection_identities VALUES('attachment-1','TERMINAL-BOARD')")
	request := terminalJournalRequest{
		Action: "open", Serial: "TERMINAL-BOARD", SID: "ssh111111111111111111111111",
		Actor: "agent-fixture", Title: "Board terminal", Address: "192.0.2.15",
	}
	if _, err := terminalJournal(t.Context(), conn, request); err != nil {
		t.Fatal(err)
	}
	completed, code := true, 3
	request.Action, request.Completed, request.ExitCode, request.Actor = "result", &completed, &code, "web"
	if _, err := terminalJournal(t.Context(), conn, request); err == nil {
		t.Fatal("a different actor recorded the session result")
	}
	request.Actor = "agent-fixture"
	if _, err := terminalJournal(t.Context(), conn, request); err != nil {
		t.Fatal(err)
	}
	if _, err := terminalJournal(t.Context(), conn, terminalJournalRequest{Action: "close", SID: request.SID}); err != nil {
		t.Fatal(err)
	}
	page, err := terminalJournal(t.Context(), conn, terminalJournalRequest{
		Action: "history", Serial: request.Serial, Kind: "ssh", Limit: 8,
	})
	if err != nil || page.History == nil || page.History.SessionTotal != 1 {
		t.Fatalf("could not read original session: %+v %v", page, err)
	}
	session := page.History.Sessions[0]
	if session.Ended == nil || session.Status != "completed" || session.Actor != request.Actor ||
		session.ExitCode == nil || *session.ExitCode != code {
		t.Fatalf("unexpected archived session: %+v", session)
	}
	revision := int64(0)
	login := terminalJournalRequest{Action: "save-login", Serial: request.Serial, ConnectionID: "attachment-1",
		User: "fixture-user", Password: "synthetic-only", Revision: &revision}
	for _, want := range []bool{true, false} {
		reply, err := terminalJournal(t.Context(), conn, login)
		if err != nil || reply.Changed == nil || *reply.Changed != want {
			t.Fatalf("credential revision check want %t: %+v %v", want, reply, err)
		}
	}
}

func TestTerminalIdentityReadFencesRetiredAttachment(t *testing.T) {
	audit := terminalAuditFixture(t, 16, false)
	conn := audit.main
	terminalAuditExec(t, conn,
		"CREATE TABLE identity_conflicts(serial TEXT PRIMARY KEY)",
		"CREATE TABLE connection_identities(connection_id TEXT PRIMARY KEY,serial)",
		"INSERT INTO connection_identities VALUES('old','BOARD-A'),('current','BOARD-A'),('foreign','BOARD-B')",
		"INSERT INTO events(serial,ts,actor,action,detail) VALUES('BOARD-A',3,'web','serial-attachment-retired','old')",
	)
	for connection, want := range map[string]bool{"old": false, "current": true, "foreign": false, "missing": false} {
		reply, err := terminalJournal(t.Context(), conn, terminalJournalRequest{
			Action: "identified", Serial: "BOARD-A", ConnectionID: connection,
		})
		if err != nil || reply.Changed == nil || *reply.Changed != want {
			t.Fatalf("attachment %q identity proof want %t: %+v %v", connection, want, reply, err)
		}
	}
}

func TestTerminalCaptureBatchIsIdempotentAcrossIdentityPromotion(t *testing.T) {
	audit := terminalAuditFixture(t, 16, false)
	conn := audit.main
	terminalAuditExec(t, conn, "CREATE TABLE connection_identities(connection_id TEXT PRIMARY KEY,serial)")
	terminalAuditExec(t, conn, "INSERT INTO boards VALUES('CAPTURE-NEW',1)")
	terminalAuditExec(t, conn, "INSERT INTO connection_identities VALUES('attachment-1','CAPTURE-NEW')")
	event := terminalCaptureDetail{Event: "serial-reader-disconnected", At: 12.5, ConnectionID: "attachment-1", Received: 24}
	row := terminalCaptureRecord{Serial: "CAPTURE-OLD", Event: event}
	illegal := row
	illegal.Event.Event = "unrelated-operation"
	if err := storeTerminalCapture(t.Context(), conn, []terminalCaptureRecord{row, illegal}); err == nil {
		t.Fatal("arbitrary audit action was accepted as a capture diagnostic")
	}
	for range 2 {
		if err := storeTerminalCapture(t.Context(), conn, []terminalCaptureRecord{row}); err != nil {
			t.Fatal(err)
		}
	}
	events, err := readTerminalCapture(t.Context(), conn, "CAPTURE-NEW")
	if err != nil || len(events) != 1 {
		t.Fatalf("capture event was not stored exactly once: %+v %v", events, err)
	}
	var stored terminalCaptureDetail
	if err := json.Unmarshal(events[0], &stored); err != nil || stored != event {
		t.Fatalf("stored capture event changed: %+v %v", stored, err)
	}
	restart := terminalCaptureRecord{Serial: "CAPTURE-NEW", Event: terminalCaptureDetail{
		Event: "serial-capture-started", ConnectionID: "attachment-2", At: 12.9, ReconnectMS: 400, DisconnectedAt: event.At,
	}}
	for _, invalid := range []terminalCaptureDetail{
		{Event: "serial-capture-started", ReconnectMS: 2001},
		{Event: "serial-capture-started", DisconnectedAt: 12.5},
		{Event: "serial-reader-disconnected", ReconnectMS: 1},
	} {
		invalid.At, invalid.ConnectionID = 12.9, "attachment-2"
		if err := storeTerminalCapture(t.Context(), conn, []terminalCaptureRecord{{Serial: "CAPTURE-NEW", Event: invalid}}); err == nil {
			t.Fatal("unexpected reconnect marker accepted")
		}
	}
	if err := storeTerminalCapture(t.Context(), conn, []terminalCaptureRecord{restart, restart}); err != nil {
		t.Fatal(err)
	}
	events, err = readTerminalCapture(t.Context(), conn, "CAPTURE-NEW")
	var resumed terminalCaptureDetail
	if err != nil || len(events) != 2 || json.Unmarshal(events[0], &resumed) != nil || resumed != restart.Event {
		t.Fatalf("reconnect must survive a retry on its original start event: %s %v", events, err)
	}
}

func TestTerminalInputShardMergeRenamedBoardAndOpaqueTicket(t *testing.T) {
	audit := terminalAuditFixture(t, 17, true)
	legacy := newTerminalInputAudit(audit.main, filepath.Dir(audit.files.directory), false)
	terminalAuditRecord(t, legacy, "BOARD-A", "", "uname", "uname")
	terminalAuditExec(t, audit.main, "UPDATE commands SET first_used=1 WHERE serial='BOARD-A'",
		"INSERT INTO commands VALUES('BOARD-A','token=old',1,2,100)")
	ticket := terminalAuditPrepare(t, audit, "BOARD-A")
	key, valid := audit.checkTicket("BOARD-A", ticket)
	if !valid {
		t.Fatal("unusable opaque ticket")
	}
	terminalAuditRecord(t, audit, "BOARD-A", ticket, "uname", "ls", "ls")
	terminalAuditRecord(t, legacy, "BOARD-A", "", "uname")
	commands := terminalAuditCommandRows(t, legacy, "BOARD-A")
	if len(commands) != 2 || commands[0].Command != "uname" || commands[0].UseCount != 4 || commands[0].FirstUsed != 1 ||
		commands[1].Command != "ls" || commands[1].UseCount != 2 || commands[0].LastUsed < commands[1].LastUsed {
		t.Fatalf("combined command history did not preserve old writes: %+v", commands)
	}
	for _, input := range []terminalInputAuditRequest{
		{Action: "record", Serial: "BOARD-A", AuditKey: key, SID: "serial", Actor: "agent"},
		{Action: "record", Serial: "BOARD-B", AuditKey: ticket, SID: "serial", Actor: "agent"},
		{Action: "record", Serial: "BOARD-A", AuditKey: "../unexpected", SID: "serial", Actor: "agent"},
		{Action: "commands", Serial: "BOARD-A", Limit: -1},
	} {
		if _, err := audit.handle(context.Background(), input); !errors.Is(err, terminalAuditInvalid) {
			t.Fatalf("invalid request unexpectedly accepted: %+v %v", input, err)
		}
	}
	terminalAuditExec(t, audit.main, "UPDATE boards SET serial='VERIFIED-A' WHERE serial='BOARD-A'", "INSERT INTO boards VALUES('BOARD-A',3)")
	terminalAuditRecord(t, audit, "BOARD-A", ticket, "uname")
	terminalAuditRecord(t, audit, "BOARD-A", "", "id")
	changed := terminalAuditCommandRows(t, audit, "VERIFIED-A")
	reused := terminalAuditCommandRows(t, audit, "BOARD-A")
	if len(changed) != 2 || changed[0].UseCount != 5 || len(reused) != 1 || reused[0].Command != "id" {
		t.Fatalf("rename split or crossed history: %+v %+v", changed, reused)
	}
	db, err := audit.files.open(context.Background(), key, "ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var shardEvents int
	if err := db.QueryRow("SELECT count(*) FROM input_audit WHERE actor='web' AND sid='adb-1'").Scan(&shardEvents); err != nil || shardEvents != 2 {
		t.Fatalf("shard events %d: %v", shardEvents, err)
	}
}

func TestTerminalInputAuditIssueOnlyInspectsActiveDirectory(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		r := &LocalRegistry{audit: terminalAuditFixture(t, 17, enabled)}
		dir := r.audit.files.directory
		if issue := r.InputAuditIssue(); issue != "" {
			t.Fatalf("diagnostic before first input: %q", issue)
		}
		if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("diagnostic created the directory: %v", err)
		}
		if err := os.WriteFile(dir, []byte("not a directory"), 0600); err != nil {
			t.Fatal(err)
		}
		want := ""
		if enabled {
			want = "directory-unavailable"
		}
		if issue := r.InputAuditIssue(); issue != want {
			t.Fatalf("invalid directory reported as %q, want %q", issue, want)
		}
	}
}

func TestTerminalInputRejectsMissingSwappedAndLinkedShard(t *testing.T) {
	audit := terminalAuditFixture(t, 17, true)
	ctx := context.Background()
	a, _ := audit.checkTicket("BOARD-A", terminalAuditPrepare(t, audit, "BOARD-A"))
	b, _ := audit.checkTicket("BOARD-B", terminalAuditPrepare(t, audit, "BOARD-B"))
	first, _ := audit.files.path(a)
	other, _ := audit.files.path(b)
	if err := os.Remove(first); err != nil {
		t.Fatal(err)
	}
	assertBlocked := func() {
		t.Helper()
		for _, action := range []string{"prepare", "commands"} {
			if _, err := audit.handle(ctx, terminalInputAuditRequest{Serial: "BOARD-A", Action: action}); !errors.Is(err, terminalAuditUnavailable) {
				t.Fatalf("%s did not reject unsafe audit file: %v", action, err)
			}
		}
	}
	assertBlocked()
	if _, err := os.Stat(first); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("missing referenced shard was recreated")
	}
	if runtime.GOOS != "windows" {
		if err := os.Symlink(other, first); err != nil {
			t.Fatal(err)
		}
		assertBlocked()
		if err := os.Remove(first); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Rename(other, first); err != nil {
		t.Fatal(err)
	}
	assertBlocked()
}

func TestTerminalInputShardRollbackAndIndependentBoard(t *testing.T) {
	audit := terminalAuditFixture(t, 17, true)
	ctx := context.Background()
	prepared := terminalAuditPrepare(t, audit, "BOARD-A")
	key, _ := audit.checkTicket("BOARD-A", prepared)
	db, err := audit.files.open(ctx, key, "rw")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	terminalAuditExec(t, db, "CREATE TRIGGER inject_failure BEFORE INSERT ON commands BEGIN SELECT RAISE(ABORT,'injected'); END")
	input := terminalInputAuditRequest{Action: "record", Serial: "BOARD-A", AuditKey: prepared, Actor: "web", SID: "serial", Commands: []string{"uname"}}
	if _, err := audit.handle(ctx, input); !errors.Is(err, terminalAuditUnavailable) {
		t.Fatalf("failed command batch accepted: %v", err)
	}
	var rows int
	if err := db.QueryRow("SELECT count(*) FROM input_audit").Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("rolled back command left an audit event: %d %v", rows, err)
	}
	terminalAuditExec(t, db, "DROP TRIGGER inject_failure", "BEGIN IMMEDIATE")
	done := make(chan error, 1)
	go func() { _, err := audit.handle(ctx, input); done <- err }()
	terminalAuditRecord(t, audit, "BOARD-B", "", "ls")
	if count := terminalAuditCommandRows(t, audit, "BOARD-B"); len(count) != 1 || count[0].Command != "ls" {
		t.Fatalf("other board lost its durable input: %+v", count)
	}
	if err := <-done; !errors.Is(err, terminalAuditUnavailable) {
		t.Fatalf("locked board should fail within the shard timeout: %v", err)
	}
	terminalAuditExec(t, db, "ROLLBACK")
}

func TestTerminalInputConcurrentPreparationBindsOneShard(t *testing.T) {
	audit := terminalAuditFixture(t, 17, true)
	var wait sync.WaitGroup
	tickets := make(chan string, 8)
	for range cap(tickets) {
		wait.Go(func() {
			result, err := audit.handle(context.Background(), terminalInputAuditRequest{Action: "prepare", Serial: "BOARD-B"})
			if err != nil {
				t.Error(err)
			}
			tickets <- result.AuditKey
		})
	}
	wait.Wait()
	close(tickets)
	first := <-tickets
	for ticket := range tickets {
		if ticket != first || !strings.Contains(first, ".") {
			t.Fatalf("one active board received different routes")
		}
	}
	shards, err := filepath.Glob(filepath.Join(audit.files.directory, "*.sqlite3"))
	if err != nil || len(shards) != 1 {
		t.Fatalf("concurrent prepare left extra files: %d %v", len(shards), err)
	}
}
