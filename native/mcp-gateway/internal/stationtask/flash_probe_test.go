//go:build decklab_registry_slice

package stationtask

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
)

func flashProbeFixture(t *testing.T) (*sql.Conn, flashProbeRequest) {
	t.Helper()
	db, board := boardJournalFixture(t)
	req := flashProbeRequest{
		Action: "accept", TaskID: strings.Repeat("a", 24), Actor: board.Actor, ClientID: board.ClientID,
		TargetID: strings.Repeat("b", 24), Generation: strings.Repeat("c", 24), Serial: board.Serial, Proof: board.Proof,
	}
	for _, statement := range []string{
		"ALTER TABLE flash_targets ADD generation TEXT",
		"ALTER TABLE flash_targets ADD document TEXT",
		"ALTER TABLE flash_targets ADD seen REAL",
		"ALTER TABLE flash_targets ADD present INTEGER",
		"ALTER TABLE task_flash_targets ADD generation TEXT",
	} {
		if _, err := db.ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.ExecContext(t.Context(), `INSERT INTO flash_targets VALUES(?,?,?,?,1,1)`, req.TargetID,
		req.Serial, req.Generation, `{"device":{"port_path":[1,2,3],"usb_address":7},"endpoint":"1.2.3"}`); err != nil {
		t.Fatal(err)
	}
	return db, req
}

func TestFlashProbeKeepsExactHoldsUntilOriginalAttemptIsConfirmed(t *testing.T) {
	ctx := t.Context()
	db, req := flashProbeFixture(t)
	withoutProof := req
	withoutProof.Proof = nil
	_, err := flashProbeJournal(ctx, db, withoutProof)
	checkDesktopFailure(t, err, 423)
	if _, err := flashProbeJournal(ctx, db, req); err != nil {
		t.Fatal(err)
	}
	second := req
	second.TaskID = strings.Repeat("d", 24)
	_, err = flashProbeJournal(ctx, db, second)
	checkDesktopFailure(t, err, 423)
	req.Action = "issue"
	if _, err := flashProbeJournal(ctx, db, req); err != nil {
		t.Fatal(err)
	}
	if count, err := RecoverBoard(ctx, db); err != nil || count != 1 {
		t.Fatalf("startup recovery: count=%d, %v", count, err)
	}
	var state, outcome string
	if err := db.QueryRowContext(ctx, `SELECT state,json_extract(result,'$._task_outcome') FROM tasks WHERE id=?`,
		req.TaskID).Scan(&state, &outcome); err != nil || state != "interrupted" || outcome != "unknown" {
		t.Fatalf("changed interrupted outcome: %q %q %v", state, outcome, err)
	}
	recover := req
	recover.Action, recover.Attempt, recover.Stopped, recover.Reason =
		"recover", second.TaskID, true, "confirmed old adapter stopped"
	_, err = flashProbeJournal(ctx, db, recover)
	checkDesktopFailure(t, err, 409)
	recover.Attempt = req.TaskID
	for range 2 {
		if _, err := flashProbeJournal(ctx, db, recover); err != nil {
			t.Fatal(err)
		}
	}
	var holds, confirmations int
	err = db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM flash_resource_holds WHERE task_id=?),
		(SELECT count(*) FROM events WHERE action='flash-recovery-confirmed')`, req.TaskID).Scan(&holds, &confirmations)
	if err != nil || holds != 0 || confirmations != 1 {
		t.Fatalf("recovery did not release exact holds once: %d / %d %v", holds, confirmations, err)
	}
}

func TestFlashProbeCapabilityAndCompletionCommitTogether(t *testing.T) {
	ctx := t.Context()
	db, req := flashProbeFixture(t)
	if _, err := flashProbeJournal(ctx, db, req); err != nil {
		t.Fatal(err)
	}
	req.Action = "issue"
	if _, err := flashProbeJournal(ctx, db, req); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `CREATE TRIGGER reject_probe_completion BEFORE UPDATE OF state ON tasks
		WHEN NEW.state='completed' BEGIN SELECT RAISE(ABORT, 'fixture blocked completion'); END`); err != nil {
		t.Fatal(err)
	}
	req.Action, req.Cleanup = "finish", true
	req.Document = json.RawMessage(`{"supported":true,"endpoint":"invalid","device":{"port_path":[9,9]}}`)
	if _, err := flashProbeJournal(ctx, db, req); err == nil {
		t.Fatal("uncommitted capability acknowledged")
	}
	var document, state string
	if err := db.QueryRowContext(ctx, `SELECT f.document,t.state FROM flash_targets f,tasks t WHERE
		f.id=? AND t.id=?`, req.TargetID, req.TaskID).Scan(&document, &state); err != nil ||
		strings.Contains(document, "supported") || state != "running" {
		t.Fatalf("capability escaped rolled-back transaction: %s %s %v", document, state, err)
	}
}

func TestFlashProbeCancelledThroughRegistryBeforeTransport(t *testing.T) {
	ctx := t.Context()
	db, req := flashProbeFixture(t)
	if _, err := flashProbeJournal(ctx, db, req); err != nil {
		t.Fatal(err)
	}
	wire := `{"version":1,"sequence":1,"operation":"cancel","actor":"web","task_id":"` + req.TaskID + "\"}\n"
	var output bytes.Buffer
	if err := ServeBoardRegistry(ctx, strings.NewReader(wire), &output, db); err != nil {
		t.Fatal(err)
	}
	var reply registryReply
	if err := json.Unmarshal(output.Bytes(), &reply); err != nil || reply.Status != 200 ||
		reply.Changed == nil || !*reply.Changed {
		t.Fatalf("cancel was not acknowledged: %s %v", &output, err)
	}
	req.Action = "issue"
	_, err := flashProbeJournal(ctx, db, req)
	checkManualRecoveryFailure(t, err, 409, "task cancelled")
	req.Action, req.Error, req.Cleanup, req.Cancelled = "finish", "task cancelled", true, true
	if _, err := flashProbeJournal(ctx, db, req); err != nil {
		t.Fatal(err)
	}
	var state, outcome string
	if err := db.QueryRowContext(ctx, `SELECT state,json_extract(result,'$._task_outcome') FROM tasks WHERE id=?`,
		req.TaskID).Scan(&state, &outcome); err != nil || state != "cancelled" || outcome != "not-issued" {
		t.Fatalf("cancelled probe was issued: %q %q %v", state, outcome, err)
	}
}

func TestFlashProbeFailureDoesNotClaimAStorageWrite(t *testing.T) {
	db, req := flashProbeFixture(t)
	for _, action := range []string{"accept", "issue", "finish"} {
		req.Action = action
		if action == "finish" {
			req.Error, req.Cleanup = "probe failed", true
		}
		if _, err := flashProbeJournal(t.Context(), db, req); err != nil {
			t.Fatal(err)
		}
	}
	reply := ReadReceipt(t.Context(), db, ReceiptQuery{Actor: req.Actor, TaskID: &req.TaskID})
	var d flashProbeDetails
	if reply.Status != 200 || reply.Task == nil || reply.Task.State != "failed" || string(reply.Task.Outcome) != `"not-issued"` ||
		json.Unmarshal(reply.Task.Flash, &d) != nil || d.Write != "not-started" || !d.Cleanup || d.Failure != nil {
		t.Fatalf("probe failure: %+v", reply.Task)
	}
}
