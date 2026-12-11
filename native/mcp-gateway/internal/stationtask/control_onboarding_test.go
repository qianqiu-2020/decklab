//go:build decklab_registry_slice

package stationtask

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

const pendingSlotPrepared = `{"control":{"provider":"home-assistant","controller":"Fixture","slot":2,"observation":"not-checked"}}`
const pendingSlotAcknowledged = `{"control":{"provider":"home-assistant","controller":"Fixture","slot":2,"observation":"not-checked","acknowledged":true},"control_result":"acknowledged"}`
const pendingSlotComplete = `{"control":{"provider":"home-assistant","controller":"Fixture","slot":2,"observation":"not-checked","acknowledged":true},"control_result":"acknowledged","action":"enter-download","ok":true}`

func setupPendingSlot(t *testing.T) (*sql.Conn, boardAdmission, string) {
	t.Helper()
	conn, req := boardJournalFixture(t)
	for _, column := range []string{"generation TEXT", "document TEXT", "seen REAL", "present INTEGER"} {
		if _, err := conn.ExecContext(t.Context(), "ALTER TABLE flash_targets ADD COLUMN "+column); err != nil {
			t.Fatal(err)
		}
	}
	previous := req.Serial
	req.Kind, req.Serial, req.USBPort, req.Proof = controlDownloadKind, "", "", nil
	req.ConnectionID = strings.Repeat("3", 24)
	req.SlotControl = &slotControlAdmission{SlotDigest: strings.Repeat("1", 64), Controller: "Fixture", SlotNumber: 2}
	return conn, req, previous
}

func TestPendingSlotSubmissionIsScopedToOneControllerAndAttachment(t *testing.T) {
	conn, req, previous := setupPendingSlot(t)
	ctx := t.Context()
	wrong := req
	wrong.Actor = "fleet/fixture"
	_, err := acceptBoard(ctx, conn, wrong)
	checkDesktopFailure(t, err, 400)
	wrong = req
	wrong.SlotControl = &slotControlAdmission{
		SlotDigest: req.SlotControl.SlotDigest, PriorSerial: previous, Controller: "Fixture", SlotNumber: 2,
	}
	_, err = acceptBoard(ctx, conn, wrong)
	checkDesktopFailure(t, err, 423) // The previous board's team/board execution lease is still active.

	id := claimBoardJournalTask(t, conn, req)
	assertHold := func(want int) {
		t.Helper()
		var holds int
		err := conn.QueryRowContext(ctx, "SELECT count(*) FROM flash_resource_holds WHERE task_id=? AND resource NOT LIKE 'usb-enum:%'", id).Scan(&holds)
		if err != nil || holds != want {
			t.Fatalf("expected %d pending slot holds, found %d: %v", want, holds, err)
		}
	}
	assertHold(2)
	_, err = mutateBoardLease(ctx, conn, boardLeaseRequest{Action: "serial-access", Actor: "service",
		ConnectionID: req.ConnectionID})
	checkDesktopFailure(t, err, 423)
	if _, err := mutateBoardLease(ctx, conn, boardLeaseRequest{Action: "serial-access", Actor: "service",
		ConnectionID: req.ConnectionID, TaskID: id}); err != nil {
		t.Fatalf("the original task may still check its UART writer: %v", err)
	}
	var pretendBoard int
	err = conn.QueryRowContext(ctx, "SELECT count(*) FROM task_board_targets WHERE task_id=?", id).Scan(&pretendBoard)
	if err != nil || pretendBoard != 0 {
		t.Fatalf("unidentified UART must not create a board binding: %d %v", pretendBoard, err)
	}
	err = checkControlWiring(ctx, conn, map[string]bool{}, []string{req.SlotControl.SlotDigest})
	checkDesktopFailure(t, err, 423)
	if err := checkControlWiring(ctx, conn, map[string]bool{}, []string{strings.Repeat("2", 64)}); err != nil {
		t.Fatalf("unrelated slot must remain editable: %v", err)
	}
	other := req
	other.RequestID, other.ConnectionID = "another-slot-attempt", strings.Repeat("4", 24)
	_, err = acceptBoard(ctx, conn, other)
	checkDesktopFailure(t, err, 423)
	var blocking *resourceTaskConflict
	if !errors.As(err, &blocking) || blocking.TaskID != id {
		t.Fatalf("same slot on another UART must identify the original running task: %v", err)
	}
	other.RequestID, other.ConnectionID = "same-console-another-slot", req.ConnectionID
	other.SlotControl = &slotControlAdmission{SlotDigest: strings.Repeat("2", 64), Controller: "Fixture", SlotNumber: 2}
	_, err = acceptBoard(ctx, conn, other)
	checkDesktopFailure(t, err, 423)
	other.RequestID = req.RequestID
	_, err = acceptBoard(ctx, conn, other)
	checkDesktopFailure(t, err, 409)
	if changed, err := pendingSlotTransition(t, conn, id, "fail", "", ""); err != nil || !changed {
		t.Fatalf("unissued task cannot be ended: %v", err)
	}
	assertHold(0)
}

func pendingSlotTransition(t *testing.T, conn *sql.Conn, id, event, result, outcome string) (bool, error) {
	t.Helper()
	req := boardTransition{Control: true,
		desktopTransition: desktopTransition{TaskID: id, Event: event, Outcome: outcome}}
	if result != "" {
		req.Result = json.RawMessage(result)
	}
	return changeBoard(t.Context(), conn, req)
}

func TestPendingSlotRefusesSecondIssueAndRetainsOriginalResourcesUntilRecovery(t *testing.T) {
	conn, req, previous := setupPendingSlot(t)
	ctx := t.Context()
	if _, err := conn.ExecContext(ctx, "UPDATE board_input_owners SET state='released' WHERE serial=?", previous); err != nil {
		t.Fatal(err)
	}
	req.SlotControl.PriorSerial = previous
	id := claimBoardJournalTask(t, conn, req)
	transition := func(event, result, outcome string, status int) {
		t.Helper()
		changed, err := pendingSlotTransition(t, conn, id, event, result, outcome)
		if status != 200 {
			checkDesktopFailure(t, err, status)
		} else if err != nil || !changed {
			t.Fatalf("expected recorded %s: %v", event, err)
		}
	}
	transition("update", strings.Replace(pendingSlotPrepared, "Fixture", "Different", 1), "", 400)
	transition("update", pendingSlotPrepared, "", 200)
	transition("issue", "", "", 200)
	transition("issue", "", "", 409)
	transition("update", pendingSlotAcknowledged, "acknowledged", 200)
	transition("complete", pendingSlotComplete, "", 409) // A controller reply cannot prove USB identity.
	count, err := RecoverBoard(ctx, conn)
	if err != nil || count != 1 {
		t.Fatalf("recover issued slot control: %d %v", count, err)
	}
	holds, err := conn.QueryContext(ctx, "SELECT resource,state FROM flash_resource_holds WHERE task_id=?", id)
	if err != nil {
		t.Fatal(err)
	}
	expected := map[string]bool{}
	for _, resource := range req.SlotControl.resources(req.ConnectionID) {
		expected[resource] = true
	}
	for holds.Next() {
		var resource, state string
		if err := holds.Scan(&resource, &state); err != nil || state != "recovery" || !expected[resource] {
			t.Fatalf("unexpected recovery resource %s/%s: %v", resource, state, err)
		}
		delete(expected, resource)
	}
	if err := holds.Close(); err != nil || len(expected) != 0 {
		t.Fatalf("missing original recovery resources: %v %v", expected, err)
	}
	replayed, err := acceptBoard(ctx, conn, req)
	if err != nil || replayed.TaskID != id || !replayed.Replayed {
		t.Fatalf("retry must resolve to initial task: %+v %v", replayed, err)
	}
	var updated float64
	if err := conn.QueryRowContext(ctx, "SELECT updated FROM tasks WHERE id=?", id).Scan(&updated); err != nil {
		t.Fatal(err)
	}
	confirmation := manualRecoveryRequest{TaskID: id, Actor: "web", ExpectedUpdated: &updated, Stopped: true,
		Reason: "worker stopped and controller state inspected"}
	changed, err := recoverSupportedOperation(ctx, conn, confirmation, false, true)
	if err != nil || !changed {
		t.Fatalf("confirm recovery of original attempt: %t %v", changed, err)
	}
	changed, err = recoverSupportedOperation(ctx, conn, confirmation, false, true)
	if err != nil || changed {
		t.Fatalf("repeat recovery must not add another change: %t %v", changed, err)
	}
	replayed, err = acceptBoard(ctx, conn, req)
	if err != nil || replayed.TaskID != id || !replayed.Replayed {
		t.Fatalf("recovery cannot restart the original control: %+v %v", replayed, err)
	}
}

func TestPendingSlotCanUseCorrectedUARTAfterConfirmedStop(t *testing.T) {
	for _, test := range []struct {
		name, readerState                        string
		acknowledged, stopped, readerClean, held bool
		wantRelease                              bool
	}{
		{name: "no match and passive scan stopped", acknowledged: true, stopped: true, wantRelease: true},
		{name: "wrong UART and reader stopped", acknowledged: true, readerState: "failed", readerClean: true, wantRelease: true},
		{name: "controller did not acknowledge", stopped: true},
		{name: "passive scan did not confirm stop", acknowledged: true},
		{name: "reader still running", acknowledged: true, readerState: "running", readerClean: true},
		{name: "reader cleanup unknown", acknowledged: true, readerState: "failed", held: true},
		{name: "reader still holds USB", acknowledged: true, readerState: "failed", readerClean: true, held: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			conn, req, _ := setupPendingSlot(t)
			ctx := t.Context()
			id := claimBoardJournalTask(t, conn, req)
			transition := func(event, result, outcome string) {
				t.Helper()
				if changed, err := pendingSlotTransition(t, conn, id, event, result, outcome); err != nil || !changed {
					t.Fatalf("could not record %s: %t %v", event, changed, err)
				}
			}
			transition("update", pendingSlotPrepared, "")
			transition("issue", "", "")
			if test.acknowledged {
				transition("update", pendingSlotAcknowledged, "acknowledged")
			}
			if test.stopped {
				progress := json.RawMessage(fmt.Sprintf(`{"phase":%q,"done":0,"total":0}`, slotUSBObservationStopped))
				if changed, err := changeBoard(ctx, conn, boardTransition{Control: true, Progress: progress,
					desktopTransition: desktopTransition{TaskID: id, Event: "update"}}); err != nil || !changed {
					t.Fatalf("could not record confirmed end of USB observation: %v", err)
				}
			}
			if test.readerState != "" {
				reader := strings.Repeat("5", 24)
				now := desktopJournalTime()
				result := fmt.Sprintf(`{"cleanup_confirmed":%t}`, test.readerClean)
				binding := fmt.Sprintf(`{"parent_task_id":%q,"operation":"eeprom-read","cleanup_confirmed":%t}`, id, test.readerClean)
				if _, err := conn.ExecContext(ctx, `INSERT INTO tasks VALUES(?,?,'web','',?,'{}',?,'',?,?,0)`,
					reader, flashProbeKind, test.readerState, result, now, now); err != nil {
					t.Fatal(err)
				}
				if _, err := conn.ExecContext(ctx, `INSERT INTO flash_details VALUES (?,?,0)`, reader, binding); err != nil {
					t.Fatal(err)
				}
				if _, err := conn.ExecContext(ctx, `UPDATE flash_details SET document=json_set(document,'$.slot_evidence.reader',?)
					WHERE task_id=?`, reader, id); err != nil {
					t.Fatal(err)
				}
				if test.held {
					if _, err := conn.ExecContext(ctx, `INSERT INTO flash_resource_holds VALUES (?,?, 'recovery', ?)`,
						"flash-usb:local:1.2", reader, now); err != nil {
						t.Fatal(err)
					}
				}
			}
			if changed, err := changeBoard(ctx, conn, boardTransition{Control: true,
				desktopTransition: desktopTransition{TaskID: id, Event: "fail", Entered: true}}); err != nil || !changed {
				t.Fatalf("could not end the original task: %t %v", changed, err)
			}
			var state string
			var raw sql.NullString
			if err := conn.QueryRowContext(ctx, "SELECT state,result FROM tasks WHERE id=?", id).Scan(&state, &raw); err != nil {
				t.Fatal(err)
			}
			original, err := readJournalResult(raw)
			wantOutcome := "unknown"
			if test.wantRelease {
				wantOutcome = "acknowledged"
			}
			if err != nil || state != "failed" || journalOutcome(original) != wantOutcome ||
				string(original["cleanup_confirmed"]) != fmt.Sprint(test.wantRelease) {
				t.Fatalf("unexpected original receipt: %s %s %v", state, raw.String, err)
			}
			if old, err := acceptBoard(ctx, conn, req); err != nil || !old.Replayed || old.TaskID != id {
				t.Fatalf("original request did not replay its failed record: %+v %v", old, err)
			}
			other := req
			other.RequestID, other.ConnectionID = "corrected-uart-attempt", strings.Repeat("4", 24)
			header := registryHeader{Version: RegistryProtocolVersion, Sequence: 9, Operation: "accept-board"}
			line, err := json.Marshal(struct {
				registryHeader
				boardAdmission
			}{header, other})
			if err != nil {
				t.Fatal(err)
			}
			wire, err := handleRegistryRequest(ctx, header, line, nil, nil, nil,
				&boardRegistryHandlers{accept: func(ctx context.Context, admission boardAdmission) (desktopAdmissionResult, error) {
					return acceptBoard(ctx, conn, admission)
				}}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if test.wantRelease {
				if wire.Status != 200 || wire.BlockingTaskID != "" || wire.TaskID == id || wire.TaskID == "" {
					t.Fatalf("could not admit the corrected UART: %+v", wire)
				}
			} else if wire.Status != 423 || wire.BlockingTaskID != id || wire.TaskID != "" {
				t.Fatalf("uncertain work did not report the original slot holder: %+v", wire)
			}
		})
	}
}

func TestPendingSlotRechecksUartRemainsUnidentifiedBeforeIssue(t *testing.T) {
	conn, req, serial := setupPendingSlot(t)
	id := claimBoardJournalTask(t, conn, req)
	if changed, err := pendingSlotTransition(t, conn, id, "update", pendingSlotPrepared, ""); err != nil || !changed {
		t.Fatalf("record control preflight: %v", err)
	}
	if _, err := conn.ExecContext(t.Context(), "INSERT INTO connection_identities VALUES (?,?)", req.ConnectionID, serial); err != nil {
		t.Fatal(err)
	}
	_, err := pendingSlotTransition(t, conn, id, "issue", "", "")
	checkDesktopFailure(t, err, 409)
	assertControlRecord(t, conn, id, "running", "not-issued", "active")
}
