//go:build decklab_registry_slice

package stationtask

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestSSHEnableJournalBindsOriginalUARTAndRequiresObservedState(t *testing.T) {
	for _, terminal := range []struct {
		name, result, event, state, outcome string
		holds                               int
	}{
		{"active", `"sshd":"active"`, "complete", "completed", "observed", 0},
		{"inactive", `"sshd":"inactive"`, "fail", "failed", "observed", 0},
		{"lost", "", "restart", "interrupted", "unknown", 1},
	} {
		t.Run(terminal.name, func(t *testing.T) {
			conn, admission := boardJournalFixture(t)
			admission.Kind, admission.USBPort = sshEnableKind, ""
			ctx := t.Context()
			admission.ConnectionID = strings.Repeat("a", 24)
			if _, err := conn.ExecContext(ctx, "UPDATE connection_identities SET connection_id=?", admission.ConnectionID); err != nil {
				t.Fatal(err)
			}
			missing := admission
			missing.Proof = nil
			_, err := acceptBoard(ctx, conn, missing)
			checkDesktopFailure(t, err, 423)
			agent := admission
			agent.Actor = "shared-agent/fixture"
			_, err = acceptBoard(ctx, conn, agent)
			checkDesktopFailure(t, err, 403)

			id := claimBoardJournalTask(t, conn, admission)
			serialAccess := boardLeaseRequest{Action: "serial-access", Actor: "service",
				Serial: admission.Serial, ConnectionID: admission.ConnectionID}
			_, err = mutateBoardLease(ctx, conn, serialAccess)
			checkDesktopFailure(t, err, 423)
			serialAccess.TaskID = id
			if _, err := mutateBoardLease(ctx, conn, serialAccess); err != nil {
				t.Fatalf("the admitted SSH setup task cannot access its own UART: %v", err)
			}
			change := func(transition boardTransition, status int) {
				t.Helper()
				transition.TaskID = id
				ok, err := changeBoard(ctx, conn, transition)
				if status != 200 {
					checkDesktopFailure(t, err, status)
				} else if err != nil || !ok {
					t.Fatalf("%s: changed=%v, error=%v", transition.Event, ok, err)
				}
			}
			receipt := func(state string, clean bool, offset, started int, fields string) json.RawMessage {
				return json.RawMessage(fmt.Sprintf(`{"cleanup_confirmed":%t,"ssh_enable_receipt":{
					"state":%q,"started_at":%d,"serial_window":{"connection_id":%q,"start_off":%d}%s}}`,
					clean, state, started, admission.ConnectionID, offset, fields))
			}
			issue := boardTransition{desktopTransition: desktopTransition{
				Event: "issue", Result: receipt("running", false, 3, 1, ""),
			}, Proof: admission.Proof}
			change(issue, 200)
			change(issue, 409)
			if terminal.event == "restart" {
				if count, err := RecoverBoard(ctx, conn); count != 1 || err != nil {
					t.Fatalf("recovery: count=%d, err=%v", count, err)
				}
			} else {
				fields := `,"end_off":5,"finished_at":2,` + terminal.result
				observed := boardTransition{desktopTransition: desktopTransition{
					Event: "update", Outcome: "observed", Result: receipt("exited", true, 3, 2, fields),
				}}
				change(observed, 409)
				observed.Result = receipt("exited", true, 4, 1, fields)
				change(observed, 409)
				observed.Result = receipt("exited", true, 3, 1, fields)
				if terminal.event == "complete" {
					change(boardTransition{desktopTransition: desktopTransition{
						Event: "complete", Result: observed.Result,
					}}, 409)
				}
				change(observed, 200)
				finish := boardTransition{desktopTransition: desktopTransition{Event: terminal.event}}
				if terminal.event == "complete" {
					finish.Result = observed.Result
				}
				change(finish, 200)
			}
			var state, outcome string
			var holds, events int
			err = conn.QueryRowContext(ctx, `SELECT state,json_extract(result,'$._task_outcome'),
				(SELECT count(*) FROM flash_resource_holds WHERE task_id=?),
				(SELECT count(*) FROM events WHERE action='ssh-enable' AND detail=?)
				FROM tasks WHERE id=?`, id, id, id).Scan(&state, &outcome, &holds, &events)
			if err != nil || state != terminal.state || outcome != terminal.outcome || holds != terminal.holds || events != 1 {
				t.Fatalf("wrong durable SSH enable result: %s %s holds=%d events=%d, err=%v", state, outcome, holds, events, err)
			}
			replay, err := matchBoardRequest(ctx, conn, boardRequestMatch{
				Actor: admission.Actor, RequestID: admission.RequestID, InputDigest: admission.InputDigest, Kind: sshEnableKind,
			})
			if replay == nil || *replay != id || err != nil {
				t.Fatalf("SSH enable request not recoverable: %v %v", replay, err)
			}
		})
	}
}

func TestSSHKeyJournal(t *testing.T) {
	conn, admission := boardJournalFixture(t)
	admission.Kind = sshEnableKind
	admission.ConnectionID = strings.Repeat("a", 24)
	if _, err := conn.ExecContext(t.Context(), "UPDATE connection_identities SET connection_id=?", admission.ConnectionID); err != nil {
		t.Fatal(err)
	}
	id := claimBoardJournalTask(t, conn, admission)
	fingerprint := "SHA256:" + strings.Repeat("A", 43)
	result := func(done bool, extra string) json.RawMessage {
		state := "running"
		if done {
			state = "exited"
			extra += `,"finished_at":7,"end_off":1`
		}
		return json.RawMessage(fmt.Sprintf(`{"cleanup_confirmed":%t,"ssh_enable_receipt":{"state":%q,"started_at":4,
			"serial_window":{"connection_id":%q,"start_off":1},"key_action":"install",
			"key_user":"tester","key_fingerprint":%q,"channel":"adb","usb_port":%q%s}}`,
			done, state, admission.ConnectionID, fingerprint, admission.USBPort, extra))
	}
	issue := boardTransition{desktopTransition: desktopTransition{TaskID: id, Event: "issue"}, Proof: admission.Proof}
	for _, extra := range []string{`,"key_status":"verified"`, `,"sshd":"active"`, `,"key_data":"test"`, `,"key_user":"guest"`} {
		issue.Result = result(false, extra)
		_, err := changeBoard(t.Context(), conn, issue)
		checkDesktopFailure(t, err, 400)
	}
	issue.Result = result(false, "")
	if ok, err := changeBoard(t.Context(), conn, issue); err != nil || !ok {
		t.Fatal("valid key setup refused", err)
	}
	exit := result(true, `,"key_status":"verified"`)
	update := boardTransition{desktopTransition: desktopTransition{TaskID: id, Event: "update", Outcome: "observed"}}
	for old, replacement := range map[string]string{
		"tester": "guest", fingerprint: "SHA256:" + strings.Repeat("B", 43),
		admission.USBPort: "1-8", `"started_at":4`: `"started_at":2`,
	} {
		update.Result = json.RawMessage(strings.Replace(string(exit), old, replacement, 1))
		_, err := changeBoard(t.Context(), conn, update)
		checkDesktopFailure(t, err, 409)
	}
	update.Result = result(true, `,"key_status":"removed"`)
	_, err := changeBoard(t.Context(), conn, update)
	checkDesktopFailure(t, err, 400)
	update.Result = result(true, `,"key_status":"verification-failed"`)
	if ok, err := changeBoard(t.Context(), conn, update); err != nil || !ok {
		t.Fatal("failed verification was not recorded", err)
	}
	update.Event, update.Outcome = "complete", ""
	_, err = changeBoard(t.Context(), conn, update)
	checkDesktopFailure(t, err, 400)
	update.Result = exit
	_, err = changeBoard(t.Context(), conn, update)
	checkDesktopFailure(t, err, 409)
}
