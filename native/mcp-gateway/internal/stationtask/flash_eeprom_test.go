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

func TestNativeEEPROMMaintainerReadAndRecoveryRequireTheOriginalBoardAndActor(t *testing.T) {
	db, req := flashEEPROMFixture(t)
	ctx := t.Context()
	if err := db.QueryRowContext(ctx, "SELECT serial FROM flash_targets WHERE id=?", req.TargetID).Scan(&req.Serial); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "DELETE FROM board_input_owners WHERE serial=?", req.Serial); err != nil {
		t.Fatal(err)
	}
	req.Actor, req.Action, req.EEPROMOperation = "shared-agent/"+strings.Repeat("a", 16), "accept", flashEEPROMRead
	_, err := flashEEPROMJournal(ctx, db, req)
	checkDesktopFailure(t, err, 403)
	req.Maintainer = true
	if _, err := db.ExecContext(ctx, "UPDATE flash_targets SET serial=NULL WHERE id=?", req.TargetID); err != nil {
		t.Fatal(err)
	}
	_, err = flashEEPROMJournal(ctx, db, req)
	checkDesktopFailure(t, err, 409)
	if _, err := db.ExecContext(ctx, "UPDATE flash_targets SET serial=? WHERE id=?", req.Serial, req.TargetID); err != nil {
		t.Fatal(err)
	}
	flashEEPROMCall(t, db, req, "accept")
	worker := flashPrepareRequest{Actor: req.Actor, TaskID: req.TaskID, Generation: req.Generation}
	stranger := worker
	stranger.Actor, stranger.Action = "shared-agent/"+strings.Repeat("b", 16), "issue"
	_, err = flashEEPROMJournal(ctx, db, stranger)
	checkDesktopFailure(t, err, 404)
	flashEEPROMCall(t, db, worker, "issue")
	if count, err := RecoverBoard(ctx, db); err != nil || count != 1 {
		t.Fatalf("could not recover the interrupted scoped read: %d %v", count, err)
	}
	req.Action, req.Attempt, req.Stopped, req.Reason = "recover", req.TaskID, true, "original helper stopped"
	wrong := req
	wrong.Generation = strings.Repeat("f", 24)
	_, err = flashEEPROMJournal(ctx, db, wrong)
	checkDesktopFailure(t, err, 409)
	flashEEPROMCall(t, db, req, "recover")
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

func flashEEPROMSaveFixture(t *testing.T) (*sql.Conn, flashPrepareRequest) {
	t.Helper()
	db, read := flashEEPROMFixture(t)
	if _, err := db.ExecContext(t.Context(), "CREATE TABLE sessions (serial TEXT,ended REAL)"); err != nil {
		t.Fatal(err)
	}
	flashEEPROMCall(t, db, read, "accept")
	flashEEPROMCall(t, db, read, "issue")
	read.Cleanup, read.Result = true, eepromContentsFixture()
	flashEEPROMCall(t, db, read, "finish")
	save := read
	save.TaskID, save.RequestID, save.InputDigest = strings.Repeat("d", 24), "eeprom-save-fixture", strings.Repeat("4", 64)
	save.EEPROMOperation, save.ReadID, save.Field, save.Value = flashEEPROMSave, read.TaskID, "serial", "SERIAL-CHANGED"
	save.Cleanup, save.Result = false, nil
	available := true
	save.LiveSerialAvailable = &available
	return db, save
}

func flashEEPROMSaveWorker(req flashPrepareRequest) flashPrepareRequest {
	return flashPrepareRequest{TaskID: req.TaskID, Actor: req.Actor, Generation: req.Generation,
		EEPROMOperation: req.EEPROMOperation, LiveSerialAvailable: req.LiveSerialAvailable}
}

func flashEEPROMSaveResult(serial, mac, digest, verify string) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"ok":true,"serial":%q,"mac":%q,"digest":%q,"verify_result":%q}`,
		serial, mac, digest, verify))
}

func TestNativeEEPROMSaveSealsACompatibleReadAndDispatchesOnlyOnce(t *testing.T) {
	db, save := flashEEPROMSaveFixture(t)
	ctx := t.Context()
	// Legacy receipts use the same write protection after migration.
	if _, err := db.ExecContext(ctx, "UPDATE flash_details SET document=json_remove(document,'$.native_eeprom') WHERE task_id=?",
		save.ReadID); err != nil {
		t.Fatal(err)
	}
	incorrect := save
	incorrect.Action, incorrect.Selector = "accept", `{"port_path":[1,2,3],"usb_address":9,"vendor_id":13852}`
	_, err := flashEEPROMJournal(ctx, db, incorrect)
	checkDesktopFailure(t, err, 409)
	incorrect = save
	incorrect.Action, incorrect.ReadID = "accept", strings.Repeat("1", 24)
	_, err = flashEEPROMJournal(ctx, db, incorrect)
	checkDesktopFailure(t, err, 409)
	incorrect = save
	incorrect.Action, incorrect.Value = "accept", "unknown"
	_, err = flashEEPROMJournal(ctx, db, incorrect)
	checkDesktopFailure(t, err, 400)
	flashEEPROMCall(t, db, save, "accept")
	worker := flashEEPROMSaveWorker(save)
	if _, err := db.ExecContext(ctx, `CREATE TRIGGER deny_eeprom_issue BEFORE UPDATE ON tasks
		WHEN NEW.id='`+save.TaskID+`' AND json_extract(NEW.result,'$._task_outcome')='issued'
		BEGIN SELECT RAISE(ABORT, 'fixture blocked issue'); END`); err != nil {
		t.Fatal(err)
	}
	worker.Action = "issue"
	if _, err := flashEEPROMJournal(ctx, db, worker); err == nil {
		t.Fatal("operation acknowledged an issue that did not commit")
	}
	var generation string
	if err := db.QueryRowContext(ctx, "SELECT generation FROM flash_targets WHERE id=?", save.TargetID).Scan(&generation); err != nil || generation != save.Generation {
		t.Fatalf("failed issue changed selection: %s %v", generation, err)
	}
	if _, err := db.ExecContext(ctx, "DROP TRIGGER deny_eeprom_issue"); err != nil {
		t.Fatal(err)
	}
	issued := flashEEPROMCall(t, db, worker, "issue")
	if issued.Generation == "" || issued.Generation == save.Generation || issued.ExpectedDigest != strings.Repeat("a", 64) ||
		issued.Field != save.Field || issued.Value != save.Value || issued.Changed == nil || !*issued.Changed {
		t.Fatalf("issued incorrect EEPROM write: %+v", issued)
	}
	_, err = flashEEPROMJournal(ctx, db, worker)
	checkDesktopFailure(t, err, 409)
	worker.Generation = issued.Generation
	flashEEPROMCall(t, db, worker, "check")
	if _, err := db.ExecContext(ctx, "UPDATE tasks SET cancel_requested=1 WHERE id=?", save.TaskID); err != nil {
		t.Fatal(err)
	}
	worker.Cleanup, worker.Result = true, flashEEPROMSaveResult(save.Value, "02:11:22:33:44:55", strings.Repeat("b", 64), "verified")
	flashEEPROMCall(t, db, worker, "finish")
	var state, outcome, fieldSerial, original, actual string
	var holds int
	var unbound bool
	err = db.QueryRowContext(ctx, `SELECT t.state,json_extract(t.result,'$._task_outcome'),json_extract(t.result,'$.serial'),
		r.generation,f.generation,f.serial IS NULL,(SELECT count(*) FROM flash_resource_holds WHERE task_id=t.id)
		FROM tasks t JOIN task_flash_targets r ON r.task_id=t.id JOIN flash_targets f ON f.id=r.target_id WHERE t.id=?`,
		save.TaskID).Scan(&state, &outcome, &fieldSerial, &original, &actual, &unbound, &holds)
	if err != nil || state != "completed" || outcome != "verified" || fieldSerial != save.Value || original != save.Generation ||
		actual != issued.Generation || !unbound || holds != 0 {
		t.Fatalf("incorrect write receipt: %s %s %s %s %s %t %d %v", state, outcome, fieldSerial, original, actual, unbound, holds, err)
	}
	stale := save
	stale.TaskID, stale.RequestID, stale.Generation, stale.Action = strings.Repeat("1", 24), "stale-save-fixture", issued.Generation, "accept"
	_, err = flashEEPROMJournal(ctx, db, stale)
	checkDesktopFailure(t, err, 409)
	replay := flashEEPROMCall(t, db, save, "accept")
	if replay.TaskID == nil || *replay.TaskID != save.TaskID || replay.Replayed == nil || !*replay.Replayed {
		t.Fatalf("lost original write receipt: %+v", replay)
	}
}

func TestNativeEEPROMSaveHoldsUnknownOutcomeForManualRecovery(t *testing.T) {
	for _, failure := range []string{"changed extra field", "no returned digest change", "lost reply", "restart"} {
		t.Run(failure, func(t *testing.T) {
			db, save := flashEEPROMSaveFixture(t)
			ctx := t.Context()
			flashEEPROMCall(t, db, save, "accept")
			worker := flashEEPROMSaveWorker(save)
			issued := flashEEPROMCall(t, db, worker, "issue")
			worker.Generation, worker.Cleanup = issued.Generation, true
			switch failure {
			case "changed extra field":
				worker.Result = flashEEPROMSaveResult(save.Value, "02:11:22:33:44:56", strings.Repeat("b", 64), "verified")
			case "no returned digest change":
				worker.Result = flashEEPROMSaveResult(save.Value, "02:11:22:33:44:55", strings.Repeat("a", 64), "verified")
			case "lost reply":
				worker.Error = "executor lost while programming"
			}
			if failure == "restart" {
				if count, err := RecoverBoard(ctx, db); err != nil || count != 1 {
					t.Fatalf("startup recovery: %d %v", count, err)
				}
			} else {
				flashEEPROMCall(t, db, worker, "finish")
			}
			var outcome, write, liveGeneration string
			var cleanup, recovery bool
			var count int
			err := db.QueryRowContext(ctx, `SELECT json_extract(t.result,'$._task_outcome'),json_extract(t.result,'$.write_result'),
				json_extract(t.result,'$.cleanup_confirmed'),json_extract(d.document,'$.recovery_required'),f.generation,
				(SELECT count(*) FROM flash_resource_holds WHERE task_id=t.id AND state='recovery')
				FROM tasks t JOIN flash_details d ON d.task_id=t.id JOIN task_flash_targets r ON r.task_id=t.id
				JOIN flash_targets f ON f.id=r.target_id WHERE t.id=?`,
				worker.TaskID).Scan(&outcome, &write, &cleanup, &recovery, &liveGeneration, &count)
			if err != nil || outcome != "unknown" || write != "partial-or-unknown" || count != 2 ||
				cleanup != (failure != "restart") || !recovery || liveGeneration != issued.Generation {
				t.Fatalf("unknown write: %s %s %t %t %s %d %v", outcome, write, cleanup, recovery, liveGeneration, count, err)
			}
			worker.Stopped, worker.Attempt, worker.Reason = true, save.TaskID, "confirmed original EEPROM helper stopped"
			flashEEPROMCall(t, db, worker, "recover")
			flashEEPROMCall(t, db, worker, "recover")
		})
	}
}

func TestNativeEEPROMSaveSerialReservationSpansUSBTargets(t *testing.T) {
	db, save := flashEEPROMSaveFixture(t)
	ctx := t.Context()
	other := save
	other.TargetID, other.Generation, other.TaskID = strings.Repeat("1", 24), strings.Repeat("3", 24), strings.Repeat("5", 24)
	other.RequestID, other.InputDigest, other.EEPROMOperation = "read-other-eeprom", strings.Repeat("7", 64), flashEEPROMRead
	other.Selector = `{"port_path":[9,2,3],"usb_address":7,"vendor_id":13852}`
	other.ReadID, other.Field, other.Value, other.LiveSerialAvailable = "", "", "", nil
	document := fmt.Sprintf(`{"device":%s,"endpoint":"9.2.3"}`, other.Selector)
	if _, err := db.ExecContext(ctx, "INSERT INTO flash_targets VALUES(?,NULL,?,?,1,1)", other.TargetID, other.Generation,
		document); err != nil {
		t.Fatal(err)
	}
	flashEEPROMCall(t, db, other, "accept")
	flashEEPROMCall(t, db, other, "issue")
	other.Cleanup, other.Result = true, eepromContentsFixture()
	flashEEPROMCall(t, db, other, "finish")
	other.ReadID, other.Field, other.Value, other.LiveSerialAvailable = other.TaskID, save.Field, save.Value, save.LiveSerialAvailable
	other.RequestID, other.InputDigest, other.TaskID = "parallel-eeprom-save", strings.Repeat("6", 64), strings.Repeat("8", 24)
	other.Cleanup, other.Result, other.EEPROMOperation, other.Action = false, nil, flashEEPROMSave, "accept"
	missingLiveProof := save
	missingLiveProof.LiveSerialAvailable, missingLiveProof.Action = nil, "accept"
	_, err := flashEEPROMJournal(ctx, db, missingLiveProof)
	checkDesktopFailure(t, err, 409)
	flashEEPROMCall(t, db, save, "accept")
	_, err = flashEEPROMJournal(ctx, db, other)
	checkDesktopFailure(t, err, 409)
	worker := flashEEPROMSaveWorker(save)
	blocked := worker
	canWrite := false
	blocked.LiveSerialAvailable, blocked.Action = &canWrite, "issue"
	_, err = flashEEPROMJournal(ctx, db, blocked)
	checkDesktopFailure(t, err, 409)
	issued := flashEEPROMCall(t, db, worker, "issue")
	worker.Generation = issued.Generation
	_, err = flashEEPROMJournal(ctx, db, other)
	checkDesktopFailure(t, err, 409)
	worker.Cleanup, worker.Result = true, flashEEPROMSaveResult(save.Value, "02:11:22:33:44:55", strings.Repeat("b", 64), "verified")
	flashEEPROMCall(t, db, worker, "finish")
	_, err = flashEEPROMJournal(ctx, db, other)
	checkDesktopFailure(t, err, 409)
	if _, err := db.ExecContext(ctx, "UPDATE flash_targets SET present=0 WHERE id=?", save.TargetID); err != nil {
		t.Fatal(err)
	}
	flashEEPROMCall(t, db, other, "accept")
}

func TestK3EEPROMRelocationKeepsBothEndpointsUntilTerminal(t *testing.T) {
	for _, scenario := range []string{"completed", "cancelled", "restart", "busy", "wrong-descriptor", "usb2"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			db, req := flashEEPROMFixture(t)
			if _, err := db.ExecContext(ctx, "UPDATE flash_targets SET serial=NULL WHERE id=?", req.TargetID); err != nil {
				t.Fatal(err)
			}
			flashEEPROMCall(t, db, req, "accept")
			flashEEPROMCall(t, db, req, "issue")
			req.Observation = json.RawMessage(fmt.Sprintf(`{"device":%s,"mode":"bootrom","supported":true,"preparable":true,
                "profile":{"id":"auto-spacemit-gpt-v1","chip_family":"k3","bootrom_identity":{"version-IC":"K3"}}}`, req.Selector))
			flashEEPROMCall(t, db, req, "bootrom")
			speed, serial := 4, "serial-duplicated"
			if scenario == "wrong-descriptor" {
				serial = "other-board"
			}
			if scenario == "usb2" {
				speed = 3
			}
			req.Action = "handoff"
			req.Selector = fmt.Sprintf(`{"port_path":[2,8],"usb_address":8,"usb_serial":%q,"vendor_id":13852}`, serial)
			req.Result = json.RawMessage(fmt.Sprintf(`{"prepared":true,"final_checked":true,"final_device":%s,"usb_link_speed":%d,
                "final_identity":{"version-IC":"K3","version-bootloader":"U-Boot 2022.10-seriald-ram",
                "serialno":"SERIAL-DUPLICATED","eeprom-serial":"SERIAL-DUPLICATED"},"write_result":"not-started"}`, req.Selector, speed))
			// A concurrent refresh may already have seen the loader.
			if _, err := commitFlashSnapshot(ctx, db, []flashObservation{{Selector: req.Selector, Mode: "loader"}}); err != nil {
				t.Fatal(err)
			}
			if scenario == "busy" {
				other := strings.Repeat("9", 24)
				if _, err := db.ExecContext(ctx, "INSERT INTO tasks(id,kind,state) VALUES(?,'flash','running')", other); err != nil {
					t.Fatal(err)
				}
				if _, err := db.ExecContext(ctx, "INSERT INTO flash_resource_holds VALUES('flash-usb:local:2.8',?,'active',1)", other); err != nil {
					t.Fatal(err)
				}
			}
			checkHolds := func(want int) {
				t.Helper()
				var n int
				if err := db.QueryRowContext(ctx, "SELECT count(*) FROM flash_resource_holds WHERE task_id=?", req.TaskID).Scan(&n); err != nil || n != want {
					t.Fatalf("holds=%d want %d: %v", n, want, err)
				}
			}
			ready, err := flashEEPROMJournal(ctx, db, req)
			if scenario == "busy" || scenario == "wrong-descriptor" || scenario == "usb2" {
				status := 409
				if scenario == "busy" {
					status = 423
				}
				checkDesktopFailure(t, err, status)
				checkHolds(2)
				return
			}
			if err != nil || ready.Generation == req.Generation {
				t.Fatalf("handoff: %+v %v", ready, err)
			}
			checkHolds(3)
			var observedSpeed int
			if err := db.QueryRowContext(ctx, "SELECT json_extract(document,'$.usb_link_speed') FROM flash_targets WHERE id=?", req.TargetID).Scan(&observedSpeed); err != nil || observedSpeed != 4 {
				t.Fatalf("negotiated speed %d: %v", observedSpeed, err)
			}
			req.Generation = ready.Generation
			flashEEPROMCall(t, db, req, "check")
			if scenario == "restart" {
				if count, err := RecoverBoard(ctx, db); err != nil || count != 1 {
					t.Fatalf("recovery %d %v", count, err)
				}
				checkHolds(3)
				req.Attempt, req.Stopped, req.Reason = req.TaskID, true, "original helper stopped"
				flashEEPROMCall(t, db, req, "recover")
			} else {
				req.Cleanup, req.Cancelled, req.Result = true, scenario == "cancelled", eepromContentsFixture()
				flashEEPROMCall(t, db, req, "finish")
			}
			checkHolds(0)
		})
	}
}

func TestUnboundUSBReadIsLocalAndRechecksAttachment(t *testing.T) {
	ctx := t.Context()
	db, r := flashEEPROMFixture(t)
	r.Actor, r.Action, r.EEPROMOperation = "shared-agent/0123456789abcdef", "accept", flashEEPROMRead
	r.Maintainer = true
	if err := json.Unmarshal([]byte(`{"UnboundRead":true,"unbound_read":true}`), &r); err != nil || r.UnboundRead {
		t.Fatalf("read permission on wire: %v", err)
	}
	_, err := flashEEPROMJournal(ctx, db, r)
	checkDesktopFailure(t, err, 403)
	r.UnboundRead = true
	// An identification committed against this generation before reservation.
	_, err = flashEEPROMJournal(ctx, db, r)
	checkDesktopFailure(t, err, 409)
	if _, err = db.ExecContext(ctx, "UPDATE flash_targets SET serial=NULL WHERE id=?", r.TargetID); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		change func(*flashPrepareRequest)
		status int
	}{
		{func(q *flashPrepareRequest) { q.Maintainer = false }, 403},
		{func(q *flashPrepareRequest) { q.EEPROMOperation = flashEEPROMSave }, 400},
		{func(q *flashPrepareRequest) { q.Actor = "web" }, 400},
		{func(q *flashPrepareRequest) { q.Serial = "BOARD-1" }, 400},
		{func(q *flashPrepareRequest) { q.ParentTaskID = strings.Repeat("a", 24) }, 400},
		{func(q *flashPrepareRequest) { q.Action = "recover" }, 400},
	} {
		bad := r
		tc.change(&bad)
		_, err = flashEEPROMJournal(ctx, db, bad)
		checkDesktopFailure(t, err, tc.status)
	}
	flashEEPROMCall(t, db, r, "accept")
	worker := flashPrepareRequest{Actor: r.Actor, TaskID: r.TaskID, Generation: r.Generation, EEPROMOperation: flashEEPROMRead}
	flashEEPROMCall(t, db, worker, "issue")
	flashEEPROMCall(t, db, worker, "check")
}

func TestUnboundUSBProbeDoesNotAuthorizeSequencesOrRecovery(t *testing.T) {
	ctx := t.Context()
	db, r := flashProbeFixture(t)
	r.Actor, r.Serial = "shared-agent/0123456789abcdef", ""
	proof := r.Proof
	r.Proof = nil
	if err := json.Unmarshal([]byte(`{"UnboundRead":true,"unbound_read":true}`), &r); err != nil || r.UnboundRead {
		t.Fatalf("probe permission on wire: %v", err)
	}
	_, err := flashProbeJournal(ctx, db, r)
	checkDesktopFailure(t, err, 403)
	r.UnboundRead = true
	for _, change := range []func(*flashProbeRequest){
		func(q *flashProbeRequest) { q.Action = "recover" },
		func(q *flashProbeRequest) { q.Actor = "unexpected" },
		func(q *flashProbeRequest) { q.Proof = proof },
		func(q *flashProbeRequest) { q.Sequence = &flashSequence{} },
	} {
		bad := r
		change(&bad)
		_, err = flashProbeJournal(ctx, db, bad)
		checkDesktopFailure(t, err, 403)
	}
}
