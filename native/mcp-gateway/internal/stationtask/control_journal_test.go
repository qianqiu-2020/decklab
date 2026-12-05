//go:build decklab_registry_slice

package stationtask

import (
	"database/sql"
	"encoding/json"
	"testing"
)

const mockControlPrepared = `{"control":{"provider":"command","observation":"not-checked"}}`
const mockControlAck = `{"control":{"provider":"command","observation":"not-checked","acknowledged":true},"control_result":"acknowledged"}`
const mockControlComplete = `{"control":{"provider":"command","observation":"not-checked","acknowledged":true},"control_result":"acknowledged","action":"reset","ok":true,"exit_code":0}`

func prepareControlTask(t *testing.T, conn *sql.Conn, req boardAdmission) (string, func(event, result, outcome string) (bool, error)) {
	return prepareControlTaskWithReceipt(t, conn, req, mockControlPrepared)
}

func prepareControlTaskWithReceipt(t *testing.T, conn *sql.Conn, req boardAdmission, receipt string) (string, func(event, result, outcome string) (bool, error)) {
	t.Helper()
	id := claimBoardJournalTask(t, conn, req)
	transition := func(event, result, outcome string) (bool, error) {
		change := boardTransition{Control: true, desktopTransition: desktopTransition{
			TaskID: id, Event: event, Outcome: outcome,
		}}
		if result != "" {
			change.Result = json.RawMessage(result)
		}
		if event == "issue" {
			change.Proof = req.Proof
		}
		return changeBoard(t.Context(), conn, change)
	}
	if changed, err := transition("update", receipt, ""); err != nil || !changed {
		t.Fatalf("cannot save hardware preflight: %v", err)
	}
	return id, transition
}

func TestNativeUSBControllerCompletesWithoutFalselyAcknowledging(t *testing.T) {
	const base = `"provider":"esphome-board","observation":"not-checked","controller":"controller-id","slot":0`
	const prepared = `{"control":{` + base + `}}`
	const serial = `{"control":{` + base + `,"transport":"serial"}}`
	const written = `"control":{` + base + `,"transport":"serial","serial_written":true},"control_result":"written"`
	const claimedAck = `"control":{` + base + `,"transport":"serial","serial_written":true,"acknowledged":true},"control_result":"acknowledged"`
	const ha = `{"control":{` + base + `,"transport":"home-assistant"}}`
	const complete = `,"action":"reset","ok":true}`

	conn, req := boardJournalFixture(t)
	req.Kind, req.USBPort = "hardware-reset", ""
	id, change := prepareControlTaskWithReceipt(t, conn, req, prepared)
	for _, step := range []struct {
		event, result, outcome string
		accepted               bool
	}{
		{"issue", "", "", false},
		{"update", serial, "", true},
		{"update", "{" + written + "}", "", false},
		{"issue", "", "", true},
		{"update", "{" + claimedAck + "}", "acknowledged", false},
		{"update", "{" + written + "}", "", true},
		{"update", ha, "", false},
		{"issue", "", "", false},
		{"complete", "{" + claimedAck + complete, "", false},
		{"complete", "{" + written + complete, "", true},
	} {
		changed, err := change(step.event, step.result, step.outcome)
		if changed != step.accepted || (err == nil) != step.accepted {
			t.Fatalf("transition %q with result %s: accepted=%t, error=%v", step.event, step.result, changed, err)
		}
	}
	assertControlRecord(t, conn, id, "completed", "issued", "")
}

func TestNativePowerKeyBusyReleasesOnlyOnSerialRejection(t *testing.T) {
	const binding = `"provider":"esphome-board","observation":"not-checked","controller":"controller-id","slot":0,"transport":"serial"`
	const prepared = `{"control":{` + binding + `}}`
	const written = `{"control":{` + binding + `,"serial_written":true},"control_result":"written"}`
	for _, tc := range []struct {
		name, kind, errorCode, outcome, hold string
		wrote                                bool
	}{
		{"busy", "hardware-power-on", "esphome-power-key-busy", "not-issued", "", true},
		{"wrong-action", "hardware-reset", "esphome-power-key-busy", "unknown", "recovery", true},
		{"no-write-receipt", "hardware-power-on", "esphome-power-key-busy", "unknown", "recovery", false},
		{"lost-reply", "hardware-power-on", "controller disconnected", "unknown", "recovery", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, req := boardJournalFixture(t)
			req.Kind, req.USBPort = tc.kind, ""
			id, change := prepareControlTaskWithReceipt(t, conn, req, prepared)
			if changed, err := change("issue", "", ""); err != nil || !changed {
				t.Fatalf("issue hardware task: %v", err)
			}
			if tc.wrote {
				if changed, err := change("update", written, ""); err != nil || !changed {
					t.Fatalf("record UART write: %v", err)
				}
			}
			changed, err := changeBoard(t.Context(), conn, boardTransition{Control: true,
				desktopTransition: desktopTransition{TaskID: id, Event: "fail", Error: tc.errorCode, Entered: true}})
			if err != nil || !changed {
				t.Fatalf("record failed power press: %v", err)
			}
			assertControlRecord(t, conn, id, "failed", tc.outcome, tc.hold)
			if tc.hold == "" {
				var message string
				var cleanup bool
				err := conn.QueryRowContext(t.Context(), "SELECT error,json_extract(result,'$.cleanup_confirmed') FROM tasks WHERE id=?", id).
					Scan(&message, &cleanup)
				if err != nil || !cleanup || message != "电源键仍在执行上一次操作，请等按键释放后再试。" {
					t.Fatalf("missing rejection receipt: %q, cleanup=%t, err=%v", message, cleanup, err)
				}
			}
		})
	}
}

func assertControlRecord(t *testing.T, conn *sql.Conn, id, state, outcome, hold string) {
	t.Helper()
	var gotState, gotOutcome string
	var gotHold sql.NullString
	err := conn.QueryRowContext(t.Context(), `SELECT state,json_extract(result,'$._task_outcome'),
		(SELECT state FROM flash_resource_holds WHERE task_id=?) FROM tasks WHERE id=?`, id, id).
		Scan(&gotState, &gotOutcome, &gotHold)
	if err != nil || gotState != state || gotOutcome != outcome || gotHold.String != hold {
		t.Fatalf("unexpected hardware task outcome or hold: %q/%q/%q, %v", gotState, gotOutcome, gotHold.String, err)
	}
}

func TestNativeControlAcknowledgementReleasesOnlyOriginalHold(t *testing.T) {
	conn, req := boardJournalFixture(t)
	req.Kind, req.USBPort = "hardware-reset", ""
	noProof := req
	noProof.Proof = nil
	_, err := acceptBoard(t.Context(), conn, noProof)
	checkDesktopFailure(t, err, 423)

	id, change := prepareControlTask(t, conn, req)
	_, err = change("complete", mockControlComplete, "")
	checkDesktopFailure(t, err, 409)
	_, err = mutateBoardLease(t.Context(), conn, boardLeaseRequest{Action: "serial-access", Actor: "service", Serial: req.Serial})
	checkDesktopFailure(t, err, 423)
	if _, err = mutateBoardLease(t.Context(), conn, boardLeaseRequest{
		Action: "serial-access", Actor: "service", Serial: req.Serial, TaskID: id,
	}); err != nil {
		t.Fatalf("original hardware runner blocked by its own hold: %v", err)
	}
	for _, step := range [][3]string{
		{"issue", "", ""},
		{"update", mockControlAck, "acknowledged"},
		{"complete", mockControlComplete, ""},
	} {
		if changed, err := change(step[0], step[1], step[2]); err != nil || !changed {
			t.Fatalf("control transition %q not recorded: %v", step[0], err)
		}
		if step[0] == "issue" {
			_, err = change("issue", "", "")
			checkDesktopFailure(t, err, 409)
		}
	}
	assertControlRecord(t, conn, id, "completed", "acknowledged", "")
	replay, err := acceptBoard(t.Context(), conn, req)
	if err != nil || !replay.Replayed || replay.TaskID != id {
		t.Fatalf("hardware operation not replayed as same receipt: %+v %v", replay, err)
	}
	var audits int
	err = conn.QueryRowContext(t.Context(), `SELECT count(*) FROM events
		WHERE serial=? AND detail='reset' AND action IN ('hardware-start','hardware-complete')`, req.Serial).Scan(&audits)
	if err != nil || audits != 2 {
		t.Fatalf("hardware audit entries missing: %d %v", audits, err)
	}
}

func TestExternalControlReceiptAcceptsExplicitSlotZero(t *testing.T) {
	for _, tc := range []struct {
		provider, fields string
		valid            bool
	}{
		{"external", `"driver":"esphome-board","slot":0`, true},
		{"external", `"driver":"esphome-board","slot":-1`, false},
		{"external", `"driver":"esphome-board"`, false},
		{"serial-relay", `"unit":1,"slot":0`, false},
	} {
		raw := json.RawMessage(`{"control":{"observation":"not-checked","provider":"` + tc.provider + `",` + tc.fields + `}}`)
		receipt, ok := readControlResult(raw)
		if ok != tc.valid || (ok && (receipt.Control.Slot == nil || *receipt.Control.Slot != 0)) {
			t.Fatalf("unexpected slot receipt validation for %s: %+v (%v)", raw, receipt, ok)
		}
	}
}

func TestNativeControlKeepsInterruptedAndFailedCleanupFenced(t *testing.T) {
	for _, scenario := range []struct {
		name, event, state, outcome, hold string
	}{
		{"clean-preflight", "fail", "failed", "not-issued", ""},
		{"failed-preflight-cleanup", "retain", "failed", "not-issued", "recovery"},
		{"lost-receipt", "issue", "failed", "unknown", "recovery"},
		{"restart-during-preflight", "restart", "interrupted", "not-issued", "recovery"},
		{"restart-after-issue", "issue-restart", "interrupted", "unknown", "recovery"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			conn, req := boardJournalFixture(t)
			req.Kind, req.USBPort = "hardware-reset", ""
			id, change := prepareControlTask(t, conn, req)
			switch scenario.event {
			case "retain", "issue", "issue-restart":
				event := scenario.event
				if event == "issue-restart" {
					event = "issue"
				}
				if changed, err := change(event, "", ""); err != nil || !changed {
					t.Fatalf("transition %q: %v", event, err)
				}
			}
			if scenario.state == "interrupted" {
				if changed, err := RecoverBoard(t.Context(), conn); err != nil || changed != 1 {
					t.Fatalf("hardware restart outcome: %d %v", changed, err)
				}
			} else if changed, err := change("fail", "", ""); err != nil || !changed {
				t.Fatalf("hardware failure not recorded: %v", err)
			}
			assertControlRecord(t, conn, id, scenario.state, scenario.outcome, scenario.hold)
			if scenario.hold == "" {
				return
			}
			var updated float64
			if err := conn.QueryRowContext(t.Context(), "SELECT updated FROM tasks WHERE id=?", id).Scan(&updated); err != nil {
				t.Fatal(err)
			}
			request := manualRecoveryRequest{TaskID: id, Actor: "web", ExpectedUpdated: &updated, Stopped: true, Reason: "confirmed stopped"}
			if changed, err := recoverSupportedOperation(t.Context(), conn, request, false, true); err != nil || !changed {
				t.Fatalf("original hardware hold not recoverable: %v", err)
			}
			assertControlRecord(t, conn, id, scenario.state, scenario.outcome, "")
		})
	}
}

func TestNativeOfflineControlRejectsIdentityConflictAndDoesNotRequireNewLease(t *testing.T) {
	conn, req := boardJournalFixture(t)
	req.Kind, req.USBPort, req.Proof, req.Offline = "hardware-power-on", "", nil, true
	req.ConnectionID = "offline-fixture-connection"
	if _, err := conn.ExecContext(t.Context(), "UPDATE board_input_owners SET state='released'"); err != nil {
		t.Fatal(err)
	}
	id, change := prepareControlTask(t, conn, req)
	if _, err := conn.ExecContext(t.Context(), "INSERT INTO identity_conflicts (serial) VALUES (?)", req.Serial); err != nil {
		t.Fatal(err)
	}
	_, err := change("issue", "", "")
	checkDesktopFailure(t, err, 409)
	assertControlRecord(t, conn, id, "running", "not-issued", "active")
}
