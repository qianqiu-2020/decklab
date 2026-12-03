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
