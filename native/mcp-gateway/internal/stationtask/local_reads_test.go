//go:build decklab_registry_slice

package stationtask

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationdb"
)

func localRegistryFixture(t *testing.T, shard bool) *LocalRegistry {
	t.Helper()
	base := t.TempDir()
	ctx := t.Context()
	db, err := stationdb.OpenRegistry(ctx, filepath.Join(base, "test registry.sqlite3"), stationdb.AuditPolicy{FreshDefault: shard})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	r, err := ConnectLocal(ctx, db.DB, base, db.WriteAudit, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	if r.audit.writeShards != shard {
		t.Fatal("wrong input audit layout")
	}
	for _, sn := range []string{"board-a", "board-b", "board-c"} {
		if _, err := r.conn.ExecContext(ctx, "INSERT INTO boards VALUES(?,?,'{}',1,1,'','')", sn, sn); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

func TestCommittedDisplaySnapshot(t *testing.T) {
	r := localRegistryFixture(t, false)
	ctx := t.Context()
	tx, err := r.conn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "INSERT INTO ssh_credentials VALUES('board-a','demo','',1)"); err != nil {
		t.Fatal(err)
	}
	if m, err := r.DisplayLogins(ctx); err != nil || m["board-a"].Login.Saved {
		t.Fatal("uncommitted login visible or read blocked", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if m, err := r.DisplayLogins(ctx); err != nil || m["board-a"].Login.User != "demo" {
		t.Fatal("missed newly committed login", err)
	}
	if _, err := r.readers.ExecContext(ctx, "DELETE FROM ssh_credentials"); err == nil {
		t.Fatal("read pool allowed a write")
	}
	type pair [2]int
	counts, err := readLocal(ctx, r, "terminal-history", func(ctx context.Context, db journalReader) (pair, error) {
		var seen pair
		for i := range seen {
			if err := db.QueryRowContext(ctx, "SELECT count(*) FROM ssh_credentials").Scan(&seen[i]); err != nil {
				return pair{}, err
			}
			if i == 0 {
				if _, err := r.conn.ExecContext(ctx, "DELETE FROM ssh_credentials"); err != nil {
					return pair{}, err
				}
			}
		}
		return seen, nil
	})
	if err != nil || counts != (pair{1, 1}) {
		t.Fatal("snapshot changed mid-read", counts, err)
	}
	if m, err := r.DisplayLogins(ctx); err != nil || len(m) != 0 {
		t.Fatal("new read reused a stale snapshot", err)
	}
}

func TestDisplayOwnerParityAndRecovery(t *testing.T) {
	r := localRegistryFixture(t, true)
	ctx := t.Context()
	for _, statement := range []string{
		"INSERT INTO board_input_owners VALUES('board-a','id-a','web','client',2,'','active',1,1)",
		"INSERT INTO board_input_owners VALUES('board-c','id-c','web','client',3,'','released',1,1)",
		"INSERT INTO channel_input_owners VALUES('board-b','serial','conn','s','web','client','',1,'','active',1,1)",
		"INSERT INTO channel_input_owners VALUES('board-b','adb','conn','y','web','client','second',3,'','active',9999999999,1)",
		"INSERT INTO channel_input_owners VALUES('board-b','adb','conn','x','web','client','first',2,'','recovery',1,1)",
		"INSERT INTO channel_input_owners VALUES('board-c','ssh','old','z','web','client','closed',4,'','released',1,1)",
	} {
		if _, err := r.conn.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	all, err := r.DisplayLeases(ctx, "")
	if err != nil || len(all) != 2 || all["board-a"].InputOwner == nil || all["board-a"].InputOwner.State != "recovery" ||
		len(all["board-b"].ChannelOwners["serial"]) != 1 || all["board-b"].ChannelOwners["serial"][0].State != "recovery" {
		t.Fatal("display treated an expired lease as released", err)
	}
	checkState := func(want string) {
		t.Helper()
		var state string
		if err := r.conn.QueryRowContext(ctx, "SELECT state FROM board_input_owners WHERE serial='board-a'").Scan(&state); err != nil || state != want {
			t.Fatal("unexpected durable fence", state, err)
		}
	}
	checkState("active")
	for _, sn := range []string{"board-a", "board-b", "board-c"} {
		single, err := r.DisplayLeases(ctx, sn)
		if err != nil || len(single) > 1 || !reflect.DeepEqual(single[sn], all[sn]) {
			t.Fatal("different console and inventory ownership", sn, err)
		}
		status, err := r.Lease(ctx, LeaseRequest{Action: "status", Serial: sn, Actor: "service"})
		if err != nil || !reflect.DeepEqual(status, all[sn]) {
			t.Fatal("different writer and display ownership", sn, err)
		}
	}
	checkState("recovery")
}

func TestDisplayLoginsMatchOriginalSelection(t *testing.T) {
	r := localRegistryFixture(t, true)
	ctx := t.Context()
	for i, entry := range []struct{ sn, state, os, result string }{
		{"board-a", "completed", "first", "verified"},
		{"board-a", "completed", "debian", "verified"},
		{"board-a", "failed", "new", "not-started"},
		{"board-a", "running", "pending", "unknown"},
		{"board-b", "completed", "previous", "verified"},
		{"board-b", "failed", "", "unknown"},
	} {
		id := fmt.Sprintf("%024d", i)
		if _, err := r.conn.ExecContext(ctx, "INSERT INTO tasks VALUES(?,'flash','web','',?,'{}',NULL,'',1,?,0)", id, entry.state, i+1); err != nil {
			t.Fatal(err)
		}
		if _, err := r.conn.ExecContext(ctx, "INSERT INTO task_board_targets VALUES(?,?)", id, entry.sn); err != nil {
			t.Fatal(err)
		}
		if _, err := r.conn.ExecContext(ctx, "INSERT INTO flash_details VALUES(?,json_object('system_os',?,'write_result',?),0)", id, entry.os, entry.result); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.conn.ExecContext(ctx, "INSERT INTO ssh_credentials SELECT serial,label,'',4 FROM boards"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.conn.ExecContext(ctx, "INSERT INTO identity_conflicts VALUES('board-b',5)"); err != nil {
		t.Fatal(err)
	}
	m, err := r.DisplayLogins(ctx)
	if err != nil || m["board-a"].FlashOS.Family != "debian" || m["board-b"].FlashOS.Updated != 6 || m["board-b"].Login.Saved {
		t.Fatal("wrong latest image or conflicting identity", err)
	}
	for _, sn := range []string{"board-a", "board-b", "board-c"} {
		if single, err := r.DisplayLoginFor(ctx, sn); err != nil || single != m[sn] {
			t.Fatal("desktop and inventory disagree", sn, err)
		}
		os, err := lookupLatestFlashOS(ctx, r.conn, sn)
		if err != nil || m[sn].FlashOS != *os {
			t.Fatal("image selection differs", sn, err)
		}
		login, err := readTerminalLoginMetadata(ctx, r.conn, sn)
		if err != nil || m[sn].Login != login {
			t.Fatal("login projection differs", sn, err)
		}
	}
}

func TestBoardPublicationOrdersReceiptsButLeavesDisplayReadsAvailable(t *testing.T) {
	r := localRegistryFixture(t, false)
	ctx := t.Context()
	binding := IdentityRequest{Action: "bind", Serial: "board-d", Path: "uart", Device: "fixture",
		Info: json.RawMessage(`{"serial":"board-d"}`)}
	if _, err := r.BindAndPublish(ctx, binding, func() bool { return false }, func(*BoardRecord) error {
		t.Error("published a rejected attachment")
		return nil
	}); err == nil {
		t.Fatal("accepted a stale board")
	}
	// Pause only the in-memory publication. The writer must serialize
	// receipts while independent directory snapshots can still complete.
	entered := make(chan *BoardRecord)
	release := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := r.BindAndPublish(ctx, binding, nil, func(record *BoardRecord) error {
			entered <- record
			<-release
			return nil
		})
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("binding returned before publication: %v", err)
	case record := <-entered:
		if record == nil || record.Serial != binding.Serial {
			t.Error("published the wrong board")
		}
	}
	read, cancel := context.WithTimeout(ctx, time.Second)
	_, displayErr := r.DisplayLeases(read, "")
	cancel()
	id := strings.Repeat("1", 24)
	query := ReceiptQuery{Actor: "web", TaskID: &id}
	read, cancel = context.WithTimeout(ctx, 50*time.Millisecond)
	_, receiptErr := r.Receipt(read, query)
	cancel()
	close(release)
	if err := <-done; err != nil || displayErr != nil || !errors.Is(receiptErr, context.DeadlineExceeded) {
		t.Fatalf("bind=%v display=%v receipt=%v", err, displayErr, receiptErr)
	}
	if reply, err := r.Receipt(ctx, query); err != nil || reply.Status != 404 {
		t.Fatalf("receipt lookup did not resume: %d %v", reply.Status, err)
	}
}

func TestDisplayReadsRespectCancellationAndFencing(t *testing.T) {
	r := localRegistryFixture(t, true)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := r.DisplayLeases(ctx, ""); err == nil || r.Lost() {
		t.Fatal("cancelled read affected the writer")
	}
	if v, err := readLocal(t.Context(), r, "device-owners", func(context.Context, journalReader) (bool, error) {
		r.Fence()
		return true, nil
	}); !errors.Is(err, ErrRegistryLost) || v {
		t.Fatal("published a result across a registry fence", err)
	}
	if m, err := r.DisplayLeases(t.Context(), ""); !errors.Is(err, ErrRegistryLost) || m != nil {
		t.Fatal("lost owner appeared usable", err)
	}
}

func TestRegistryFailureDiagnostic(t *testing.T) {
	for _, tc := range []struct {
		cause string
		err   error
	}{
		{"connection", sql.ErrConnDone},
		{"transaction", ErrJournalConnection},
		{"write-timeout", context.DeadlineExceeded},
	} {
		t.Run(tc.cause, func(t *testing.T) {
			r := localRegistryFixture(t, false)
			ctx := t.Context()
			if tc.cause == "write-timeout" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 100*time.Millisecond)
				defer cancel()
			}
			_, err := useLocalOp(ctx, r, true, "attach", func(ctx context.Context, _ *sql.Conn) (int, error) {
				if tc.cause == "write-timeout" {
					<-ctx.Done()
				}
				return 0, fmt.Errorf("private fixture: %w", tc.err)
			})
			if err != ErrRegistryLost || !r.Lost() {
				t.Fatal("unexpected client result", err)
			}
			r.Fence() // A later cleanup failure must not hide the original reason.
			failure := r.Failure()
			if !errors.Is(failure, ErrRegistryLost) || !strings.Contains(failure.Error(), tc.cause) ||
				!strings.Contains(failure.Error(), "op=attach queue_ms=") || !strings.Contains(failure.Error(), "work_ms=") ||
				strings.Contains(failure.Error(), "private") {
				t.Fatal("unsafe or incomplete service diagnostic", failure)
			}
		})
	}
}

func TestRegistryTimingBoundedAndPrivate(t *testing.T) {
	r := localRegistryFixture(t, false)
	for range 33 {
		r.timings.record("input-check", time.Now().Add(-time.Second), time.Time{}, errors.New("sensitive fixture"))
	}
	r.timings.record("device-owners", time.Now().Add(-time.Second), time.Now().Add(-500*time.Millisecond), nil)
	r.timings.record("registry", time.Now(), time.Now(), nil)
	timings := r.SlowOperations()
	encoded, err := json.Marshal(timings)
	if err != nil || len(timings) != 32 || strings.Contains(string(encoded), "sensitive") ||
		timings[0].QueueMS < 1000 || timings[0].WorkMS != 0 || !timings[0].Failed || timings[31].Failed ||
		timings[31].QueueMS < 500 || timings[31].WorkMS < 500 || timings[31].Operation != "device-owners" {
		t.Fatal("invalid slow operation diagnostics", err)
	}
}

func TestHistoryReadersLeaveRoomForOwners(t *testing.T) {
	r := localRegistryFixture(t, false)
	ready, release, done := make(chan struct{}, 2), make(chan struct{}), make(chan error, 2)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	for _, op := range []string{"terminal-history", "command-history"} {
		go func() {
			_, err := readLocal(ctx, r, op, func(ctx context.Context, db journalReader) (int, error) {
				var n int
				if err := db.QueryRowContext(ctx, "SELECT count(*) FROM boards").Scan(&n); err != nil {
					return 0, err
				}
				ready <- struct{}{}
				select {
				case <-release:
					return n, nil
				case <-ctx.Done():
					return 0, ctx.Err()
				}
			})
			done <- err
		}()
	}
	defer func() {
		close(release)
		for range 2 {
			if err := <-done; err != nil {
				t.Error(err)
			}
		}
	}()
	for range 2 {
		select {
		case <-ready:
		case <-ctx.Done():
			t.Fatal("history readers blocked each other")
		}
	}
	if _, err := r.DisplayLeases(ctx, ""); err != nil {
		t.Error("history starved ownership lookup", err)
	}
	if _, err := r.Audit(ctx, AuditRequest{Action: "record", Serial: "board-a", SID: "serial", Actor: "web"}); err != nil {
		t.Error("history starved an input audit", err)
	}
}

func TestLocalAuditSlowBoardDoesNotBlockOtherInputs(t *testing.T) {
	r := localRegistryFixture(t, true)
	ctx := t.Context()
	input := func(sn, sid string) AuditRequest {
		t.Helper()
		p, err := r.Audit(ctx, AuditRequest{Action: "prepare", Serial: sn})
		if err != nil {
			t.Fatal(err)
		}
		return AuditRequest{Action: "record", Serial: sn, SID: sid, Actor: "web", AuditKey: p.AuditKey, Commands: []string{"uptime"}}
	}
	a, b := input("board-a", "serial"), input("board-b", "adb-demo")
	key, ok := r.audit.checkTicket(a.Serial, a.AuditKey)
	if !ok {
		t.Fatal("bad ticket")
	}
	_, release := r.audit.shardWrites.reserve(key)
	// Hold route resolution until A has entered the writer. B will always
	// queue behind A's admission, never race ahead of it.
	r.audit.mainLock.Lock()
	done := make(chan error, 1)
	go func() {
		_, err := r.Audit(ctx, a)
		done <- err
	}()
	defer func() {
		release()
		if err := <-done; err != nil {
			t.Error(err)
		}
		for _, sn := range []string{a.Serial, b.Serial} {
			h, err := r.Audit(ctx, AuditRequest{Action: "commands", Serial: sn})
			if err != nil || h.Commands == nil || len(*h.Commands) != 1 || (*h.Commands)[0].UseCount != 1 {
				t.Error("command not recorded exactly once", sn, err)
			}
		}
	}()
	for until := time.Now().Add(time.Second); len(r.token) == 0; {
		if time.Now().After(until) {
			r.audit.mainLock.Unlock()
			t.Fatal("input did not reach route resolution")
		}
		time.Sleep(time.Millisecond)
	}
	r.audit.mainLock.Unlock()
	check, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if _, err := r.Audit(check, b); err != nil {
		t.Fatal("independent input blocked", err)
	}
	if m, err := r.Audit(check, AuditRequest{Action: "commands", Serial: a.Serial}); err != nil || m.Commands == nil || len(*m.Commands) != 0 {
		t.Fatal("waiting input appeared in history", err)
	}
	if r.audit.shardWrites.previous(key) == nil {
		t.Fatal("same-board input passed its predecessor")
	}
}

func TestLocalAuditConcurrentHistory(t *testing.T) {
	for _, shard := range []bool{false, true} {
		t.Run(fmt.Sprint("perBoard=", shard), func(t *testing.T) {
			r := localRegistryFixture(t, shard)
			ctx := t.Context()
			const sn, total = "board-a", 24
			const command = "echo demo"
			prepare := AuditRequest{Action: "prepare", Serial: sn}
			query := AuditRequest{Action: "commands", Serial: sn}
			prepared, err := r.Audit(ctx, prepare)
			if err != nil {
				t.Fatal(err)
			}
			run := func(sid string) error {
				for i := range total {
					p, err := r.Audit(ctx, prepare)
					if err != nil {
						return err
					}
					record := AuditRequest{Action: "record", Serial: sn, Actor: "web", SID: sid, AuditKey: p.AuditKey}
					if i%2 == 0 {
						record.Commands = []string{command}
					}
					if _, err := r.Audit(ctx, record); err != nil {
						return err
					}
				}
				return nil
			}
			read := func() error {
				var previous int64
				for range total {
					reply, err := r.Audit(ctx, query)
					if err != nil {
						return err
					}
					if len(*reply.Commands) == 0 && previous == 0 {
						continue
					}
					if len(*reply.Commands) != 1 || (*reply.Commands)[0].Command != command || (*reply.Commands)[0].UseCount < previous {
						return errors.New("partial or out-of-order command history")
					}
					previous = (*reply.Commands)[0].UseCount
				}
				return nil
			}
			done := make(chan error, 4)
			for _, sid := range []string{"serial", "ssh-demo"} {
				go func() { done <- run(sid) }()
				go func() { done <- read() }()
			}
			for range 4 {
				if err := <-done; err != nil {
					t.Error(err)
				}
			}
			m, err := r.Audit(ctx, query)
			if err != nil || len(*m.Commands) != 1 || (*m.Commands)[0].UseCount != total {
				t.Fatal("wrong command count", err)
			}
			var n int
			if !shard {
				err = r.conn.QueryRowContext(ctx, "SELECT count(*) FROM events WHERE action='session-send'").Scan(&n)
			} else {
				key, _ := r.audit.checkTicket(sn, prepared.AuditKey)
				db, e := r.audit.files.open(ctx, key, "ro")
				if e != nil {
					t.Fatal(e)
				}
				defer db.Close()
				err = db.QueryRowContext(ctx, "SELECT count(*) FROM input_audit").Scan(&n)
			}
			if err != nil || n != 2*total {
				t.Fatal("lost input audit, including empty returns", n, err)
			}
		})
	}
}

// Exercise the actual statements with the bundled SQLite planner. A missing
// connection or switch is the common case, and must not read all old rows.
func TestRegistryRecoveryQueryPlans(t *testing.T) {
	r := localRegistryFixture(t, false)
	for _, q := range []struct {
		stmt, index string
		args        []any
	}{
		{pendingBoardSwitchSQL, "switch_events", []any{"port"}},
		{boardDirectorySQL, "adb_path_events", nil},
		{insertCaptureSQL, "collector_events", []any{1, "serial-capture-started", "{}", "board-a", "new", "serial-capture-started", "{}"}},
		{bindConnectionArtifactsSQL, "task_connection", []any{"board-a", "new"}},
		{expirePlansSQL, "task_state_kind", []any{2, 1}},
	} {
		rows, err := r.conn.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+q.stmt, q.args...)
		if err != nil {
			t.Fatal(err)
		}
		var plan []string
		for rows.Next() {
			var id, parent, unused int
			var step string
			if err := rows.Scan(&id, &parent, &unused, &step); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, step)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(strings.Join(plan, "\n"), "INDEX "+q.index+" (") {
			t.Errorf("expected lookup via %s, got %v", q.index, plan)
		}
	}
}
