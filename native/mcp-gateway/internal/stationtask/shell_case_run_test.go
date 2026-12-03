//go:build decklab_registry_slice

package stationtask

import (
	"encoding/json"
	"fmt"
	"testing"
)

func TestShellCaseRunBindsEachDispatchAndRecoversAnInterruptedWorker(t *testing.T) {
	ctx := t.Context()
	conn, admission := boardJournalFixture(t)
	const caseID = "shell-0123456789abcdef01234567"
	if _, err := conn.ExecContext(ctx, `CREATE TABLE board_test_cases (
		id TEXT PRIMARY KEY,name TEXT NOT NULL,script TEXT NOT NULL,timeout INTEGER NOT NULL,
		revision INTEGER NOT NULL,commands TEXT NOT NULL DEFAULT '[]');
		INSERT INTO board_test_cases VALUES (?, 'Fixture', 'true', 10, 2, '[]')`, caseID); err != nil {
		t.Fatal(err)
	}
	admission.Kind = shellBoardTask
	admission.CaseRun = &shellCaseAttempt{ID: caseID, Revision: 1, Rounds: 2}
	_, err := acceptBoard(ctx, conn, admission)
	checkDesktopFailure(t, err, 409)
	admission.CaseRun.Revision = 2
	id := claimBoardJournalTask(t, conn, admission)
	if _, err := conn.ExecContext(ctx, "UPDATE board_test_cases SET revision=3 WHERE id=?", caseID); err != nil {
		t.Fatal(err)
	}
	repeated, err := acceptBoard(ctx, conn, admission)
	if err != nil || repeated.TaskID != id || !repeated.Replayed {
		t.Fatalf("replay did not return original task after case edit: %+v, %v", repeated, err)
	}
	if _, err := matchBoardRequest(ctx, conn, boardRequestMatch{Actor: admission.Actor, RequestID: admission.RequestID,
		InputDigest: admission.InputDigest}); err == nil {
		t.Fatal("a regular board command replayed a shell case")
	}
	transition := func(event, state, command string, round int) (bool, error) {
		t.Helper()
		payload := json.RawMessage(fmt.Sprintf(`{"case":%q,"case_revision":2,"in_flight":%d,"service":"decklab-case-%s-%d",
			"adb_receipt":{"command":%q,"round":%d,"usb_port":%q,"state":%q,"transport_id":"17",
				"serial_window":{"connection_id":%q,"start_off":8}}}`,
			caseID, round, id, round, command, round, admission.USBPort, state, admission.ConnectionID))
		req := boardTransition{desktopTransition: desktopTransition{TaskID: id, Event: event, Result: payload}, ShellCase: true}
		if event == "issue" {
			req.Proof = admission.Proof
		}
		return changeBoard(ctx, conn, req)
	}
	if ok, err := transition("issue", "running", "first", 1); err != nil || !ok {
		t.Fatalf("first issue: %t, %v", ok, err)
	}
	_, err = transition("issue", "running", "first", 1)
	checkDesktopFailure(t, err, 409)
	_, err = transition("update", "exited", "forged", 1)
	checkDesktopFailure(t, err, 409)
	_, err = transition("observed", "exited", "forged", 1)
	checkDesktopFailure(t, err, 409)
	if ok, err := transition("observed", "exited", "first", 1); err != nil || !ok {
		t.Fatalf("first observation: %t, %v", ok, err)
	}
	if ok, err := transition("issue", "running", "second", 2); err != nil || !ok {
		t.Fatalf("second issue: %t, %v", ok, err)
	}
	if count, err := RecoverBoard(ctx, conn); err != nil || count != 1 {
		t.Fatalf("restart: %d, %v", count, err)
	}
	var state, outcome, command string
	var holds int
	var updated float64
	if err := conn.QueryRowContext(ctx, `SELECT t.state,t.updated,json_extract(t.result,'$._task_outcome'),
		json_extract(t.result,'$.adb_receipt.command'),
		(SELECT count(*) FROM flash_resource_holds WHERE task_id=t.id AND state='recovery')
		FROM tasks t WHERE id=?`, id).Scan(&state, &updated, &outcome, &command, &holds); err != nil {
		t.Fatal(err)
	}
	if state != "interrupted" || outcome != "unknown" || command != "second" || holds != 2 {
		t.Fatalf("interrupt lost original evidence or released resources: %s %s %q %d", state, outcome, command, holds)
	}
	req := manualRecoveryRequest{TaskID: id, Actor: "web", ExpectedUpdated: &updated,
		Stopped: true, Reason: "confirmed fixture service stopped"}
	ok, err := recoverSupportedOperation(ctx, conn, req, false, true)
	if err != nil || !ok {
		t.Fatalf("confirm recovery: %t, %v", ok, err)
	}
	ok, err = recoverSupportedOperation(ctx, conn, req, false, true)
	if err != nil || ok {
		t.Fatalf("recovery replay: %t, %v", ok, err)
	}
}
