//go:build decklab_registry_slice

package stationtask

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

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
