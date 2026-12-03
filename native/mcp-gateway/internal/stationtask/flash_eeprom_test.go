//go:build decklab_registry_slice

package stationtask

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func flashEEPROMFixture(t *testing.T) (*sql.Conn, flashPrepareRequest) {
	t.Helper()
	db, probe := flashProbeFixture(t)
	request := flashPrepareRequest{
		Actor: "web", ClientID: "fixture", TaskID: probe.TaskID, TargetID: probe.TargetID, Generation: probe.Generation,
		RequestID: "eeprom-read-fixture", InputDigest: strings.Repeat("e", 64),
		Selector: `{"port_path":[1,2,3],"usb_address":7,"vendor_id":13852}`,
	}
	if _, err := db.ExecContext(t.Context(), "UPDATE flash_targets SET document=json_set(document,'$.device',json(?)) WHERE id=?",
		request.Selector, request.TargetID); err != nil {
		t.Fatal(err)
	}
	return db, request
}

func flashEEPROMCall(t *testing.T, db *sql.Conn, req flashPrepareRequest, action string) flashPrepareReply {
	t.Helper()
	req.Action = action
	reply, err := flashEEPROMJournal(t.Context(), db, req)
	if err != nil {
		t.Fatalf("%s: %v", action, err)
	}
	return reply
}

func eepromContentsFixture() json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"ok":true,"serial":"SERIAL-DUPLICATED","mac":"02:11:22:33:44:55","digest":%q}`, strings.Repeat("a", 64)))
}

func TestNativeEEPROMReadUsesOnlyPhysicalUSBAndOriginalRequest(t *testing.T) {
	db, req := flashEEPROMFixture(t)
	ctx := t.Context()
	if _, err := db.ExecContext(ctx, `INSERT INTO identity_conflicts(serial)
		SELECT serial FROM flash_targets WHERE id=?`, req.TargetID); err != nil {
		t.Fatal(err)
	}
	req.Actor, req.Action = "mcp", "accept"
	_, err := flashEEPROMJournal(ctx, db, req)
	checkDesktopFailure(t, err, 403)
	req.Actor = "web"
	if got := flashEEPROMCall(t, db, req, "accept"); got.TaskID == nil || *got.TaskID != req.TaskID || *got.Replayed {
		t.Fatal(got)
	}
	var boardHolds, holds, targets int
	if err := db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM task_board_targets WHERE task_id=?),
		(SELECT count(*) FROM flash_resource_holds WHERE task_id=?),
		(SELECT count(*) FROM task_flash_targets WHERE task_id=? AND generation=?)`,
		req.TaskID, req.TaskID, req.TaskID, req.Generation).Scan(&boardHolds, &holds, &targets); err != nil || boardHolds != 0 || holds != 2 || targets != 1 {
		t.Fatalf("unexpected reservations: %d %d %d %v", boardHolds, holds, targets, err)
	}
	conflict := req
	conflict.Action, conflict.InputDigest = "match", strings.Repeat("9", 64)
	_, err = flashEEPROMJournal(ctx, db, conflict)
	checkDesktopFailure(t, err, 409)
	conflict.TaskID, conflict.RequestID, conflict.Action = strings.Repeat("9", 24), "another-read", "accept"
	_, err = flashEEPROMJournal(ctx, db, conflict)
	checkDesktopFailure(t, err, 423)
	req.Action, req.Cleanup, req.Result = "finish", true, eepromContentsFixture()
	_, err = flashEEPROMJournal(ctx, db, req)
	checkDesktopFailure(t, err, 409)
	flashEEPROMCall(t, db, req, "issue")
	flashEEPROMCall(t, db, req, "check")
	flashEEPROMCall(t, db, req, "finish")
	conflict.RequestID, conflict.InputDigest, conflict.Generation = req.RequestID, req.InputDigest, strings.Repeat("4", 24)
	replayed := flashEEPROMCall(t, db, conflict, "accept")
	if replayed.TaskID == nil || *replayed.TaskID != req.TaskID || !*replayed.Replayed {
		t.Fatal(replayed)
	}
	var state, outcome, generation string
	var madeIdentity bool
	err = db.QueryRowContext(ctx, `SELECT state,json_extract(result,'$._task_outcome'),json_extract(result,'$.target_generation'),
		EXISTS(SELECT 1 FROM boards WHERE serial='SERIAL-DUPLICATED') FROM tasks WHERE id=?`, req.TaskID).
		Scan(&state, &outcome, &generation, &madeIdentity)
	if err != nil || state != "completed" || outcome != "observed" || generation != req.Generation || madeIdentity {
		t.Fatalf("wrong read receipt: %s %s %s %t %v", state, outcome, generation, madeIdentity, err)
	}
}

func TestNativeEEPROMReadHandoffKeepsOriginalPortWithoutPublishingIdentity(t *testing.T) {
	db, req := flashEEPROMFixture(t)
	ctx := t.Context()
	if _, err := db.ExecContext(ctx, "UPDATE flash_targets SET serial=NULL WHERE id=?", req.TargetID); err != nil {
		t.Fatal(err)
	}
	flashEEPROMCall(t, db, req, "accept")
	flashEEPROMCall(t, db, req, "issue")
	req.Observation = json.RawMessage(fmt.Sprintf(`{"device":%s,"mode":"bootrom","supported":true,"preparable":true,
		"profile":{"id":"auto-spacemit-gpt-v1","chip_family":"k1","bootrom_identity":{"version-IC":"K1","version-brom":"1"}}}`, req.Selector))
	flashEEPROMCall(t, db, req, "bootrom")
	req.Workspace = t.TempDir()
	flashEEPROMCall(t, db, req, "workspace")
	req.Action = "handoff"
	req.Selector = `{"port_path":[2,2,3],"usb_address":8,"vendor_id":13852}`
	_, err := flashEEPROMJournal(ctx, db, req)
	checkDesktopFailure(t, err, 409)
	req.Selector = `{"port_path":[1,2,3],"usb_address":8,"vendor_id":13852}`
	req.Result = json.RawMessage(fmt.Sprintf(`{"prepared":true,"final_checked":true,"final_device":%s,
		"final_identity":{"version-IC":"spacemit,k1-x","version-bootloader":"U-Boot 2022.10-decklab-k1-nor"},
		"write_result":"not-started"}`, req.Selector))
	if _, err := commitFlashSnapshot(ctx, db, []flashObservation{{Selector: req.Selector, Mode: "loader"}}); err != nil {
		t.Fatal(err)
	}
	flashEEPROMCall(t, db, req, "checkpoint")
	ready := flashEEPROMCall(t, db, req, "handoff")
	if ready.Generation == "" || ready.Generation == req.Generation {
		t.Fatalf("missing new generation: %+v", ready)
	}
	req.Action = "check"
	_, err = flashEEPROMJournal(ctx, db, req)
	checkDesktopFailure(t, err, 409)
	req.Generation = ready.Generation
	flashEEPROMCall(t, db, req, "check")
	req.Cleanup, req.Result = true, eepromContentsFixture()
	flashEEPROMCall(t, db, req, "finish")
	var stillUnbound, didNotPublish bool
	var reservedGeneration, resultGeneration string
	err = db.QueryRowContext(ctx, `SELECT f.serial IS NULL,
		json_extract(f.document,'$.supported')=0 AND json_extract(f.document,'$.identity') IS NULL,
		r.generation,json_extract(t.result,'$.target_generation') FROM flash_targets f
		JOIN task_flash_targets r ON r.target_id=f.id JOIN tasks t ON t.id=r.task_id WHERE t.id=?`, req.TaskID).
		Scan(&stillUnbound, &didNotPublish, &reservedGeneration, &resultGeneration)
	if err != nil || !stillUnbound || !didNotPublish || reservedGeneration == resultGeneration || resultGeneration != ready.Generation {
		t.Fatalf("handoff over-published: %t %t %q %q %v", stillUnbound, didNotPublish, reservedGeneration, resultGeneration, err)
	}
}

func TestNativeEEPROMReadRestartKeepsOnlyIssuedUSBReservations(t *testing.T) {
	for _, issue := range []bool{false, true} {
		t.Run(fmt.Sprintf("issued=%t", issue), func(t *testing.T) {
			db, req := flashEEPROMFixture(t)
			ctx := t.Context()
			flashEEPROMCall(t, db, req, "accept")
			expected, outcome := 0, "not-issued"
			if issue {
				flashEEPROMCall(t, db, req, "issue")
				expected, outcome = 2, "unknown"
			}
			if count, err := RecoverBoard(ctx, db); err != nil || count != 1 {
				t.Fatalf("startup recovery: %d %v", count, err)
			}
			var count int
			var state, savedOutcome string
			err := db.QueryRowContext(ctx, `SELECT state,json_extract(result,'$._task_outcome'),
				(SELECT count(*) FROM flash_resource_holds WHERE task_id=? AND state='recovery') FROM tasks WHERE id=?`,
				req.TaskID, req.TaskID).Scan(&state, &savedOutcome, &count)
			if err != nil || state != "interrupted" || savedOutcome != outcome || count != expected {
				t.Fatalf("restart lost reservation/receipt: %d %s %s %v", count, state, savedOutcome, err)
			}
			if issue {
				req.Attempt, req.Stopped, req.Reason = req.TaskID, true, "original helper stopped"
				flashEEPROMCall(t, db, req, "recover")
				flashEEPROMCall(t, db, req, "recover")
			}
		})
	}
}
