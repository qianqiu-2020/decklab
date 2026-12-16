//go:build decklab_registry_slice

package stationtask

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func boardJournalFixture(t *testing.T) (*sql.Conn, boardAdmission) {
	t.Helper()
	conn, request := boardLeaseFixture(t)
	if _, err := conn.ExecContext(t.Context(), `CREATE TABLE flash_details(
		task_id TEXT PRIMARY KEY REFERENCES tasks(id),document TEXT,next_event INTEGER)`); err != nil {
		t.Fatal(err)
	}
	lease, err := mutateBoardLease(t.Context(), conn, request)
	if err != nil || lease.ExecutionLease == nil {
		t.Fatalf("could not take the board lease: %v", err)
	}
	return conn, boardAdmission{desktopAdmission: desktopAdmission{Actor: request.Actor, ClientID: request.ClientID,
		Serial: request.Serial, ConnectionID: request.ConnectionID, RequestID: "board-task-fixture", InputDigest: strings.Repeat("d", 64),
		Limit: 4}, Kind: adbBoardTask, USBPort: "1-2.3", Proof: lease.ExecutionLease}
}

func claimBoardJournalTask(t *testing.T, conn *sql.Conn, admission boardAdmission) string {
	t.Helper()
	started, err := acceptBoard(t.Context(), conn, admission)
	if err != nil || started.Replayed || !taskReceiptID.MatchString(started.TaskID) {
		t.Fatalf("could not accept the board task: %+v %v", started, err)
	}
	claim := QueueRequest{TaskID: started.TaskID, Operation: "claim", TracksOutcome: true}
	if changed, err := Schedule(t.Context(), conn, claim); err != nil || !changed {
		t.Fatalf("could not claim the board task: %v", err)
	}
	return started.TaskID
}

const runningBoardResult = `{"cleanup_confirmed":false,"adb_receipt":{"command":"printf fixture","state":"running","usb_port":"1-2.3","stdout":"","stderr":"","exit_code":null}}`
const exitedBoardResult = `{"cleanup_confirmed":true,"adb_receipt":{"command":"printf fixture","state":"exited","usb_port":"1-2.3","stdout":"fixture","stderr":"","exit_code":0,"stdout_truncated_bytes":9007199254740993}}`

func TestBoardLoginSource(t *testing.T) {
	for _, source := range []string{"key", "saved", "profile", "job", "other"} {
		for _, kind := range []string{"ssh_receipt", "adb_receipt"} {
			raw := fmt.Sprintf(`{%q:{"command":"true","state":"auth-failed","login_source":%q}}`, kind, source)
			result, err := readBoardResult(json.RawMessage(raw))
			valid := kind == "ssh_receipt" && source != "other"
			if (err == nil) != valid || valid && result.receipt.LoginSource != source {
				t.Fatalf("unexpected %s source %q: %v", kind, source, err)
			}
		}
	}
}

func TestSSHBoardJournalBindsIdentityAndPreservesOriginalDispatch(t *testing.T) {
	for _, link := range []struct{ name, port, transport string }{
		{"adb", "1-2.3", `"42"`}, {"uart", "", `null`},
	} {
		t.Run(link.name, func(t *testing.T) {
			conn, admission := boardJournalFixture(t)
			admission.Kind, admission.USBPort = sshBoardTask, link.port
			id := claimBoardJournalTask(t, conn, admission)
			result := func(state, channel, receiptTransport string, offset int, clean bool) json.RawMessage {
				exit := "null"
				if clean {
					exit = "7"
				}
				return json.RawMessage(fmt.Sprintf(`{"cleanup_confirmed":%t,"ssh_receipt":{
					"command":"printf fixture","state":%q,"usb_port":%q,"identity_channel":%q,"login_source":"profile",
					"transport_id":%s,"serial_window":{"connection_id":%q,"start_off":%d},
					"stdout":"fixture","stderr":"stderr","exit_code":%s,"ssh_exit_code":%s}}`,
					clean, state, link.port, channel, receiptTransport, admission.ConnectionID, offset, exit, exit))
			}
			issue := boardTransition{desktopTransition: desktopTransition{TaskID: id, Event: "issue",
				Result: result("running", "unknown", link.transport, 12, false)}, Proof: admission.Proof}
			_, err := changeBoard(t.Context(), conn, issue)
			checkDesktopFailure(t, err, 400)
			issue.Result = result("running", link.name, link.transport, 12, false)
			if changed, err := changeBoard(t.Context(), conn, issue); err != nil || !changed {
				t.Fatalf("verified SSH dispatch was refused: %t %v", changed, err)
			}
			_, err = changeBoard(t.Context(), conn, issue)
			checkDesktopFailure(t, err, 409)
			update := boardTransition{desktopTransition: desktopTransition{TaskID: id, Event: "update", Outcome: "observed",
				Result: result("exited", link.name, link.transport, 13, true)}}
			_, err = changeBoard(t.Context(), conn, update)
			checkDesktopFailure(t, err, 409)
			update.Result = result("exited", link.name, link.transport, 12, true)
			wrongLogin := update
			wrongLogin.Result = bytes.Replace(update.Result, []byte(`"profile"`), []byte(`"job"`), 1)
			_, err = changeBoard(t.Context(), conn, wrongLogin)
			checkDesktopFailure(t, err, 409)
			if changed, err := changeBoard(t.Context(), conn, update); err != nil || !changed {
				t.Fatalf("verified SSH exit was refused: %t %v", changed, err)
			}
			update.Event, update.Outcome = "complete", ""
			if changed, err := changeBoard(t.Context(), conn, update); err != nil || !changed {
				t.Fatalf("SSH completion was not recorded: %t %v", changed, err)
			}
			var state, outcome string
			var exit, holds int
			err = conn.QueryRowContext(t.Context(), `SELECT state, json_extract(result,'$._task_outcome'),
				json_extract(result,'$.ssh_receipt.ssh_exit_code'), (SELECT count(*) FROM flash_resource_holds)
				FROM tasks WHERE id=?`, id).Scan(&state, &outcome, &exit, &holds)
			if err != nil || state != "completed" || outcome != "observed" || exit != 7 || holds != 0 {
				t.Fatalf("wrong persisted SSH receipt: %s %s %d %d %v", state, outcome, exit, holds, err)
			}
		})
	}
}

func TestBoardJournalAdmitsAndCompletesUnderOriginalLease(t *testing.T) {
	conn, admission := boardJournalFixture(t)
	withoutProof := admission
	withoutProof.Proof = nil
	_, err := acceptBoard(t.Context(), conn, withoutProof)
	checkDesktopFailure(t, err, 423)
	id := claimBoardJournalTask(t, conn, admission)

	parallel := admission
	parallel.RequestID = "parallel-request"
	_, err = acceptBoard(t.Context(), conn, parallel)
	checkDesktopFailure(t, err, 423)
	lookup := boardRequestMatch{Actor: admission.Actor, RequestID: admission.RequestID, InputDigest: admission.InputDigest}
	matched, err := matchBoardRequest(t.Context(), conn, lookup)
	if err != nil || matched == nil || *matched != id {
		t.Fatalf("original request not found: %v %v", matched, err)
	}
	lookup.InputDigest = strings.Repeat("e", 64)
	_, err = matchBoardRequest(t.Context(), conn, lookup)
	checkDesktopFailure(t, err, 409)
	lookup.Actor = "other-actor"
	if found, err := matchBoardRequest(t.Context(), conn, lookup); err != nil || found != nil {
		t.Fatalf("a different actor could see the request: %v %v", found, err)
	}

	// BoardCommand saves the original lease inside adb_receipt on every step.
	checking := `{"adb_receipt":{"command":"printf fixture","state":"checking","usb_port":"1-2.3","stdout":"","stderr":"","exit_code":null}}`
	withLease := func(receipt, lease string) json.RawMessage {
		return json.RawMessage(strings.Replace(receipt, `"adb_receipt":{`, `"adb_receipt":{"reservation_id":"`+lease+`",`, 1))
	}
	update := boardTransition{desktopTransition: desktopTransition{TaskID: id, Event: "update",
		Result: withLease(checking, strings.Repeat("0", 32))}}
	_, err = changeBoard(t.Context(), conn, update)
	checkDesktopFailure(t, err, 409)
	update.Result = withLease(checking, admission.Proof.ID)
	if changed, err := changeBoard(t.Context(), conn, update); err != nil || !changed {
		t.Fatalf("checking receipt did not persist: %v", err)
	}

	incorrect := *admission.Proof
	incorrect.Token = strings.Repeat("0", 43)
	issue := boardTransition{desktopTransition: desktopTransition{TaskID: id, Event: "issue", Result: withLease(runningBoardResult, admission.Proof.ID)},
		Proof: &incorrect}
	_, err = changeBoard(t.Context(), conn, issue)
	checkDesktopFailure(t, err, 423)
	issue.Proof = admission.Proof
	if changed, err := changeBoard(t.Context(), conn, issue); err != nil || !changed {
		t.Fatalf("dispatch did not persist: %v", err)
	}
	_, err = changeBoard(t.Context(), conn, issue)
	checkDesktopFailure(t, err, 409)
	complete := boardTransition{desktopTransition: desktopTransition{TaskID: id, Event: "complete", Result: withLease(exitedBoardResult, admission.Proof.ID)}}
	_, err = changeBoard(t.Context(), conn, complete)
	checkDesktopFailure(t, err, 409)
	update = complete
	update.Event, update.Outcome = "update", "observed"
	if changed, err := changeBoard(t.Context(), conn, update); err != nil || !changed {
		t.Fatalf("exit receipt did not persist: %v", err)
	}
	if changed, err := changeBoard(t.Context(), conn, complete); err != nil || !changed {
		t.Fatalf("completion did not persist: %v", err)
	}
	var state, raw, details string
	var holds, taskCount, targetCount int
	err = conn.QueryRowContext(t.Context(), `SELECT state,result,document,
		(SELECT count(*) FROM flash_resource_holds),(SELECT count(*) FROM tasks),(SELECT count(*) FROM task_board_targets)
		FROM tasks JOIN flash_details ON task_id=id WHERE id=?`, id).Scan(&state, &raw, &details, &holds, &taskCount, &targetCount)
	if err != nil || state != "completed" || !strings.Contains(raw, `"_task_outcome":"observed"`) ||
		!strings.Contains(raw, "9007199254740993") || holds != 0 || taskCount != 1 || targetCount != 1 {
		t.Fatalf("atomic completion receipt mismatch: state=%s holds=%d tasks=%d targets=%d error=%v", state, holds, taskCount, targetCount, err)
	}
	if strings.Contains(raw, admission.Proof.Token) || strings.Contains(details, admission.Proof.Token) {
		t.Fatal("private lease proof was persisted")
	}
}

func TestBoardJournalChecksWindowsBindingAgainstRecordedSerial(t *testing.T) {
	conn, admission := boardJournalFixture(t)
	const binding = "win-a3d892a174bc1c987aeb6b2af15f6b78" // sha256("mock-board")[:16]
	wrong := "win-" + strings.Repeat("0", 32)
	admission.USBPort = wrong
	_, err := acceptBoard(t.Context(), conn, admission)
	checkDesktopFailure(t, err, 400)
	admission.USBPort = binding
	id := claimBoardJournalTask(t, conn, admission)

	setBinding := func(port string) {
		t.Helper()
		if _, err := conn.ExecContext(t.Context(),
			"UPDATE flash_details SET document=json_set(document,'$.usb_port',?) WHERE task_id=?", port, id); err != nil {
			t.Fatal(err)
		}
	}
	setBinding(wrong)
	issue := boardTransition{desktopTransition: desktopTransition{TaskID: id, Event: "issue",
		Result: json.RawMessage(strings.Replace(runningBoardResult, "1-2.3", binding, 1))}, Proof: admission.Proof}
	_, err = changeBoard(t.Context(), conn, issue)
	checkDesktopFailure(t, err, 409)
	_, err = RecoverBoard(t.Context(), conn)
	checkDesktopFailure(t, err, 409)
	var holds int
	if err := conn.QueryRowContext(t.Context(), "SELECT count(*) FROM flash_resource_holds WHERE task_id=?", id).
		Scan(&holds); err != nil || holds != 2 {
		t.Fatalf("invalid Windows binding released task holds: %d %v", holds, err)
	}
	setBinding(binding)
	if changed, err := changeBoard(t.Context(), conn, issue); err != nil || !changed {
		t.Fatalf("accepted Windows binding did not dispatch: %v", err)
	}
	if count, err := RecoverBoard(t.Context(), conn); err != nil || count != 1 {
		t.Fatalf("accepted Windows binding did not recover: %d %v", count, err)
	}
}

func TestBoardJournalRejectsExpiryBeforeDispatchAndRetainsUnconfirmedHolds(t *testing.T) {
	for _, issued := range []bool{false, true} {
		t.Run(fmt.Sprintf("issued=%t", issued), func(t *testing.T) {
			conn, admission := boardJournalFixture(t)
			id := claimBoardJournalTask(t, conn, admission)
			issue := boardTransition{desktopTransition: desktopTransition{TaskID: id, Event: "issue",
				Result: json.RawMessage(runningBoardResult)}, Proof: admission.Proof}
			if !issued {
				if _, err := conn.ExecContext(t.Context(), "UPDATE board_input_owners SET expires=0"); err != nil {
					t.Fatal(err)
				}
				_, err := changeBoard(t.Context(), conn, issue)
				checkDesktopFailure(t, err, 423)
				var lease string
				if err := conn.QueryRowContext(t.Context(), "SELECT state FROM board_input_owners").Scan(&lease); err != nil || lease != "recovery" {
					t.Fatalf("denied dispatch did not fence expired lease: %s %v", lease, err)
				}
			} else if changed, err := changeBoard(t.Context(), conn, issue); err != nil || !changed {
				t.Fatalf("could not persist dispatch: %v", err)
			}
			fail := boardTransition{desktopTransition: desktopTransition{TaskID: id, Event: "fail",
				Entered: true, Error: "provider error could contain private data"}}
			if changed, err := changeBoard(t.Context(), conn, fail); err != nil || !changed {
				t.Fatalf("failure did not persist: %v", err)
			}
			var outcome, message string
			var recovery int
			err := conn.QueryRowContext(t.Context(), `SELECT json_extract(result,'$._task_outcome'), error,
				(SELECT count(*) FROM flash_resource_holds WHERE state='recovery') FROM tasks WHERE id=?`, id).
				Scan(&outcome, &message, &recovery)
			wantOutcome, wantHolds := "not-issued", 0
			if issued {
				wantOutcome, wantHolds = "unknown", 2
			}
			if err != nil || outcome != wantOutcome || message != "board command failed" || recovery != wantHolds {
				t.Fatalf("failure and cleanup evidence mismatch: %s %s %d %v", outcome, message, recovery, err)
			}
		})
	}
}

func TestBoardJournalRecoversItsOwnInterruptedWorkAfterRefusingForeignTask(t *testing.T) {
	conn, admission := boardJournalFixture(t)
	id := claimBoardJournalTask(t, conn, admission)
	issue := boardTransition{desktopTransition: desktopTransition{TaskID: id, Event: "issue", Result: json.RawMessage(runningBoardResult)},
		Proof: admission.Proof}
	if _, err := changeBoard(t.Context(), conn, issue); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(t.Context(), "INSERT INTO tasks (id,kind,state) VALUES ('foreign-task','flash','queued')"); err != nil {
		t.Fatal(err)
	}
	_, err := RecoverBoard(t.Context(), conn)
	checkDesktopFailure(t, err, 409)
	var lease string
	if err := conn.QueryRowContext(t.Context(), "SELECT state FROM board_input_owners").Scan(&lease); err != nil || lease != "active" {
		t.Fatalf("foreign pending row caused partial recovery: %v", err)
	}
	if _, err := conn.ExecContext(t.Context(), "UPDATE tasks SET state='interrupted' WHERE id='foreign-task'"); err != nil {
		t.Fatal(err)
	}
	if n, err := RecoverBoard(t.Context(), conn); err != nil || n != 1 {
		t.Fatalf("boot recovery failed: %d %v", n, err)
	}
	var state, outcome string
	var holds int
	err = conn.QueryRowContext(t.Context(), `SELECT state,json_extract(result,'$._task_outcome'),
		(SELECT state FROM board_input_owners),(SELECT count(*) FROM flash_resource_holds WHERE state='recovery')
		FROM tasks WHERE id=?`, id).Scan(&state, &outcome, &lease, &holds)
	if err != nil || state != "interrupted" || outcome != "unknown" || lease != "recovery" || holds != 2 {
		t.Fatalf("unexpected recovery: %s %s %s %d %v", state, outcome, lease, holds, err)
	}
}

func TestBoardRegistryWireReturnsExplicitMissingRequestAndLimitsLegacyMode(t *testing.T) {
	conn, admission := boardJournalFixture(t)
	match := fmt.Sprintf(`{"version":1,"sequence":1,"operation":"match-board-request","actor":%q,"request_id":%q,"input_digest":%q}`,
		admission.Actor, admission.RequestID, admission.InputDigest)
	var wired bytes.Buffer
	if err := ServeBoardRegistry(t.Context(), strings.NewReader(match+"\n"), &wired, conn); err != nil ||
		!strings.Contains(wired.String(), `"status":200`) || !strings.Contains(wired.String(), `"task_id":null`) {
		t.Fatalf("missing request reply: %q %v", &wired, err)
	}
	wired.Reset()
	if err := ServeRegistry(t.Context(), strings.NewReader(match+"\n"), &wired, conn); err != nil ||
		!strings.Contains(wired.String(), `"status":400`) || strings.Contains(wired.String(), `"task_id"`) {
		t.Fatalf("legacy mode exposed a board command: %q %v", &wired, err)
	}
}

func TestStationRegistryFencesOverlappingTasksAndRecoversBothKinds(t *testing.T) {
	conn, a := boardJournalFixture(t)
	ctx := t.Context()
	desktop := a.desktopAdmission
	desktop.RequestID = "desktop-on-adb-board"
	active, err := acceptDesktopTask(ctx, conn, desktop, true)
	if err != nil {
		t.Fatal(err)
	}
	_, err = acceptBoard(ctx, conn, a)
	checkDesktopFailure(t, err, 423)
	if changed, err := Schedule(ctx, conn, QueueRequest{
		TaskID: active.TaskID, Operation: "cancel", Requester: a.Actor,
	}); err != nil || !changed {
		t.Fatalf("cancel queued desktop task: %v", err)
	}
	boardID := claimBoardJournalTask(t, conn, a)
	if _, err := changeBoard(ctx, conn, boardTransition{
		desktopTransition: desktopTransition{TaskID: boardID, Event: "issue", Result: json.RawMessage(runningBoardResult)},
		Proof:             a.Proof,
	}); err != nil {
		t.Fatal(err)
	}
	desktop.RequestID = "desktop-during-adb"
	_, err = acceptDesktopTask(ctx, conn, desktop, true)
	checkDesktopFailure(t, err, 423)

	// The registry may serve a second board while the ADB command owns the first.
	if _, err := conn.ExecContext(ctx, "INSERT INTO boards VALUES ('desktop-board')"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, "INSERT INTO connection_identities VALUES ('desktop-connection','desktop-board')"); err != nil {
		t.Fatal(err)
	}
	desktop.Serial, desktop.ConnectionID = "desktop-board", "desktop-connection"
	running, err := acceptDesktopTask(ctx, conn, desktop, true)
	if err != nil {
		t.Fatal(err)
	}
	if changed, err := Schedule(ctx, conn, QueueRequest{
		TaskID: running.TaskID, Operation: "claim", TracksOutcome: true,
	}); err != nil || !changed {
		t.Fatalf("claim desktop task: %v", err)
	}
	if _, err := changeDesktopTask(ctx, conn, desktopTransition{TaskID: running.TaskID, Event: "issue"}, true); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, "INSERT INTO tasks (id,kind,state) VALUES ('foreign-task','flash','queued')"); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		"CREATE TABLE sessions(sid TEXT PRIMARY KEY,status TEXT,ended REAL,completed INTEGER)",
		"INSERT INTO sessions VALUES('adb-pending','open',NULL,NULL),('adb-observed','open',NULL,1),('ssh-history','closed',9,0)",
	} {
		if _, err := conn.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	_, err = RecoverStation(ctx, conn)
	checkDesktopFailure(t, err, 409)
	var open int
	if err := conn.QueryRowContext(ctx, "SELECT count(*) FROM sessions WHERE ended IS NULL").Scan(&open); err != nil || open != 2 {
		t.Fatalf("rejected startup changed the previous terminal history: %d %v", open, err)
	}
	for _, id := range []string{boardID, running.TaskID} {
		var state string
		if err := conn.QueryRowContext(ctx, "SELECT state FROM tasks WHERE id=?", id).Scan(&state); err != nil || state != "running" {
			t.Fatalf("rejected startup changed %s: %s %v", id, state, err)
		}
	}
	if _, err := conn.ExecContext(ctx, "UPDATE tasks SET state='interrupted' WHERE id='foreign-task'"); err != nil {
		t.Fatal(err)
	}
	if n, err := RecoverStation(ctx, conn); err != nil || n != 2 {
		t.Fatalf("mixed recovery: %d %v", n, err)
	}
	for _, row := range []struct {
		id, status string
		ended      float64
	}{{"adb-pending", "interrupted", 0}, {"adb-observed", "completed", 0}, {"ssh-history", "closed", 9}} {
		var status string
		var ended float64
		err := conn.QueryRowContext(ctx, "SELECT status,ended FROM sessions WHERE sid=?", row.id).Scan(&status, &ended)
		if err != nil || status != row.status || (row.ended > 0 && ended != row.ended) || ended <= 0 {
			t.Fatalf("wrong terminal recovery for %s: %s %f %v", row.id, status, ended, err)
		}
	}
	for _, id := range []string{boardID, running.TaskID} {
		var state, outcome string
		if err := conn.QueryRowContext(ctx, "SELECT state,json_extract(result,'$._task_outcome') FROM tasks WHERE id=?", id).
			Scan(&state, &outcome); err != nil || state != "interrupted" || outcome != "unknown" {
			t.Fatalf("wrong recovered receipt for %s: %s %s %v", id, state, outcome, err)
		}
	}
	var holds int
	if err := conn.QueryRowContext(ctx, "SELECT count(*) FROM flash_resource_holds WHERE task_id=? AND state='recovery'", boardID).
		Scan(&holds); err != nil || holds != 2 {
		t.Fatalf("board recovery holds were lost: %d %v", holds, err)
	}
}

func TestStationActivityIncludesDurableWorkWithoutADeviceView(t *testing.T) {
	conn, _ := boardJournalFixture(t)
	ctx := t.Context()
	for _, query := range []string{
		"INSERT INTO tasks (id,kind,state) VALUES ('0123456789abcdef01234567','flash','interrupted')",
		"INSERT INTO flash_resource_holds VALUES ('usb:offline','0123456789abcdef01234567','recovery',1)",
		"UPDATE board_input_owners SET state='recovery'",
		"INSERT INTO tasks (id,kind,state) VALUES ('pending','desktop-input','queued')",
	} {
		if _, err := conn.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	var output bytes.Buffer
	input := strings.NewReader("{\"version\":1,\"sequence\":1,\"operation\":\"station-activity\"}\n")
	if err := ServeStationRegistry(ctx, input, &output, conn); err != nil {
		t.Fatal(err)
	}
	var reply registryReply
	want := stationActivity{ActiveTasks: true, ResourceHolds: true, BoardInputLeases: true, BlockingTaskID: "0123456789abcdef01234567"}
	if err := json.Unmarshal(output.Bytes(), &reply); err != nil || reply.Status != 200 ||
		reply.Activity == nil || *reply.Activity != want {
		t.Fatalf("registry omitted persisted activity: %s (%v)", output.Bytes(), err)
	}
	for _, query := range []string{
		"UPDATE tasks SET state='interrupted' WHERE id='pending'",
		"DELETE FROM flash_resource_holds",
		"UPDATE board_input_owners SET state='released'",
	} {
		if _, err := conn.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	if activity, err := readStationActivity(ctx, conn); err != nil || activity != (stationActivity{}) {
		t.Fatalf("history and released leases blocked an idle station: %+v %v", activity, err)
	}
}

func TestRestartHandoffFencesInterruptedBoardLease(t *testing.T) {
	ctx := t.Context()
	conn, a := boardJournalFixture(t)
	id := claimBoardJournalTask(t, conn, a)
	if n, err := recoverStationTasks(ctx, conn, false, map[string]bool{a.Serial: true}); err != nil || n != 1 {
		t.Fatal("recovery", n, err)
	}
	var task, owner string
	if err := conn.QueryRowContext(ctx, "SELECT t.state,b.state FROM tasks t,board_input_owners b WHERE t.id=? AND b.serial=?", id, a.Serial).Scan(&task, &owner); err != nil || task != "interrupted" || owner != "recovery" {
		t.Fatal("interrupted board must remain fenced even when task cleanup removes its holds", task, owner, err)
	}
}
