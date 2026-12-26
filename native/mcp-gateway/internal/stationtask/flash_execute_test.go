//go:build decklab_registry_slice

package stationtask

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func flashExecuteFixture(t *testing.T) (*sql.Conn, flashPrepareRequest, string) {
	t.Helper()
	db, req := flashPrepareFixture(t)
	ctx := t.Context()
	for _, stmt := range []string{
		"CREATE TABLE flash_plans(id PRIMARY KEY,actor,serial,digest,document,created,target_id)",
		"CREATE TABLE transfer_artifacts(id PRIMARY KEY,actor,serial,direction,name,size,received,sha256,state,task_id,created,updated)",
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	artifact := strings.Repeat("e", 24)
	req.Action, req.RequestID = "execute-accept", "ordinary-ready-fixture"
	req.PlanID, req.BindingRevision = strings.Repeat("f", 24), 1
	req.Selector = `{"usb_address":7,"port_path":[1,2,3]}`
	req.Details = json.RawMessage(`{"plan":{"writes":[{"kind":"partition"}]},"retain_backup":false,"temporary_snapshot":false}`)
	plan := fmt.Sprintf(`{"actor":"web","serial":%q,"target_id":%q,"target_generation":%q,"binding_revision":1,
		"binding_digest":%q,"requires_prepare":false,"intent":{"artifact_id":%q,"mode":"full","verify":"required","selections":[]},
		"executor_plan":{"writes":[{"kind":"partition"}]},"execution_device":%s,"workspace":null,"source_workspaces":[]}`,
		req.Serial, req.TargetID, req.Generation, strings.Repeat("9", 64), artifact, req.Selector)
	digest := sha256.Sum256([]byte(plan))
	req.PlanDigest = hex.EncodeToString(digest[:])
	if _, err := db.ExecContext(ctx, "INSERT INTO flash_plans VALUES(?,?,?,?,?,?,?)", req.PlanID,
		req.Actor, req.Serial, req.PlanDigest, plan, desktopJournalTime(), req.TargetID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO transfer_artifacts VALUES(?,'web','','upload',
		'fixture.zip',100,100,?,'ready',NULL,0,0)`, artifact, strings.Repeat("5", 64)); err != nil {
		t.Fatal(err)
	}
	return db, req, artifact
}

func TestFlashExecuteReadyPlanClaimsAndVerifiesOriginalAttempt(t *testing.T) {
	db, req, artifact := flashExecuteFixture(t)
	ctx := t.Context()
	invoke := func(action string) flashPrepareReply {
		t.Helper()
		req.Action = action
		reply, err := flashPrepareJournal(ctx, db, req)
		if err != nil {
			t.Fatalf("%s failed: %v", action, err)
		}
		return reply
	}

	reply := invoke("execute-plan")
	var plan map[string]json.RawMessage
	if err := json.Unmarshal(reply.Plan, &plan); err != nil ||
		string(plan["plan_id"]) != fmt.Sprintf("%q", req.PlanID) || len(plan["executor_plan"]) == 0 {
		t.Fatalf("invalid readback %s: %v", reply.Plan, err)
	}
	reply = invoke("execute-accept")
	if reply.TaskID == nil || *reply.TaskID != req.TaskID || reply.Replayed == nil || *reply.Replayed {
		t.Fatalf("wrong admission: %+v", reply)
	}
	req.Action = "execute-issue"
	_, err := flashPrepareJournal(ctx, db, req)
	checkManualRecoveryFailure(t, err, 409, flashExecuteSourceChanged.Detail)

	if _, err := db.ExecContext(ctx, "UPDATE transfer_artifacts SET state='claimed',task_id=? WHERE id=?",
		req.TaskID, artifact); err != nil {
		t.Fatal(err)
	}
	invoke("execute-check")
	invoke("execute-issue")
	_, err = flashPrepareJournal(ctx, db, req)
	checkManualRecoveryFailure(t, err, 409, flashExecuteStale.Detail)

	req.Event = json.RawMessage(`{"event":"command","command":"write a fixture"}`)
	invoke("execute-event")
	req.Details = json.RawMessage(`{"can_skip_verification":true}`)
	invoke("execute-details")
	req.Result = json.RawMessage(`{"ok":true,"write_result":"completed","verify_result":"verified","written_bytes":100}`)
	req.Cleanup = true
	req.Action = "execute-finish"
	_, err = flashPrepareJournal(ctx, db, req)
	checkManualRecoveryFailure(t, err, 409, flashExecuteSourceChanged.Detail)
	if _, err := db.ExecContext(ctx, "UPDATE transfer_artifacts SET state='ready',task_id=NULL WHERE id=?", artifact); err != nil {
		t.Fatal(err)
	}
	invoke("execute-finish")
	after := int64(0)
	read := ReadReceipt(ctx, db, ReceiptQuery{Actor: "web", TaskID: &req.TaskID, TargetID: &req.TargetID, FlashEventsAfter: &after})
	if read.Status != 200 || read.Task == nil || read.Task.State != "completed" || string(read.Task.Outcome) != `"verified"` ||
		read.FlashEvents == nil || len(read.FlashEvents.Events) != 1 {
		t.Fatalf("wrong receipt: %+v", read)
	}
	reply = invoke("execute-match")
	if reply.TaskID == nil || *reply.TaskID != req.TaskID {
		t.Fatalf("request did not retain its original receipt: %+v", reply)
	}
	var holds int
	err = db.QueryRowContext(ctx, "SELECT count(*) FROM flash_resource_holds WHERE task_id=?", req.TaskID).Scan(&holds)
	if err != nil || holds != 0 {
		t.Fatalf("completed operation retained %d holds: %v", holds, err)
	}
}

func TestFlashExecuteSkipRequiresCurrentReadbackAndOriginalUSB(t *testing.T) {
	db, req, artifact := flashExecuteFixture(t)
	ctx := t.Context()
	run := func(action string) error {
		req.Action = action
		_, err := flashPrepareJournal(ctx, db, req)
		return err
	}
	if err := run("execute-accept"); err != nil {
		t.Fatal(err)
	}
	req.Details = json.RawMessage(`{"can_skip_verification":true}`)
	if err := run("execute-details"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "UPDATE transfer_artifacts SET state='claimed',task_id=? WHERE id=?",
		req.TaskID, artifact); err != nil {
		t.Fatal(err)
	}
	if err := run("execute-issue"); err != nil {
		t.Fatal(err)
	}
	checkManualRecoveryFailure(t, run("execute-skip"), 409, flashExecuteStale.Detail)
	req.Progress = json.RawMessage(`{"phase":"verifying-system","done":1,"total":100}`)
	if err := run("execute-progress"); err != nil {
		t.Fatal(err)
	}
	originalGeneration := req.Generation
	req.Generation = "different-usb-generation"
	checkManualRecoveryFailure(t, run("execute-skip"), 409, flashExecuteStale.Detail)
	req.Generation = originalGeneration
	if err := run("execute-skip"); err != nil {
		t.Fatal(err)
	}
	read := ReadReceipt(ctx, db, ReceiptQuery{Actor: "web", TaskID: &req.TaskID})
	if read.Status != 200 || read.Task == nil || read.Task.State != "running" || read.Task.CancelRequested ||
		!strings.Contains(string(read.Task.Flash), `"verify_skip_requested":true`) {
		t.Fatalf("skip request was not recorded on the original running task: %+v", read)
	}
}

func TestFlashExecuteMaintainerCanSkipOnlyOwnReadback(t *testing.T) {
	db, req, artifact := flashExecuteFixture(t)
	ctx := t.Context()
	run := func(action string) error {
		req.Action = action
		_, err := flashPrepareJournal(ctx, db, req)
		return err
	}
	if err := run("execute-accept"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "UPDATE transfer_artifacts SET state='claimed',task_id=? WHERE id=?",
		req.TaskID, artifact); err != nil {
		t.Fatal(err)
	}
	if err := run("execute-issue"); err != nil {
		t.Fatal(err)
	}
	req.Details = json.RawMessage(`{"can_skip_verification":true}`)
	if err := run("execute-details"); err != nil {
		t.Fatal(err)
	}
	req.Progress = json.RawMessage(`{"phase":"verifying-system","done":1,"total":100}`)
	if err := run("execute-progress"); err != nil {
		t.Fatal(err)
	}
	req.Actor, req.Maintainer = "shared-agent/1234567890abcdef", true
	if err := run("execute-skip"); err == nil {
		t.Fatal("maintainer skipped a different actor's flash")
	}
	if _, err := db.ExecContext(ctx, "UPDATE tasks SET actor=? WHERE id=?", req.Actor, req.TaskID); err != nil {
		t.Fatal(err)
	}
	req.Maintainer = false
	checkManualRecoveryFailure(t, run("execute-skip"), 403, "ordinary flash requires a maintainer grant")
	req.Maintainer = true
	serial := req.Serial
	req.Serial = "different-board"
	checkManualRecoveryFailure(t, run("execute-skip"), 409, flashExecuteStale.Detail)
	req.Serial = serial
	if err := run("execute-skip"); err != nil {
		t.Fatal(err)
	}
	read := ReadReceipt(ctx, db, ReceiptQuery{Actor: req.Actor, TaskID: &req.TaskID})
	if read.Status != 200 || read.Task == nil || read.Task.State != "running" ||
		!strings.Contains(string(read.Task.Flash), `"verify_skip_requested_by":"`+req.Actor+`"`) {
		t.Fatalf("maintainer was not recorded on the original readback: %+v", read)
	}
}

func TestFlashExecuteNeverIssuesStaleAndCancelledPlans(t *testing.T) {
	for _, change := range []string{"selector", "generation", "plan", "cancel"} {
		t.Run(change, func(t *testing.T) {
			db, req, artifact := flashExecuteFixture(t)
			ctx := t.Context()
			if _, err := flashPrepareJournal(ctx, db, req); err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(ctx, "UPDATE transfer_artifacts SET state='claimed',task_id=? WHERE id=?",
				req.TaskID, artifact); err != nil {
				t.Fatal(err)
			}
			detail := flashExecuteStale.Detail
			var query string
			var args []any
			switch change {
			case "selector":
				query, args = "UPDATE flash_targets SET document=json_set(document,'$.device.usb_address',8) WHERE id=?", []any{req.TargetID}
			case "generation":
				query, args = "UPDATE flash_targets SET generation=? WHERE id=?", []any{strings.Repeat("1", 24), req.TargetID}
				detail = flashProbeStale.Detail
			case "plan":
				query, args = "UPDATE flash_plans SET document=json_set(document,'$.requires_prepare',json('true')) WHERE id=?", []any{req.PlanID}
			case "cancel":
				var out bytes.Buffer
				command := fmt.Sprintf("{\"version\":1,\"sequence\":1,\"operation\":\"cancel\",\"actor\":\"web\",\"task_id\":%q}\n", req.TaskID)
				if err := ServeBoardRegistry(ctx, strings.NewReader(command), &out, db); err != nil {
					t.Fatal(err)
				}
				var reply registryReply
				if err := json.Unmarshal(out.Bytes(), &reply); err != nil || reply.Status != 200 ||
					reply.Changed == nil || !*reply.Changed {
					t.Fatalf("cancel did not reach native flash: %s", out.String())
				}
				detail = "task cancelled"
			}
			if query != "" {
				if _, err := db.ExecContext(ctx, query, args...); err != nil {
					t.Fatal(err)
				}
			}
			req.Action = "execute-issue"
			_, err := flashPrepareJournal(ctx, db, req)
			checkManualRecoveryFailure(t, err, 409, detail)
			var outcome string
			err = db.QueryRowContext(ctx, "SELECT json_extract(result,'$._task_outcome') FROM tasks WHERE id=?", req.TaskID).Scan(&outcome)
			if err != nil || outcome != "not-issued" {
				t.Fatalf("stale plan changed write state: %s %v", outcome, err)
			}
		})
	}
}

func TestFlashExecuteCasePlanCancellation(t *testing.T) {
	for _, stop := range []string{"before-accept", "before-issue", "runner-lost", "after-issue", "other-actor", "other-request", "other-plan", "other-board"} {
		t.Run(stop, func(t *testing.T) {
			db, req, artifact := flashExecuteFixture(t)
			ctx := t.Context()
			parent := strings.Repeat("8", 24)
			req.RequestID = "case-" + parent + "-3"
			actor, request, plan, serial := req.Actor, req.RequestID, req.PlanID, req.Serial
			switch stop {
			case "other-actor":
				actor = "shared-agent/1234567890abcdef"
			case "other-request":
				request = "case-" + parent + "-4"
			case "other-plan":
				plan = strings.Repeat("7", 24)
			case "other-board":
				serial = "SN-EXAMPLE-2"
			}
			exec := func(stmt string, args ...any) {
				t.Helper()
				if _, err := db.ExecContext(ctx, stmt, args...); err != nil {
					t.Fatal(err)
				}
			}
			result := fmt.Sprintf(`{"_task_outcome":"issued","report":[{"kind":"flash","state":"running",
				"target_id":%q,"target_generation":%q,"plan_id":%q,
				"attempts":[{"channel":"flash","request_id":%q,"status":"submitting"}]}]}`, req.TargetID, req.Generation, plan, request)
			if serial != req.Serial {
				exec("INSERT INTO boards VALUES(?)", serial)
			}
			exec(`INSERT INTO tasks VALUES(?,'case-plan',?,'','running','{}',?,'',1,1,0)`, parent, actor, result)
			exec("INSERT INTO task_board_targets VALUES(?,?)", parent, serial)
			cancel := func() {
				t.Helper()
				changed, err := Schedule(ctx, db, QueueRequest{Operation: "cancel", Requester: actor, TaskID: parent})
				if err != nil || !changed {
					t.Fatalf("could not request parent cancellation: %v", err)
				}
			}
			if stop == "before-accept" {
				cancel()
				_, err := flashPrepareJournal(ctx, db, req)
				checkManualRecoveryFailure(t, err, 409, "task cancelled")
				return
			}
			if _, err := flashPrepareJournal(ctx, db, req); err != nil {
				t.Fatal(err)
			}
			exec("UPDATE transfer_artifacts SET state='claimed',task_id=? WHERE id=?", req.TaskID, artifact)
			switch stop {
			case "runner-lost":
				exec("UPDATE tasks SET state='interrupted' WHERE id=?", parent)
			case "after-issue":
			default:
				cancel()
			}
			// Like diskAttempt.record, the issue call carries only the task ID and actor.
			issue := flashPrepareRequest{Action: "execute-issue", TaskID: req.TaskID, Actor: req.Actor, Proof: req.Proof, Generation: req.Generation}
			_, err := flashPrepareJournal(ctx, db, issue)
			want := "issued"
			if stop == "before-issue" || stop == "runner-lost" {
				want = "not-issued"
				detail := "task cancelled"
				if stop == "runner-lost" {
					detail = flashExecuteStale.Detail
				}
				checkManualRecoveryFailure(t, err, 409, detail)
			} else if err != nil {
				t.Fatal(err)
			}
			if stop == "after-issue" {
				cancel()
				issue.Action = "execute-check"
				if _, err := flashPrepareJournal(ctx, db, issue); err != nil {
					t.Fatalf("parent cancellation interrupted a dispatched write: %v", err)
				}
			}
			var outcome string
			if err := db.QueryRowContext(ctx, "SELECT json_extract(result,'$._task_outcome') FROM tasks WHERE id=?", req.TaskID).Scan(&outcome); err != nil || outcome != want {
				t.Fatalf("got outcome %q, want %q: %v", outcome, want, err)
			}
			reply, err := flashPrepareJournal(ctx, db, req)
			if err != nil || reply.Replayed == nil || !*reply.Replayed || reply.TaskID == nil || *reply.TaskID != req.TaskID {
				t.Fatalf("could not recover original admission after parent stopped: %+v %v", reply, err)
			}
		})
	}
}

func TestFlashExecuteRestartKeepsOriginalUSBAndArtifactUntilRecovery(t *testing.T) {
	for _, dispatched := range []bool{false, true} {
		t.Run(fmt.Sprint(dispatched), func(t *testing.T) {
			db, req, artifact := flashExecuteFixture(t)
			ctx := t.Context()
			if _, err := flashPrepareJournal(ctx, db, req); err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(ctx, "UPDATE transfer_artifacts SET state='claimed',task_id=? WHERE id=?",
				req.TaskID, artifact); err != nil {
				t.Fatal(err)
			}
			outcome, writeResult := "not-issued", "not-started"
			if dispatched {
				req.Action = "execute-issue"
				if _, err := flashPrepareJournal(ctx, db, req); err != nil {
					t.Fatal(err)
				}
				outcome, writeResult = "unknown", "unknown-or-partial"
			}
			count, err := RecoverBoard(ctx, db)
			if err != nil || count != 1 {
				t.Fatalf("restart lost flash: %d %v", count, err)
			}
			var foundOutcome, foundWrite, state string
			var holds int
			err = db.QueryRowContext(ctx, `SELECT t.state,json_extract(t.result,'$._task_outcome'),
				json_extract(t.result,'$.write_result'),(SELECT count(*) FROM flash_resource_holds WHERE task_id=t.id AND state='recovery')
				FROM tasks t WHERE t.id=?`, req.TaskID).Scan(&state, &foundOutcome, &foundWrite, &holds)
			if err != nil || state != "interrupted" || foundOutcome != outcome || foundWrite != writeResult || holds != 3 {
				t.Fatalf("wrong restart evidence: %s %s %s %d %v", state, foundOutcome, foundWrite, holds, err)
			}

			req.Action, req.Attempt, req.Reason, req.Stopped = "execute-recover", req.TaskID, "confirmed fixture stopped", true
			_, err = flashPrepareJournal(ctx, db, req)
			checkManualRecoveryFailure(t, err, 409, flashExecuteSourceChanged.Detail)
			req.Claims = []string{artifact}
			for range 2 {
				if _, err := flashPrepareJournal(ctx, db, req); err != nil {
					t.Fatal(err)
				}
			}
			var confirmations int
			err = db.QueryRowContext(ctx, `SELECT state,(SELECT count(*) FROM flash_resource_holds),
				(SELECT count(*) FROM events WHERE action='flash-recovery-confirmed')
				FROM transfer_artifacts WHERE id=? AND task_id IS NULL`, artifact).Scan(&state, &holds, &confirmations)
			if err != nil || state != "ready" || holds != 0 || confirmations != 1 {
				t.Fatalf("wrong recovery: %s %d %d %v", state, holds, confirmations, err)
			}
		})
	}
}

func TestFlashExecuteRejectsUnconfirmedPlansAndReplaysLegacyReceipt(t *testing.T) {
	ctx := t.Context()
	for _, patch := range []string{
		"'$.requires_prepare',json('true')",
		"'$.executor_plan.ready',json('false')",
		"'$.executor_plan.confirm_after_prepare',json('true')",
		"'$.intent.mode','partitions'",
		"'$.operation','nor-workspace'",
		"'$.selection_task_id','earlier-selection-fixture'",
		"'$.executor_plan.writes',json('[]')",
	} {
		t.Run(patch, func(t *testing.T) {
			db, req, _ := flashExecuteFixture(t)
			var edited string
			if err := db.QueryRowContext(ctx, "UPDATE flash_plans SET document=json_set(document,"+patch+") WHERE id=? RETURNING document",
				req.PlanID).Scan(&edited); err != nil {
				t.Fatal(err)
			}
			digest := sha256.Sum256([]byte(edited))
			req.PlanDigest = hex.EncodeToString(digest[:])
			if _, err := db.ExecContext(ctx, "UPDATE flash_plans SET digest=? WHERE id=?", req.PlanDigest, req.PlanID); err != nil {
				t.Fatal(err)
			}
			_, err := flashPrepareJournal(ctx, db, req)
			checkManualRecoveryFailure(t, err, 409, flashExecuteStale.Detail)
		})
	}

	db, req, _ := flashExecuteFixture(t)
	legacy := strings.Repeat("8", 24)
	if _, err := db.ExecContext(ctx, `INSERT INTO tasks(id,kind,actor,state) VALUES(?,'flash','web','completed')`, legacy); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO flash_details VALUES(?,json_object('plan_id',?,'write_result','completed'),0)",
		legacy, req.PlanID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO flash_requests VALUES('web',?,?,?)", req.RequestID, req.InputDigest, legacy); err != nil {
		t.Fatal(err)
	}
	if reply, err := flashPrepareJournal(ctx, db, req); err != nil || reply.TaskID == nil || *reply.TaskID != legacy ||
		reply.Replayed == nil || !*reply.Replayed {
		t.Fatalf("legacy receipt not replayed: %+v %v", reply, err)
	}
}
