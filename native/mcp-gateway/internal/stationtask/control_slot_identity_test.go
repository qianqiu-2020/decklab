//go:build decklab_registry_slice

package stationtask

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestSlotEEPROMProofAndBoardBindingCommitTogether(t *testing.T) {
	t.Run("home assistant", func(t *testing.T) { checkSlotEEPROMProof(t, false) })
	t.Run("serial ESPHome", func(t *testing.T) { checkSlotEEPROMProof(t, true) })
}

func checkSlotEEPROMProof(t *testing.T, serialController bool) {
	conn, reader := flashEEPROMFixture(t)
	ctx := t.Context()
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := conn.ExecContext(ctx, statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, statement := range []string{
		"ALTER TABLE boards ADD COLUMN label TEXT",
		"ALTER TABLE boards ADD COLUMN info TEXT",
		"ALTER TABLE boards ADD COLUMN first_seen REAL",
		"ALTER TABLE boards ADD COLUMN last_seen REAL",
		"ALTER TABLE boards ADD COLUMN last_path TEXT",
		"ALTER TABLE boards ADD COLUMN last_dev TEXT",
		"ALTER TABLE connection_identities ADD COLUMN identified REAL",
		"CREATE TABLE attachment_labels(port TEXT PRIMARY KEY,label TEXT)",
		"CREATE TABLE transfer_artifacts(id TEXT PRIMARY KEY,serial,task_id)",
		"UPDATE flash_targets SET serial=NULL,present=0",
	} {
		exec(statement)
	}
	connection := strings.Repeat("3", 24)
	req := boardAdmission{desktopAdmission: desktopAdmission{Actor: "web", ClientID: reader.ClientID,
		ConnectionID: connection, RequestID: "fixture-slot-parent", InputDigest: strings.Repeat("d", 64), Limit: 3},
		Kind: controlDownloadKind, SlotControl: &slotControlAdmission{SlotDigest: strings.Repeat("6", 64),
			Controller: "Fixture", SlotNumber: 2}}
	transitions := [][3]string{
		{"update", pendingSlotPrepared, ""}, {"issue", "", ""}, {"update", pendingSlotAcknowledged, "acknowledged"},
	}
	if serialController {
		req.SlotControl.Provider = "esphome-board"
		transitions = [][3]string{
			{"update", `{"control":{"provider":"esphome-board","observation":"not-checked","controller":"Fixture","slot":2}}`, ""},
			{"update", `{"control":{"provider":"esphome-board","observation":"not-checked","controller":"Fixture","slot":2,"transport":"serial"}}`, ""},
			{"issue", "", ""},
			{"update", `{"control":{"provider":"esphome-board","observation":"not-checked","controller":"Fixture","slot":2,"transport":"serial","serial_written":true},"control_result":"written"}`, ""},
			{"update", `{"control":{"provider":"esphome-board","observation":"not-checked","controller":"Fixture","slot":2,"transport":"serial","serial_written":true,"acknowledged":true},"control_result":"acknowledged"}`, "acknowledged"},
		}
	}
	parent := claimBoardJournalTask(t, conn, req)
	if serialController {
		_, err := pendingSlotTransition(t, conn, parent, "update", pendingSlotPrepared, "")
		checkDesktopFailure(t, err, 400)
	}
	for _, transition := range transitions {
		if serialController && transition[0] == "issue" {
			progress := json.RawMessage(`{"phase":"sending-board-control","done":0,"total":0,
				"stages":[{"phase":"sending-board-control","at_ms":1,"endpoint":"ttyACM0:slot-2"}]}`)
			change := boardTransition{Control: true, Progress: progress,
				desktopTransition: desktopTransition{TaskID: parent, Event: "update"}}
			bad := change
			bad.Progress = json.RawMessage(strings.ReplaceAll(string(progress), "ttyACM0:slot-2", "/unexpected/path"))
			_, err := changeBoard(ctx, conn, bad)
			checkDesktopFailure(t, err, 400)
			if changed, err := changeBoard(ctx, conn, change); err != nil || !changed {
				t.Fatalf("could not record serial controller endpoint before issue: %t %v", changed, err)
			}
		}
		if changed, err := pendingSlotTransition(t, conn, parent, transition[0], transition[1], transition[2]); err != nil || !changed {
			t.Fatalf("pending control stage %s: %t %v", transition[0], changed, err)
		}
	}
	// The collector records the wiring diagnosis on the running task with an
	// ordinary update; bind-slot-control must keep it in the final receipt.
	acknowledged := pendingSlotAcknowledged
	if serialController {
		acknowledged = transitions[len(transitions)-1][1]
	}
	diagnosis := string(mustJSON(t, identityDiagnosis(t)))
	withDiagnosis := acknowledged[:len(acknowledged)-1] + `,"diagnosis":` + diagnosis + "}"
	tooLarge := acknowledged[:len(acknowledged)-1] + `,"diagnosis":` +
		strings.Replace(diagnosis, `"uart_port":"/dev/ttyUSB0"`, `"uart_port":"`+strings.Repeat("u", 4096)+`"`, 1) + "}"
	_, err := pendingSlotTransition(t, conn, parent, "update", tooLarge, "")
	checkDesktopFailure(t, err, 400)
	if changed, err := pendingSlotTransition(t, conn, parent, "update", withDiagnosis, ""); err != nil || !changed {
		t.Fatalf("running slot task rejected its diagnosis: %t %v", changed, err)
	}
	reader.ParentTaskID, reader.RequestID = parent, "identify-usb-"+parent
	reader.Action = "accept"
	_, err = flashEEPROMJournal(ctx, conn, reader)
	checkDesktopFailure(t, err, 409) // A target missing at admission is not evidence.
	exec("UPDATE flash_targets SET seen=?,present=1", desktopJournalTime())
	flashEEPROMCall(t, conn, reader, "accept")
	reader.ParentTaskID = ""
	flashEEPROMCall(t, conn, reader, "issue")
	reader.Cleanup, reader.Result, reader.Action = true, eepromContentsFixture(), "finish"
	reader.Observation = json.RawMessage(fmt.Sprintf(`{"connection_id":%q,"serial":"SERIAL-DUPLICATED","device":%s}`,
		strings.Repeat("8", 24), reader.Selector))
	_, err = flashEEPROMJournal(ctx, conn, reader)
	checkDesktopFailure(t, err, 409)
	reader.Observation = json.RawMessage(fmt.Sprintf(`{"connection_id":%q,"serial":"SERIAL-DUPLICATED","device":%s}`,
		connection, reader.Selector))
	flashEEPROMCall(t, conn, reader, "finish")

	binding := boardIdentityRequest{Action: "bind-slot-control", Serial: "SERIAL-DUPLICATED", Path: "uart-fixture",
		Device: "/fixture/uart", ConnectionID: &connection, SlotTaskID: parent,
		Info: json.RawMessage(`{"serial":"SERIAL-DUPLICATED","serial_source":"usb-link","identity_status":"confirmed"}`)}
	exec("UPDATE flash_targets SET generation=?", strings.Repeat("9", 24))
	_, err = mutateBoardIdentity(ctx, conn, binding)
	checkDesktopFailure(t, err, 409)
	exec("UPDATE flash_targets SET generation=?", reader.Generation)
	exec(`CREATE TRIGGER fail_slot_audit BEFORE INSERT ON events
		WHEN NEW.action='identified-usb-link' BEGIN SELECT RAISE(ABORT,'fixture rollback'); END`)
	if _, err := mutateBoardIdentity(ctx, conn, binding); err == nil {
		t.Fatal("binding unexpectedly committed despite failing the identification event")
	}
	var boardCreated, usbAssigned bool
	var state string
	var holds int
	err = conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM boards WHERE serial='SERIAL-DUPLICATED'),
		EXISTS(SELECT 1 FROM flash_targets WHERE serial='SERIAL-DUPLICATED'),
		(SELECT state FROM tasks WHERE id=?),
		(SELECT count(*) FROM flash_resource_holds WHERE task_id=? AND resource NOT LIKE 'usb-enum:%')`, parent, parent).
		Scan(&boardCreated, &usbAssigned, &state, &holds)
	if err != nil || boardCreated || usbAssigned || state != "running" || holds != 4 {
		t.Fatalf("partial binding survived a failed journal write: %t %t %s %d %v", boardCreated, usbAssigned, state, holds, err)
	}
	exec("DROP TRIGGER fail_slot_audit")
	committed, err := mutateBoardIdentity(ctx, conn, binding)
	if err != nil || committed.Board == nil || committed.Board.Serial != binding.Serial {
		t.Fatalf("could not publish verified slot and UART: %+v %v", committed, err)
	}
	err = conn.QueryRowContext(ctx, `SELECT state,(SELECT count(*) FROM flash_resource_holds WHERE task_id=? AND resource NOT LIKE 'usb-enum:%')
		FROM tasks WHERE id=? AND json_extract(result,'$.identity_task_id')=?`, parent, parent, reader.TaskID).Scan(&state, &holds)
	if err != nil || state != "completed" || holds != 0 {
		t.Fatalf("verified setup did not complete and release its exact reservations: %s %d %v", state, holds, err)
	}
	var kept string
	if err := conn.QueryRowContext(ctx, "SELECT json_extract(result,'$.diagnosis.code') FROM tasks WHERE id=?", parent).
		Scan(&kept); err != nil || kept != "ok" {
		t.Fatalf("final slot receipt lost the wiring diagnosis: %q %v", kept, err)
	}
	replayed, err := acceptBoard(ctx, conn, req)
	if err != nil || !replayed.Replayed || replayed.TaskID != parent {
		t.Fatalf("normal retry did not recover the original task: %+v %v", replayed, err)
	}
}
