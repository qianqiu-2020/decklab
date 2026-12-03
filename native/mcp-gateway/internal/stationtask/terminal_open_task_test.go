//go:build decklab_registry_slice

package stationtask

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func terminalOpenFixture(t *testing.T) (*sql.Conn, boardAdmission, boardTransition) {
	t.Helper()
	conn, admission := boardJournalFixture(t)
	admission.Kind, admission.USBPort = sshOpenTask, ""
	id := claimBoardJournalTask(t, conn, admission)
	change := boardTransition{TerminalOpen: true, desktopTransition: desktopTransition{TaskID: id, Event: "update"},
		Progress: json.RawMessage(`{"phase":"checking-session-target","done":0,"total":1,
			"stages":[{"phase":"checking-session-target","at_ms":1}]}`)}
	if changed, err := changeBoard(t.Context(), conn, change); err != nil || !changed {
		t.Fatalf("persist terminal stage: %v", err)
	}
	return conn, admission, boardTransition{TerminalOpen: true, Proof: admission.Proof,
		desktopTransition: desktopTransition{TaskID: id, Event: "issue"}}
}

func TestTerminalOpenRequiresAnArchivedSessionFromTheOriginalActor(t *testing.T) {
	conn, admission, issue := terminalOpenFixture(t)
	ctx := t.Context()
	taskID := issue.TaskID
	if changed, err := changeBoard(ctx, conn, issue); err != nil || !changed {
		t.Fatalf("issue terminal task: %v", err)
	}
	_, err := changeBoard(ctx, conn, issue)
	checkDesktopFailure(t, err, 409)
	change := boardTransition{TerminalOpen: true, desktopTransition: desktopTransition{TaskID: taskID, Event: "update"},
		Progress: json.RawMessage(`{"phase":"session-ready","done":1,"total":1,"stages":[
			{"phase":"found-ssh-address","at_ms":1,"endpoint":"invalid-endpoint"},
			{"phase":"session-ready","at_ms":2}]}`)}
	_, err = changeBoard(ctx, conn, change)
	checkDesktopFailure(t, err, 400)
	change.Progress = json.RawMessage(strings.ReplaceAll(string(change.Progress), "invalid-endpoint", "192.0.2.10"))
	if changed, err := changeBoard(ctx, conn, change); err != nil || !changed {
		t.Fatalf("persist completed terminal stage: %v", err)
	}
	if _, err := conn.ExecContext(ctx, "CREATE TABLE sessions(sid TEXT PRIMARY KEY,serial,actor,ip,started FLOAT)"); err != nil {
		t.Fatal(err)
	}
	sid := "ssh" + strings.Repeat("a", 24)
	insert := func(actor string, at float64) {
		t.Helper()
		if _, err := conn.ExecContext(ctx, "INSERT OR REPLACE INTO sessions VALUES(?,?,?,?,?)",
			sid, admission.Serial, actor, "192.0.2.10", at); err != nil {
			t.Fatal(err)
		}
	}
	change.Event, change.Progress = "complete", nil
	change.Result = json.RawMessage(fmt.Sprintf(`{"ok":true,"sid":%q,"serial":%q,"device_key":"fixture","ip":"192.0.2.10"}`,
		sid, admission.Serial))
	insert("other-actor", desktopJournalTime())
	_, err = changeBoard(ctx, conn, change)
	checkDesktopFailure(t, err, 409)
	insert(admission.Actor, 1)
	_, err = changeBoard(ctx, conn, change)
	checkDesktopFailure(t, err, 409)
	insert(admission.Actor, desktopJournalTime())
	if changed, err := changeBoard(ctx, conn, change); err != nil || !changed {
		t.Fatalf("accept matching session: %v", err)
	}
	var state, outcome string
	var count int
	err = conn.QueryRowContext(ctx, `SELECT state,json_extract(result,'$._task_outcome'),
		(SELECT count(*) FROM flash_resource_holds WHERE task_id=?) FROM tasks WHERE id=?`,
		taskID, taskID).Scan(&state, &outcome, &count)
	if err != nil || state != "completed" || outcome != "observed" || count != 0 {
		t.Fatalf("incorrect completion %s %s %d: %v", state, outcome, count, err)
	}
}

func TestTerminalOpenRestartKeepsIssuedAttemptForAuditedRecovery(t *testing.T) {
	for _, dispatched := range []bool{false, true} {
		t.Run(fmt.Sprint(dispatched), func(t *testing.T) {
			conn, admission, issue := terminalOpenFixture(t)
			ctx := t.Context()
			taskID := issue.TaskID
			if dispatched {
				if changed, err := changeBoard(ctx, conn, issue); err != nil || !changed {
					t.Fatalf("issue terminal task: %v", err)
				}
			}
			if count, err := RecoverBoard(ctx, conn); err != nil || count != 1 {
				t.Fatalf("recover terminal task: %d %v", count, err)
			}
			var updated float64
			var state, outcome, hold string
			err := conn.QueryRowContext(ctx, `SELECT updated,state,json_extract(result,'$._task_outcome'),
				coalesce((SELECT state FROM flash_resource_holds WHERE task_id=?),'') FROM tasks WHERE id=?`,
				taskID, taskID).Scan(&updated, &state, &outcome, &hold)
			if err != nil || state != "interrupted" || dispatched && (outcome != "unknown" || hold != "recovery") ||
				!dispatched && (outcome != "not-issued" || hold != "") {
				t.Fatalf("incorrect restart %s %s %s: %v", state, outcome, hold, err)
			}
			replay, err := acceptBoard(ctx, conn, admission)
			if err != nil || !replay.Replayed || replay.TaskID != taskID {
				t.Fatalf("retry dispatched another task: %+v %v", replay, err)
			}
			if dispatched {
				req := manualRecoveryRequest{TaskID: taskID, Actor: "web", ExpectedUpdated: &updated,
					Stopped: true, Reason: "confirmed terminal worker stopped"}
				if changed, err := recoverSupportedOperation(ctx, conn, req, false, true); err != nil || !changed {
					t.Fatalf("audited cleanup refused: %v", err)
				}
			}
		})
	}
}

func TestPendingSSHRequiresDurableIdentityAndKeepsUnknownUARTReserved(t *testing.T) {
	conn, admission := boardJournalFixture(t)
	ctx := t.Context()
	admission.Kind, admission.Serial, admission.USBPort, admission.Proof = sshOpenTask, "", "", nil
	admission.ConnectionID = strings.Repeat("a", 24)
	admission.Identify = &uartIdentifyAttachment{Path: "/fixture/by-path/u0", Device: "/fixture/tty0"}
	id := claimBoardJournalTask(t, conn, admission)
	change := boardTransition{TerminalOpen: true, desktopTransition: desktopTransition{TaskID: id, Event: "update"}}
	advance := func(event string, progress, result json.RawMessage) {
		t.Helper()
		change.Event, change.Progress, change.Result = event, progress, result
		if changed, err := changeBoard(ctx, conn, change); err != nil || !changed {
			t.Fatalf("could not record SSH event %s: %t %v", event, changed, err)
		}
	}
	advance("update", json.RawMessage(`{"phase":"checking-session-target","done":0,"total":1,
		"stages":[{"phase":"checking-session-target","at_ms":1}]}`), nil)
	advance("issue", nil, nil)
	change.Event = "update"
	change.Progress = json.RawMessage(`{"phase":"authenticating-ssh-explicit","done":0,"total":1,
		"stages":[{"phase":"authenticating-ssh-explicit","at_ms":2,"endpoint":"192.0.2.10"}]}`)
	_, err := changeBoard(ctx, conn, change)
	checkDesktopFailure(t, err, 409)
	advance("update", json.RawMessage(`{"phase":"waiting-probe-response","done":0,"total":1,
		"stages":[{"phase":"sending-probe","at_ms":2},{"phase":"waiting-probe-response","at_ms":3}]}`), nil)
	advance("update", nil, json.RawMessage(`{"cleanup_confirmed":true,"code":"ssh-target-not-identified"}`))
	change.Cancelled, change.Entered = true, true
	advance("fail", nil, nil)
	var updated float64
	var state, outcome string
	var holds int
	err = conn.QueryRowContext(ctx, `SELECT updated,state,json_extract(result,'$._task_outcome'),
		(SELECT count(*) FROM flash_resource_holds WHERE task_id=? AND state='recovery')
		FROM tasks WHERE id=?`, id, id).Scan(&updated, &state, &outcome, &holds)
	if err != nil || state != "cancelled" || outcome != "unknown" || holds != 2 {
		t.Fatalf("unconfirmed UART attempt lost its reservation: %s %s %d %v", state, outcome, holds, err)
	}
	recovery := manualRecoveryRequest{TaskID: id, Actor: "web", ExpectedUpdated: &updated,
		Stopped: true, Reason: "confirmed original serial work stopped"}
	if changed, err := recoverSupportedOperation(ctx, conn, recovery, false, true); err != nil || !changed {
		t.Fatalf("audited release refused after UART cleanup: %t %v", changed, err)
	}
}
