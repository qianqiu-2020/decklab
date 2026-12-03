//go:build decklab_registry_slice

package stationtask

import (
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
)

func flashPrepareFixture(t *testing.T) (*sql.Conn, flashPrepareRequest) {
	t.Helper()
	db, probe := flashProbeFixture(t)
	ctx := t.Context()
	if _, err := db.ExecContext(ctx, `UPDATE flash_targets SET document=json_set(document,'$.supported',json('true'),
		'$.profile',json('{"id":"auto-spacemit-gpt-v1","chip_family":"k3"}')) WHERE id=?`, probe.TargetID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `CREATE TABLE flash_events(task_id REFERENCES tasks(id),cursor INTEGER,document TEXT,
		PRIMARY KEY(task_id,cursor))`); err != nil {
		t.Fatal(err)
	}
	return db, flashPrepareRequest{Action: "accept", TaskID: probe.TaskID, Actor: probe.Actor,
		ClientID: probe.ClientID, Serial: probe.Serial, TargetID: probe.TargetID, Generation: probe.Generation,
		Proof: probe.Proof, RequestID: "inventory-request", InputDigest: strings.Repeat("d", 64)}
}

func TestFlashPrepareReenumerationKeepsOriginalAndFinalReservations(t *testing.T) {
	ctx := t.Context()
	db, req := flashPrepareFixture(t)
	displaced, oldTask, original := strings.Repeat("e", 24), strings.Repeat("f", 24), req.Generation
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO flash_targets VALUES(?,NULL,?,'{"device":{"port_path":[2,8],"usb_address":4},"endpoint":"2.8"}',1,0)`,
			[]any{displaced, original}},
		{`INSERT INTO tasks(id,kind,state) VALUES(?,'flash','completed')`, []any{oldTask}},
		{`INSERT INTO task_flash_targets VALUES(?,?,?)`, []any{oldTask, displaced, original}},
	} {
		if _, err := db.ExecContext(ctx, statement.sql, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
	receipt, err := flashPrepareJournal(ctx, db, req)
	if err != nil || receipt.Replayed == nil || *receipt.Replayed || receipt.TaskID == nil || *receipt.TaskID != req.TaskID {
		t.Fatalf("cannot accept original inspection: %+v, %v", receipt, err)
	}
	replay := req
	replay.TaskID = strings.Repeat("9", 24)
	receipt, err = flashPrepareJournal(ctx, db, replay)
	if err != nil || receipt.Replayed == nil || !*receipt.Replayed || receipt.TaskID == nil || *receipt.TaskID != req.TaskID {
		t.Fatalf("original request not replayed: %+v, %v", receipt, err)
	}
	replay.InputDigest = strings.Repeat("a", 64)
	_, err = flashPrepareJournal(ctx, db, replay)
	checkDesktopFailure(t, err, 409)
	req.Action = "issue"
	if _, err := flashPrepareJournal(ctx, db, req); err != nil {
		t.Fatal(err)
	}
	req.Action, req.Selector = "handoff", `{"port_path":[2,8],"usb_address":5}`
	receipt, err = flashPrepareJournal(ctx, db, req)
	if err != nil || receipt.Generation == original || !taskReceiptID.MatchString(receipt.Generation) {
		t.Fatalf("wrong handoff: %+v, %v", receipt, err)
	}
	var superseded, originalGeneration string
	if err := db.QueryRowContext(ctx, `SELECT json_extract(f.document,'$.superseded_by'),x.generation FROM flash_targets f
		JOIN task_flash_targets x ON x.target_id=f.id WHERE f.id=? AND x.task_id=?`, displaced, oldTask).
		Scan(&superseded, &originalGeneration); err != nil || superseded != req.TargetID || originalGeneration != original {
		t.Fatalf("history did not survive handoff: %s, %s, %v", superseded, originalGeneration, err)
	}
	req.Action, req.Generation = "check", receipt.Generation
	if _, err := flashPrepareJournal(ctx, db, req); err != nil {
		t.Fatal(err)
	}
	var active int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM flash_resource_holds WHERE task_id=? AND state='active'`,
		req.TaskID).Scan(&active); err != nil || active != 4 {
		t.Fatalf("incomplete prepared reservation: %d, %v", active, err)
	}
	if count, err := RecoverBoard(ctx, db); err != nil || count != 1 {
		t.Fatalf("startup lost preparation: %d, %v", count, err)
	}
	var remaining int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM flash_resource_holds WHERE task_id=? AND state='recovery'
		AND resource IN ('flash-usb:local:1.2.3','flash-usb:local:2.8')`, req.TaskID).Scan(&remaining); err != nil || remaining != 2 {
		t.Fatalf("interrupted handoff lost a USB reservation: %d, %v", remaining, err)
	}
	req.Action, req.Attempt, req.Stopped, req.Reason = "recover", req.TaskID, true, "observed both endpoints idle"
	if _, err := flashPrepareJournal(ctx, db, req); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM flash_resource_holds WHERE task_id=?", req.TaskID).
		Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("recovery did not release the original exact holds: %d, %v", remaining, err)
	}
}

func TestFlashPrepareAbortsLiveDisplacementWithoutChangingTask(t *testing.T) {
	ctx := t.Context()
	db, req := flashPrepareFixture(t)
	if _, err := flashPrepareJournal(ctx, db, req); err != nil {
		t.Fatal(err)
	}
	req.Action = "issue"
	if _, err := flashPrepareJournal(ctx, db, req); err != nil {
		t.Fatal(err)
	}
	newcomer := strings.Repeat("b", 23) + "c"
	if _, err := db.ExecContext(ctx, `INSERT INTO flash_targets VALUES(?,NULL,?,
		'{"device":{"port_path":[2,8],"usb_address":6},"endpoint":"2.8"}',?,1)`, newcomer, req.Generation,
		desktopJournalTime()+1); err != nil {
		t.Fatal(err)
	}
	req.Action, req.Selector = "handoff", `{"port_path":[2,8],"usb_address":5}`
	_, err := flashPrepareJournal(ctx, db, req)
	checkDesktopFailure(t, err, 409)
	var present bool
	if err := db.QueryRowContext(ctx, "SELECT present FROM flash_targets WHERE id=?", newcomer).
		Scan(&present); err != nil || !present {
		t.Fatalf("rejected handoff changed the live target: %t %v", present, err)
	}
	req.Action, req.Cleanup, req.Inventory = "finish", true,
		json.RawMessage(`{"read_only":true,"full_backup":false,"boot_priority_editable":true}`)
	_, err = flashPrepareJournal(ctx, db, req)
	checkDesktopFailure(t, err, 400)
	var state string
	if err := db.QueryRowContext(ctx, "SELECT state FROM tasks WHERE id=?", req.TaskID).
		Scan(&state); err != nil || state != "running" {
		t.Fatalf("non-read-only receipt was accepted: %s %v", state, err)
	}
}
