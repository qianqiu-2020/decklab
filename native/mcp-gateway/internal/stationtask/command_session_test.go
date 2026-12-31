//go:build decklab_registry_slice

package stationtask

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationdb"
	"decklab/mcp-gateway/internal/stationlease"
)

func commandJournal(t *testing.T) (*sql.Conn, boardAdmission) {
	t.Helper()
	conn, q := boardJournalFixture(t)
	_, err := conn.ExecContext(t.Context(), `ALTER TABLE task_flash_targets ADD COLUMN generation TEXT; CREATE TABLE transfer_artifacts(id TEXT PRIMARY KEY, task_id TEXT REFERENCES tasks(id), state TEXT)`)
	if err != nil {
		t.Fatal(err)
	}
	q.CommandSession = true
	return conn, q
}

func completeSessionCommand(t *testing.T, conn *sql.Conn, q boardAdmission) string {
	t.Helper()
	id := claimBoardJournalTask(t, conn, q)
	step := boardTransition{desktopTransition: desktopTransition{TaskID: id, Event: "issue", Result: json.RawMessage(runningBoardResult)}, Proof: q.Proof}
	for _, event := range []string{"issue", "update", "complete"} {
		step.Event = event
		if ok, err := changeBoard(t.Context(), conn, step); err != nil || !ok {
			t.Fatalf("%s: %v", event, err)
		}
		step.Proof = nil
		step.Result = json.RawMessage(exitedBoardResult)
		step.Outcome = ""
		if event == "issue" {
			step.Outcome = "observed"
		}
	}
	return id
}

func TestCommandSessionJournal(t *testing.T) {
	ctx := t.Context()
	conn, q := commandJournal(t)
	// The 1,500-command history can outlive the short fixture lease
	// under the race detector. Use the real renewal path before the run.
	renew := boardLeaseRequest{Action: "renew", Actor: q.Actor, ClientID: q.ClientID, Serial: q.Serial, Proof: q.Proof, TTL: 3600}
	if _, err := mutateBoardLease(ctx, conn, renew); err != nil {
		t.Fatal(err)
	}
	var firstID, session string
	count := 1500
	if testing.Short() {
		count = 100
	}
	for i := range count {
		q.RequestID = fmt.Sprintf("command-%04d", i)
		id := completeSessionCommand(t, conn, q)
		if i == 0 {
			firstID = id
			got := ReadReceipt(ctx, conn, ReceiptQuery{Actor: q.Actor, RequestID: &q.RequestID})
			if got.Status != 200 || got.Task.ID != id || got.Task.CommandIndex != 1 || !taskReceiptID.MatchString(got.Task.CommandSessionID) || !strings.Contains(string(got.Task.Result), "9007199254740993") {
				t.Fatalf("receipt: %+v", got)
			}
			session = got.Task.CommandSessionID
		}
	}
	var tasks, steps, targets, details, holds, requests int
	if err := conn.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM tasks),(SELECT count(*) FROM command_steps WHERE result IS NOT NULL),
		(SELECT count(*) FROM task_targets),(SELECT count(*) FROM flash_details),(SELECT count(*) FROM flash_resource_holds),
		(SELECT count(*) FROM flash_requests)`).Scan(&tasks, &steps, &targets, &details, &holds, &requests); err != nil || tasks != 1 || steps != count || targets != 1 || details != 0 || holds != 0 || requests != count {
		t.Fatal(tasks, steps, targets, details, holds, requests, err)
	}
	t.Logf("%d commands: %d task, %d steps, %d targets, %d recovery holds", count, tasks, steps, targets, holds)
	q.RequestID = "command-0000"
	q.Active = q.Limit
	replay, err := acceptBoard(ctx, conn, q)
	if err != nil || !replay.Replayed || replay.TaskID != firstID {
		t.Fatal("lost original request", err, replay)
	}
	q.InputDigest = strings.Repeat("e", 64)
	_, err = acceptBoard(ctx, conn, q)
	checkDesktopFailure(t, err, 409)
	other := "other"
	for _, id := range []string{firstID, session} {
		for _, request := range []ReceiptQuery{{Actor: other, TaskID: &id}, {Actor: q.Actor, Serial: &other, TaskID: &id}, {Actor: q.Actor, ConnectionID: &other, TaskID: &id}} {
			if got := ReadReceipt(ctx, conn, request); got.Status != 404 {
				t.Fatal("outside caller scope", got.Status)
			}
		}
	}
	after := int64(0)
	for {
		got := ReadReceipt(ctx, conn, ReceiptQuery{Actor: q.Actor, Serial: &q.Serial, TaskID: &session, CommandsAfter: &after, CommandsLimit: 91})
		if got.Status != 200 || got.Task.Kind != commandSessionKind || got.Task.RequestID != nil || got.CommandPage == nil || got.Task.State != "running" {
			t.Fatalf("session read: %+v", got)
		}
		for _, item := range got.CommandPage.Commands {
			after++
			if item.Index != after || item.ExitCode == nil || *item.ExitCode != 0 || item.Outcome != "observed" || item.RequestID != fmt.Sprintf("command-%04d", after-1) {
				t.Fatalf("step %d: %+v", after, item)
			}
		}
		if got.CommandPage.Next != after || got.CommandPage.More != (after < int64(count)) {
			t.Fatal("bad cursor", after)
		}
		if !got.CommandPage.More {
			break
		}
	}
	lease := boardLeaseRequest{Action: "release", Serial: q.Serial, Actor: q.Actor, ClientID: q.ClientID, Proof: q.Proof}
	if _, err := mutateBoardLease(ctx, conn, lease); err != nil {
		t.Fatal("idle session blocks release", err)
	}
	got := ReadReceipt(ctx, conn, ReceiptQuery{Actor: q.Actor, TaskID: &session})
	if got.Status != 200 || got.Task.State != "completed" || !strings.Contains(string(got.Task.Result), fmt.Sprintf(`"successful_commands":%d`, count)) || !strings.Contains(string(got.Task.Result), `"lease_released":true`) {
		t.Fatalf("finished: %+v", got.Task)
	}
	raw, _ := json.Marshal(got)
	if strings.Contains(string(raw), q.Proof.Token) || strings.Contains(string(raw), "printf fixture") {
		t.Fatal("proof or command in parent")
	}
	q.RequestID = "post-release"
	q.Active = 0
	_, err = acceptBoard(ctx, conn, q)
	checkDesktopFailure(t, err, 423)
}

func TestCommandSessionRenewAndReconnect(t *testing.T) {
	ctx := t.Context()
	conn, q := commandJournal(t)
	run := func(request string) *TaskReceipt {
		t.Helper()
		q.RequestID = request
		id := completeSessionCommand(t, conn, q)
		got := ReadReceipt(ctx, conn, ReceiptQuery{Actor: q.Actor, TaskID: &id})
		if got.Status != 200 || got.Task.CommandSessionID == "" {
			t.Fatal("missing receipt", got)
		}
		return got.Task
	}
	first := run("first-command")
	lease := boardLeaseRequest{Action: "renew", Serial: q.Serial, Actor: q.Actor, ClientID: q.ClientID, Proof: q.Proof, TTL: 300}
	if _, err := mutateBoardLease(ctx, conn, lease); err != nil {
		t.Fatal(err)
	}
	if next := run("after-renew"); next.CommandSessionID != first.CommandSessionID || next.CommandIndex != 2 {
		t.Fatal("renewal split history")
	}
	original := q.ConnectionID
	q.ConnectionID = "new-connection"
	if _, err := conn.ExecContext(ctx, "INSERT INTO connection_identities VALUES (?,?)", q.ConnectionID, q.Serial); err != nil {
		t.Fatal(err)
	}
	last := run("after-reconnect")
	if last.CommandSessionID == first.CommandSessionID || last.CommandIndex != 1 {
		t.Fatal("reconnect reused the old attachment")
	}
	lease.Action, lease.TTL = "release", 0
	if _, err := mutateBoardLease(ctx, conn, lease); err != nil {
		t.Fatal(err)
	}
	for id, connection := range map[string]string{first.CommandSessionID: original, last.CommandSessionID: q.ConnectionID} {
		got := ReadReceipt(ctx, conn, ReceiptQuery{Actor: q.Actor, TaskID: &id, ConnectionID: &connection})
		if got.Status != 200 || got.Task.State != "completed" || !strings.Contains(string(got.Task.Result), `"lease_released":true`) {
			t.Fatalf("release did not close history for %s: %+v", connection, got)
		}
	}
}

func TestCommandSessionRecoveryAndNextLease(t *testing.T) {
	ctx := t.Context()
	conn, q := commandJournal(t)
	first := completeSessionCommand(t, conn, q)
	parent := ReadReceipt(ctx, conn, ReceiptQuery{Actor: q.Actor, TaskID: &first}).Task.CommandSessionID
	q.RequestID = "lost-exit"
	id := claimBoardJournalTask(t, conn, q)
	recovery := loseBoardExitReceipt(t, conn, q, id)
	release := boardLeaseRequest{Action: "release", Serial: q.Serial, Actor: q.Actor, ClientID: q.ClientID, Proof: q.Proof}
	_, err := mutateBoardLease(ctx, conn, release)
	checkDesktopFailure(t, err, 423)
	if changed, err := recoverSupportedOperation(ctx, conn, recovery, false, true); err != nil || !changed {
		t.Fatal("confirm original lost exit", err)
	}
	if _, err := mutateBoardLease(ctx, conn, release); err != nil {
		t.Fatal("confirmed command blocked release", err)
	}
	after := int64(1)
	page := ReadReceipt(ctx, conn, ReceiptQuery{Actor: q.Actor, TaskID: &parent, CommandsAfter: &after, CommandsLimit: 1})
	if page.Status != 200 || page.Task.State != "failed" || string(page.Task.Outcome) != `"unknown"` ||
		!strings.Contains(string(page.Task.Result), `"unknown_commands":1`) || len(page.CommandPage.Commands) != 1 {
		t.Fatal("unknown outcome lost", page)
	}
	step := page.CommandPage.Commands[0]
	if step.ID != id || !step.Recovered || step.Outcome != "unknown" || step.ExitCode != nil || step.Cleanup != nil && *step.Cleanup {
		t.Fatal("unknown exit promoted to success", step)
	}
	claim, err := mutateBoardLease(ctx, conn, boardLeaseRequest{Action: "claim", Actor: q.Actor, ClientID: q.ClientID,
		Serial: q.Serial, ConnectionID: q.ConnectionID, TTL: 300})
	if err != nil || claim.ExecutionLease == nil || claim.ExecutionLease.Generation <= q.Proof.Generation {
		t.Fatal("new reservation", err)
	}
	q.Proof, q.RequestID = claim.ExecutionLease, "new-session"
	next := completeSessionCommand(t, conn, q)
	got := ReadReceipt(ctx, conn, ReceiptQuery{Actor: q.Actor, TaskID: &next})
	if got.Status != 200 || got.Task.CommandSessionID == parent || got.Task.CommandIndex != 1 {
		t.Fatal("new lease reused old history", got)
	}
	if _, err = mutateBoardLease(ctx, conn, release); err == nil {
		t.Fatal("old release affected new lease")
	}
}

func TestCommandSessionFleetDelegation(t *testing.T) {
	ctx := t.Context()
	conn, q := commandJournal(t)
	if _, err := mutateBoardLease(ctx, conn, boardLeaseRequest{Action: "release", Serial: q.Serial, Actor: q.Actor, ClientID: q.ClientID, Proof: q.Proof}); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `CREATE TABLE fleet_claims(
		id TEXT PRIMARY KEY, serial TEXT NOT NULL, connection_id TEXT NOT NULL, actor TEXT NOT NULL, generation INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	owner := boardLeaseRequest{Action: "claim", Serial: q.Serial, ConnectionID: q.ConnectionID,
		Actor: "fleet/fixture/allocation", ClientID: "allocator", TTL: 300,
		FleetClaim: &stationlease.Allocation{ID: strings.Repeat("b", 32), Token: strings.Repeat("t", 43),
			ExpiresBefore: int64(desktopJournalTime()) + 60}}
	claim, err := mutateBoardLease(ctx, conn, owner)
	if err != nil || claim.ExecutionLease == nil {
		t.Fatal("fleet claim failed", err)
	}
	delegated := *claim.ExecutionLease
	delegated.Delegate = "shared-agent/0123456789abcdef"
	q.Proof, q.ClientID, q.Actor = &delegated, "caller", delegated.Delegate
	id := completeSessionCommand(t, conn, q)
	session := ReadReceipt(ctx, conn, ReceiptQuery{Actor: q.Actor, TaskID: &id}).Task.CommandSessionID
	summary := func(state string) {
		t.Helper()
		r := ReadReceipt(ctx, conn, ReceiptQuery{Actor: q.Actor, TaskID: &session})
		if r.Status != 200 || r.Task.State != state {
			t.Fatal("wrong delegated lease status", r.Task, r.Detail)
		}
	}
	summary("running")
	other := q
	other.Actor, other.RequestID = "shared-agent/123456789abcdef0", "other-command"
	if _, err := acceptBoard(ctx, conn, other); err == nil {
		t.Fatal("another actor used the original delegation")
	}
	if r := ReadReceipt(ctx, conn, ReceiptQuery{Actor: other.Actor, TaskID: &session}); r.Status != 404 {
		t.Fatal("another actor read the original command session")
	}
	if _, err := mutateBoardLease(ctx, conn, boardLeaseRequest{Action: "release", Serial: q.Serial, Actor: q.Actor, ClientID: q.ClientID, Proof: &delegated}); err == nil {
		t.Fatal("delegated actor released a fleet lease")
	}
	summary("running")
	if _, err := mutateBoardLease(ctx, conn, boardLeaseRequest{Action: "release", Serial: owner.Serial, Actor: owner.Actor, ClientID: owner.ClientID, Proof: claim.ExecutionLease}); err != nil {
		t.Fatal(err)
	}
	summary("completed")
}

func TestCommandSessionRestart(t *testing.T) {
	conn, q := commandJournal(t)
	ctx := t.Context()
	first := completeSessionCommand(t, conn, q)
	q.RequestID = "command-interrupted"
	id := claimBoardJournalTask(t, conn, q)
	issued := boardTransition{desktopTransition: desktopTransition{TaskID: id, Event: "issue", Result: json.RawMessage(runningBoardResult)}, Proof: q.Proof}
	if _, err := changeBoard(ctx, conn, issued); err != nil {
		t.Fatal(err)
	}
	if n, err := RecoverBoard(ctx, conn); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	original := ReadReceipt(ctx, conn, ReceiptQuery{Actor: q.Actor, TaskID: &first})
	got := ReadReceipt(ctx, conn, ReceiptQuery{Actor: q.Actor, TaskID: &id})
	if original.Status != 200 || original.Task.State != "completed" || got.Status != 200 || got.Task.State != "interrupted" || string(got.Task.Outcome) != `"unknown"` || got.Task.CommandSessionID != original.Task.CommandSessionID {
		t.Fatal(original, got)
	}
	parent := ReadReceipt(ctx, conn, ReceiptQuery{Actor: q.Actor, TaskID: &got.Task.CommandSessionID})
	if parent.Status != 200 || parent.Task.State != "interrupted" || string(parent.Task.Outcome) != `"unknown"` ||
		!strings.Contains(string(parent.Task.Result), `"unknown_commands":1`) || !strings.Contains(string(parent.Task.Result), `"lease_state":"recovery"`) {
		t.Fatalf("restart escaped protection: %+v", parent.Task)
	}
	release := boardLeaseRequest{Action: "release", Serial: q.Serial, Actor: q.Actor, ClientID: q.ClientID, Proof: q.Proof}
	if _, err := mutateBoardLease(ctx, conn, release); err == nil {
		t.Fatal("restart lost protection")
	}
}

// Compare allocated live SQLite pages under the full shipping schema. The
// same small command and exit evidence are recorded for both paths. This is
// not a bound on the size of output, the WAL or uploaded artifacts.
func TestCommandSessionStorage(t *testing.T) {
	if testing.Short() {
		t.Skip("long history")
	}
	ctx := t.Context()
	const n = 1500
	measure := func(grouped bool) (int, int) {
		db, err := stationdb.OpenRegistry(ctx, ":memory:", stationdb.AuditPolicy{})
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		conn, err := db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if _, err := conn.ExecContext(ctx, `INSERT INTO boards VALUES('mock-board','sample','{}',1,1,'','');
			INSERT INTO connection_identities VALUES ('mock-connection','mock-board',1)`); err != nil {
			t.Fatal(err)
		}
		lease := boardLeaseRequest{Action: "claim", Actor: "web", ClientID: "test-client", Serial: "mock-board", ConnectionID: "mock-connection", TTL: 3600}
		claim, err := mutateBoardLease(ctx, conn, lease)
		if err != nil {
			t.Fatal(err)
		}
		size := func() int {
			var bytes int
			if err := conn.QueryRowContext(ctx, `SELECT (page_count-freelist_count)*page_size FROM pragma_page_count,pragma_freelist_count,pragma_page_size`).Scan(&bytes); err != nil {
				t.Fatal(err)
			}
			return bytes
		}
		initial := size()
		q := boardAdmission{desktopAdmission: desktopAdmission{Actor: lease.Actor, ClientID: lease.ClientID, Serial: lease.Serial, ConnectionID: lease.ConnectionID,
			InputDigest: strings.Repeat("a", 64), Limit: 4}, Kind: adbBoardTask, Proof: claim.ExecutionLease, USBPort: "1-2.3", CommandSession: grouped}
		for i := range n {
			q.RequestID = fmt.Sprintf("command-%04d", i)
			completeSessionCommand(t, conn, q)
		}
		lease.Action, lease.Proof = "release", q.Proof
		if _, err := mutateBoardLease(ctx, conn, lease); err != nil {
			t.Fatal(err)
		}
		list := ReadReceipt(ctx, conn, ReceiptQuery{Actor: lease.Actor, Limit: 50})
		want := 50
		if grouped {
			want = 1
		}
		raw, err := json.Marshal(list)
		if list.Status != 200 || list.Tasks == nil || len(*list.Tasks) != want || err != nil {
			t.Fatal(list.Status, list.Detail, err)
		}
		return size() - initial, len(raw)
	}
	before, oldPage := measure(false)
	after, newPage := measure(true)
	t.Logf("%d observed commands | live database growth %d -> %d bytes | first list (limit=50) %d -> %d bytes", n, before, after, oldPage, newPage)
	if after >= before || newPage >= oldPage {
		t.Error("command history did not shrink")
	}
}

func TestIdleLeaseExpiryClosesObservedSession(t *testing.T) {
	for _, firstRead := range []bool{false, true} {
		t.Run(fmt.Sprintf("read-first-%t", firstRead), func(t *testing.T) {
			ctx := t.Context()
			conn, q := commandJournal(t)
			registry := &LocalRegistry{conn: conn, token: make(chan struct{}, 1)}
			id := completeSessionCommand(t, conn, q)
			parent := ReadReceipt(ctx, conn, ReceiptQuery{Actor: q.Actor, TaskID: &id}).Task.CommandSessionID
			query := boardLeaseRequest{Action: "status", Serial: q.Serial, Actor: q.Actor, ClientID: q.ClientID}
			lease, err := mutateBoardLease(ctx, conn, query)
			if err != nil || lease.InputOwner == nil {
				t.Fatal("missing lease", err)
			}
			owner := *lease.InputOwner
			// Emulate a timer that fired before the renewal reply was delivered.
			owner.Expires = 1
			expiry, err := registry.ExpireIdleLease(ctx, owner, q.ConnectionID)
			if err != nil || expiry.Released || expiry.Next != lease.InputOwner.Expires {
				t.Fatal("renewal ignored", expiry, err)
			}
			if _, err = conn.ExecContext(ctx, "UPDATE board_input_owners SET expires=1"); err != nil {
				t.Fatal(err)
			}
			if firstRead {
				r, err := mutateBoardLease(ctx, conn, query)
				if err != nil || r.InputOwner == nil || r.InputOwner.State != "recovery" {
					t.Fatal("expired status", err)
				}
			}
			expiry, err = registry.ExpireIdleLease(ctx, owner, q.ConnectionID)
			if err != nil || !expiry.Released {
				t.Fatal("did not release idle reservation", expiry, err)
			}
			got := ReadReceipt(ctx, conn, ReceiptQuery{Actor: q.Actor, TaskID: &parent})
			if got.Status != 200 || got.Task.State != "completed" || !strings.Contains(string(got.Task.Result), `"lease_released":true`) {
				t.Fatalf("lost observed result for %s: %+v", parent, got)
			}
		})
	}
}
