//go:build decklab_registry_slice

package stationtask

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestReadyFullFirmwarePreviewKeepsConfirmationAndCanBeStarted(t *testing.T) {
	db, req, artifact := flashPreviewFixture(t)
	ctx := t.Context()
	var err error
	if err = db.QueryRowContext(ctx, `SELECT json_set(?,'$.executor_plan.ready',json('true'),
		'$.executor_plan.confirm_after_prepare',json('true'))`, req.PlanDocument).Scan(&req.PlanDocument); err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(req.PlanDocument)))
	req.Result = json.RawMessage(fmt.Sprintf(`{"ok":true,"requires_prepare":false,"plan":
		{"id":%q,"plan_id":%q,"digest":%q,"binding_revision":1,"target_id":%q,"target_generation":%q}}`,
		req.PlanID, req.PlanID, digest, req.TargetID, req.Generation))
	if _, err = flashPreviewJournal(ctx, db, req); err != nil {
		t.Fatal(err)
	}
	if _, err = db.ExecContext(ctx, "UPDATE transfer_artifacts SET state='claimed',task_id=? WHERE id=?", req.TaskID, artifact); err != nil {
		t.Fatal(err)
	}
	req.Action = "issue"
	if _, err = flashPreviewJournal(ctx, db, req); err != nil {
		t.Fatal(err)
	}
	req.Action, req.Cleanup = "finish", true
	if _, err = flashPreviewJournal(ctx, db, req); err != nil {
		t.Fatal(err)
	}
	start := flashPrepareRequest{Action: "execute-accept", TaskID: strings.Repeat("8", 24), Actor: req.Actor,
		ClientID: req.ClientID, Serial: req.Serial, TargetID: req.TargetID, Generation: req.Generation,
		BindingRevision: req.BindingRevision, Selector: req.Selector, Proof: req.Proof,
		RequestID: "confirmed-firmware-preview", InputDigest: req.InputDigest, PlanID: req.PlanID,
		PlanDigest: digest, Details: json.RawMessage(`{"plan":{"writes":[{"kind":"partition"}]}}`)}
	if _, err = flashPrepareJournal(ctx, db, start); err != nil {
		t.Fatal(err)
	}
	var state, write string
	if err = db.QueryRowContext(ctx, `SELECT t.state,json_extract(f.document,'$.write_result')
		FROM tasks t JOIN flash_details f ON t.id=f.task_id WHERE t.id=?`, start.TaskID).Scan(&state, &write); err != nil ||
		state != "running" || write != "not-started" {
		t.Fatalf("write ran during admission: %q %q %v", state, write, err)
	}
}

func flashPreviewFixture(t *testing.T) (*sql.Conn, flashPreviewRequest, string) {
	t.Helper()
	db, run, artifact := flashExecuteFixture(t)
	req := flashPreviewRequest{Action: "accept", TaskID: run.TaskID, Actor: run.Actor, ClientID: run.ClientID,
		Serial: run.Serial, TargetID: run.TargetID, Generation: run.Generation, BindingRevision: run.BindingRevision,
		Selector: run.Selector, Proof: run.Proof, RequestID: "ordinary-preview-fixture", InputDigest: run.InputDigest,
		PlanID: strings.Repeat("d", 24)}
	if err := db.QueryRowContext(t.Context(), "SELECT document FROM flash_plans WHERE id=?", run.PlanID).Scan(&req.PlanDocument); err != nil {
		t.Fatal(err)
	}
	req.Result = json.RawMessage(fmt.Sprintf(`{"ok":true,"requires_prepare":false,"plan":
		{"id":%q,"plan_id":%q,"digest":%q,"binding_revision":1,"target_id":%q,"target_generation":%q}}`,
		req.PlanID, req.PlanID, run.PlanDigest, run.TargetID, run.Generation))
	return db, req, artifact
}

func TestFlashPreviewSealsOriginalPlanOnlyAfterLiveCheck(t *testing.T) {
	db, req, artifact := flashPreviewFixture(t)
	ctx := t.Context()
	call := func(action string) flashPreviewReply {
		t.Helper()
		req.Action = action
		reply, err := flashPreviewJournal(ctx, db, req)
		if err != nil {
			t.Fatalf("%s: %v", action, err)
		}
		return reply
	}
	reply := call("accept")
	if reply.TaskID == nil || *reply.TaskID != req.TaskID || reply.Replayed == nil || *reply.Replayed {
		t.Fatalf("wrong acceptance: %+v", reply)
	}
	if reply = call("accept"); reply.Replayed == nil || !*reply.Replayed {
		t.Fatalf("wrong replay: %+v", reply)
	}
	second := req
	second.TaskID, second.RequestID = strings.Repeat("7", 24), "second-preview-fixture"
	_, err := flashPreviewJournal(ctx, db, second)
	checkDesktopFailure(t, err, 423)
	if _, err := db.ExecContext(ctx, "UPDATE transfer_artifacts SET state='claimed',task_id=? WHERE id=?", req.TaskID, artifact); err != nil {
		t.Fatal(err)
	}
	req.Action, req.Cleanup = "finish", true
	_, err = flashPreviewJournal(ctx, db, req)
	checkManualRecoveryFailure(t, err, 400, flashPreviewInvalid.Detail)
	call("issue")
	_, err = flashPreviewJournal(ctx, db, req)
	checkManualRecoveryFailure(t, err, 409, flashPreviewStale.Detail)
	req.Event = json.RawMessage(`{"event":"command","command":"getvar:version-bootloader"}`)
	call("event")
	call("finish")
	var saved string
	if err := db.QueryRowContext(ctx, "SELECT document FROM flash_plans WHERE id=?", req.PlanID).Scan(&saved); err != nil || saved != req.PlanDocument {
		t.Fatalf("incorrectly sealed preview: %v", err)
	}
	var state string
	var holds int
	if err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM flash_resource_holds WHERE task_id=?),
		(SELECT state FROM transfer_artifacts WHERE id=?)`, req.TaskID, artifact).Scan(&holds, &state); err != nil || holds != 0 || state != "ready" {
		t.Fatalf("completion left claims or holds: %d %q %v", holds, state, err)
	}
	after := int64(0)
	read := ReadReceipt(ctx, db, ReceiptQuery{Actor: "web", TaskID: &req.TaskID, TargetID: &req.TargetID, FlashEventsAfter: &after})
	if read.Status != 200 || read.Task == nil || read.Task.State != "completed" || string(read.Task.Outcome) != `"observed"` ||
		read.FlashEvents == nil || len(read.FlashEvents.Events) != 1 {
		t.Fatalf("wrong preview receipt: %+v", read)
	}
}

func TestFlashPreviewMissingReadbackStopsBeforePlan(t *testing.T) {
	db, req, _ := flashPreviewFixture(t)
	ctx := t.Context()
	for _, action := range []string{"accept", "issue", "finish"} {
		req.Action = action
		if action == "finish" {
			req.Cleanup, req.Result, req.Error, req.FailureCode = true, nil, "preview failed", "verify-unavailable"
		}
		if _, err := flashPreviewJournal(ctx, db, req); err != nil {
			t.Fatalf("%s: %v", action, err)
		}
	}
	read := ReadReceipt(ctx, db, ReceiptQuery{Actor: "web", RequestID: &req.RequestID})
	if read.Status != 200 || read.Task == nil || read.Task.State != "failed" ||
		!strings.Contains(read.Task.Error, "未开始刷写") || !strings.Contains(read.Task.Error, "重新预览") ||
		!strings.Contains(string(read.Task.Flash), `"error_code":"verify-unavailable"`) {
		t.Fatalf("missing actionable failure: %+v", read.Task)
	}
	var count int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM flash_plans WHERE id=?", req.PlanID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("unexpected write plan: %d %v", count, err)
	}
}

func TestFlashPreviewFirmwareFailurePreservesDiagnostic(t *testing.T) {
	for _, tc := range []struct{ code, detail string }{
		{"nor-storage-unavailable", "无法核实板载 NOR"},
		{"ec-target-unavailable", "EC 固件"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			db, req, _ := flashPreviewFixture(t)
			ctx := t.Context()
			const diagnostic = "（诊断 123456abcdef）"
			for _, action := range []string{"accept", "issue", "finish"} {
				req.Action = action
				if action == "finish" {
					req.Cleanup, req.Result, req.Error, req.FailureCode = true, nil, "flashing executor reported failure"+diagnostic, tc.code
				}
				if _, err := flashPreviewJournal(ctx, db, req); err != nil {
					t.Fatal(action, err)
				}
			}
			for _, query := range []ReceiptQuery{{Actor: "web", RequestID: &req.RequestID}, {Actor: "web", TaskID: &req.TaskID}} {
				read := ReadReceipt(ctx, db, query)
				if read.Status != 200 || read.Task == nil || read.Task.State != "failed" ||
					!strings.Contains(read.Task.Error, tc.detail) || strings.Count(read.Task.Error, diagnostic) != 1 ||
					!strings.Contains(read.Task.Error, "未开始刷写") || !strings.Contains(string(read.Task.Flash), `"error_code":"`+tc.code+`"`) {
					t.Fatalf("missing preview failure: %+v", read.Task)
				}
			}
			var count int
			if err := db.QueryRowContext(ctx, "SELECT count(*) FROM flash_plans WHERE id=?", req.PlanID).Scan(&count); err != nil || count != 0 {
				t.Fatalf("created %d plans on failed preview: %v", count, err)
			}
		})
	}
}

func TestFlashPreviewCancellationAndRestartRetainOnlyUncertainWork(t *testing.T) {
	for _, mode := range []string{"cancel", "restart before check-plan", "restart during check-plan"} {
		t.Run(mode, func(t *testing.T) {
			db, req, artifact := flashPreviewFixture(t)
			ctx := t.Context()
			if _, err := flashPreviewJournal(ctx, db, req); err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(ctx, "UPDATE transfer_artifacts SET state='claimed',task_id=? WHERE id=?", req.TaskID, artifact); err != nil {
				t.Fatal(err)
			}
			expectedState, expectedOutcome := "interrupted", `"not-issued"`
			if mode == "cancel" {
				if _, err := Schedule(ctx, db, QueueRequest{TaskID: req.TaskID, Requester: "web", Operation: "cancel"}); err != nil {
					t.Fatal(err)
				}
				req.Action = "issue"
				_, err := flashPreviewJournal(ctx, db, req)
				checkManualRecoveryFailure(t, err, 409, "task cancelled")
				req.Action, req.Cleanup, req.Cancelled = "finish", true, true
				if _, err := flashPreviewJournal(ctx, db, req); err != nil {
					t.Fatal(err)
				}
				expectedState = "cancelled"
			} else {
				if mode == "restart during check-plan" {
					req.Action = "issue"
					if _, err := flashPreviewJournal(ctx, db, req); err != nil {
						t.Fatal(err)
					}
					expectedOutcome = `"unknown"`
				}
				if count, err := RecoverBoard(ctx, db); err != nil || count != 1 {
					t.Fatalf("restart: %d %v", count, err)
				}
				var holds int
				if err := db.QueryRowContext(ctx, "SELECT count(*) FROM flash_resource_holds WHERE task_id=? AND state='recovery'", req.TaskID).
					Scan(&holds); err != nil || holds != 3 {
					t.Fatalf("lost recovery holds: %d %v", holds, err)
				}
				req.Action = "claims"
				reply, err := flashPreviewJournal(ctx, db, req)
				if err != nil || reply.Claims == nil || len(*reply.Claims) != 1 || (*reply.Claims)[0] != artifact {
					t.Fatalf("lost recovery claims: %+v %v", reply, err)
				}
				req.Action, req.Attempt, req.Stopped, req.Reason = "recover", req.TaskID, true, "confirmed worker stopped"
				_, err = flashPreviewJournal(ctx, db, req)
				checkManualRecoveryFailure(t, err, 409, flashExecuteSourceChanged.Detail)
				req.Claims = *reply.Claims
				if _, err := flashPreviewJournal(ctx, db, req); err != nil {
					t.Fatal(err)
				}
			}
			read := ReadReceipt(ctx, db, ReceiptQuery{Actor: "web", RequestID: &req.RequestID})
			if read.Status != 200 || read.Task == nil || read.Task.State != expectedState || string(read.Task.Outcome) != expectedOutcome {
				t.Fatalf("wrong terminal receipt: %+v", read)
			}
			var state string
			var plans, holds int
			if err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM flash_plans WHERE id=?),
				(SELECT count(*) FROM flash_resource_holds WHERE task_id=?), (SELECT state FROM transfer_artifacts WHERE id=?)`,
				req.PlanID, req.TaskID, artifact).Scan(&plans, &holds, &state); err != nil || plans != 0 || holds != 0 || state != "ready" {
				t.Fatalf("wrong stopped preview residue: %d %d %q %v", plans, holds, state, err)
			}
		})
	}
}
