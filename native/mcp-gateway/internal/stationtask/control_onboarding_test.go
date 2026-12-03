//go:build decklab_registry_slice

package stationtask

import (
	"database/sql"
	"encoding/json"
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
		err := conn.QueryRowContext(ctx, "SELECT count(*) FROM flash_resource_holds WHERE task_id=?", id).Scan(&holds)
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
