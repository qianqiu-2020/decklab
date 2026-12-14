//go:build decklab_registry_slice

package stationtask

import (
	"database/sql"
	"encoding/json"
	"fmt"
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

func bootROMInventoryFixture(t *testing.T) (*sql.Conn, flashPrepareRequest) {
	t.Helper()
	db, req := flashPrepareFixture(t)
	if _, err := db.ExecContext(t.Context(), `UPDATE flash_targets SET document=json_set(document,
		'$.mode','bootrom','$.preparable',json('true'),'$.profile.bootrom_identity',json('{"version-brom":"fixture"}')) WHERE id=?`, req.TargetID); err != nil {
		t.Fatal(err)
	}
	return db, req
}

func inventoryLoaderObservation(req flashPrepareRequest) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"device":%s,"mode":"loader","supported":true,"reason":"","usb_link_speed":3,
		"profile":{"id":"auto-spacemit-gpt-v1","chip_family":"k3","ram_loader_protocol":"spacemit-ram-v1"},
		"identity":{"serialno":%q,"eeprom-serial":%q}}`, req.Selector, req.Serial, req.Serial))
}

func TestFlashPreparePublishesOnlyTheVerifiedInventoryAttachment(t *testing.T) {
	for _, scenario := range []string{"verified", "missing", "wrong-board", "wrong-protocol", "wrong-address", "replaced", "cancelled", "rollback"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			db, req := bootROMInventoryFixture(t)
			original := req.Generation
			flashPriorityCall(t, db, req, "accept")
			flashPriorityCall(t, db, req, "issue")
			req.Selector = `{"port_path":[1,2,3],"usb_address":8}`
			// A refresh can see the new address on this socket before handoff.
			if _, err := commitFlashSnapshot(ctx, db, []flashObservation{{Selector: req.Selector, Mode: "loader"}}); err != nil {
				t.Fatal(err)
			}
			req.Generation = flashPriorityCall(t, db, req, "handoff").Generation
			if req.Generation == "" || req.Generation == original {
				t.Fatal("missing new loader generation")
			}
			check := func(state string, ready bool, holds int) {
				t.Helper()
				var actual, anchor string
				var supported, inventory bool
				var held int
				err := db.QueryRowContext(ctx, `SELECT t.state,x.generation,json_extract(f.document,'$.supported'),
					json_extract(t.result,'$.storage_inventory') IS NOT NULL,
					(SELECT count(*) FROM flash_resource_holds WHERE task_id=t.id)
					FROM tasks t JOIN task_flash_targets x ON x.task_id=t.id JOIN flash_targets f ON f.id=x.target_id
					WHERE t.id=?`, req.TaskID).Scan(&actual, &anchor, &supported, &inventory, &held)
				if err != nil || actual != state || anchor != original || supported != ready || inventory != ready || held != holds {
					t.Fatalf("state=%s original=%s supported=%t inventory=%t holds=%d err=%v", actual, anchor, supported, inventory, held, err)
				}
			}
			check("running", false, 3)
			req.Action, req.Cleanup = "finish", true
			req.Inventory = json.RawMessage(`{"read_only":true,"full_backup":false}`)
			req.Observation = inventoryLoaderObservation(req)
			switch scenario {
			case "missing":
				req.Observation = nil
			case "wrong-board":
				req.Observation = json.RawMessage(strings.Replace(string(req.Observation), req.Serial, "OTHER", 1))
			case "wrong-protocol":
				req.Observation = json.RawMessage(strings.Replace(string(req.Observation), k3ReadyRamProtocol, "stock", 1))
			case "wrong-address":
				req.Observation = json.RawMessage(strings.Replace(string(req.Observation), `"usb_address":8`, `"usb_address":9`, 1))
			case "replaced":
				if _, err := commitFlashSnapshot(ctx, db, []flashObservation{{Selector: `{"port_path":[1,2,3],"usb_address":9}`, Mode: "loader"}}); err != nil {
					t.Fatal(err)
				}
			case "cancelled":
				if _, err := db.ExecContext(ctx, "UPDATE tasks SET cancel_requested=1 WHERE id=?", req.TaskID); err != nil {
					t.Fatal(err)
				}
			case "rollback":
				if _, err := db.ExecContext(ctx, `CREATE TRIGGER reject_inventory BEFORE UPDATE OF state ON tasks
					WHEN NEW.state='completed' BEGIN SELECT RAISE(ABORT,'fixture rejected completion'); END`); err != nil {
					t.Fatal(err)
				}
				if _, err := flashPrepareJournal(ctx, db, req); err == nil {
					t.Fatal("completion escaped the failed transaction")
				}
				check("running", false, 3)
				return
			}
			flashPriorityCall(t, db, req, "finish")
			switch scenario {
			case "verified":
				check("completed", true, 0)
			case "cancelled":
				check("cancelled", false, 0)
			default:
				check("failed", false, 0)
			}
		})
	}
}

func TestFlashPrepareReenumerationKeepsOriginalAndFinalReservations(t *testing.T) {
	ctx := t.Context()
	db, req := bootROMInventoryFixture(t)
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
	db, req := bootROMInventoryFixture(t)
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
