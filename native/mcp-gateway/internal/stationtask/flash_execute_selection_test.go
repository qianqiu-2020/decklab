//go:build decklab_registry_slice

package stationtask

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestFlashWorkspaceFullSelectionRequiresConfirmation(t *testing.T) {
	db, req, artifact := flashExecuteFixture(t)
	ctx := t.Context()
	call := func(action string) (flashPrepareReply, error) {
		req.Action = action
		return flashPrepareJournal(ctx, db, req)
	}
	must := func(action string) {
		t.Helper()
		if _, err := call(action); err != nil {
			t.Fatalf("%s: %v", action, err)
		}
	}
	if _, err := db.ExecContext(ctx, "UPDATE flash_targets SET document=json_set(document,'$.mode','loader') WHERE id=?", req.TargetID); err != nil {
		t.Fatal(err)
	}
	req.PlanID, req.PlanDigest, req.Details = "", "", nil
	must("execute-accept-workspace")
	req.Details = json.RawMessage(fmt.Sprintf(`{"workspace":%q}`, fixtureWorkspace(t, "nor")))
	must("execute-details")
	snapshot, layout, binding := strings.Repeat("a", 24), strings.Repeat("1", 64), strings.Repeat("2", 64)
	name, sha := "nor-"+req.TaskID+"-before.bin", strings.Repeat("b", 64)
	if _, err := db.ExecContext(ctx, `INSERT INTO transfer_artifacts
		VALUES (?,'web',?,'download',?,8388608,8388608,?,'available',?,0,0)`,
		snapshot, req.Serial, name, sha, req.TaskID); err != nil {
		t.Fatal(err)
	}
	req.Details = json.RawMessage(fmt.Sprintf(`{"inspection":{"layout_digest":%q,"storages":[
		{"id":"active","size":8388608,"verify":true,"capacity_source":"spacemit-ram-v1"}]},
		"nor_before":{"phase":"before","layout_digest":%q,"partitions":[{},{},{},{},{},{}],
		"artifact":{"id":%q,"name":%q,"size":8388608,"sha256":%q,"state":"available"}}}`,
		layout, layout, snapshot, name, sha))
	must("execute-workspace-snapshot")
	req.LayoutDigest, req.InputDigest = layout, binding
	req.Details = json.RawMessage(`{"confirmation_mode":"partitions","payload_candidates":[],"prepared_plan":null}`)
	must("execute-begin-selection")
	req.PlanID = strings.Repeat("d", 24)
	setPlan := func(ready bool) {
		req.PlanDocument = fmt.Sprintf(`{"actor":"web","serial":%q,"target_id":%q,"target_generation":%q,
			"binding_revision":1,"binding_digest":%q,"requires_prepare":false,"selection_task_id":%q,
			"intent":{"artifact_id":%q,"mode":"full","verify":"required","target_storage":"nvme:0"},
			"executor_plan":{"ready":%t,"confirm_after_prepare":true,"write_layout":true,"writes":[
				{"kind":"layout","storage":"active","partition":"layout"},
				{"kind":"partition","storage":"active","partition":"rootfs"}]},
			"execution_device":%s,"workspace":%q,"source_workspaces":[%q]}`,
			req.Serial, req.TargetID, req.Generation, binding, req.TaskID, artifact, ready, req.Selector,
			fixtureWorkspace(t, "write"), fixtureWorkspace(t, "nor"))
		hash := sha256.Sum256([]byte(req.PlanDocument))
		req.PlanDigest = hex.EncodeToString(hash[:])
	}
	setPlan(false)
	_, err := call("execute-selection-plan")
	checkManualRecoveryFailure(t, err, 409, flashSelectionStale.Detail)
	setPlan(true)
	must("execute-selection-plan")
	_, err = call("execute-issue")
	checkManualRecoveryFailure(t, err, 409, flashExecuteStale.Detail)
	req.RequestID = "confirm-ordinary-full"
	req.Details = json.RawMessage(fmt.Sprintf(`{"plan_id":%q,"digest":%q}`, req.PlanID, req.PlanDigest))
	must("execute-select")
	must("execute-issue")
}

func TestFlashSelectionBindsPlanAndAllSourcesToOriginalWorkspace(t *testing.T) {
	db, req, artifact := flashExecuteFixture(t)
	ctx := t.Context()
	exec := func(statement string, params ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, statement, params...); err != nil {
			t.Fatal(err)
		}
	}
	call := func(action string) (flashPrepareReply, error) {
		t.Helper()
		req.Action = action
		return flashPrepareJournal(ctx, db, req)
	}
	must := func(action string) flashPrepareReply {
		t.Helper()
		reply, err := call(action)
		if err != nil {
			t.Fatalf("%s: %v", action, err)
		}
		return reply
	}
	checkClaims := func(want int) {
		t.Helper()
		var count int
		if err := db.QueryRowContext(ctx, "SELECT count(*) FROM transfer_artifacts WHERE state='claimed' AND task_id=?",
			req.TaskID).Scan(&count); err != nil || count != want {
			t.Fatalf("expected %d claimed uploads, got %d: %v", want, count, err)
		}
	}

	req.PlanID, req.PlanDigest, req.Details = "", "", nil
	exec("UPDATE flash_targets SET document=json_set(document,'$.mode','loader') WHERE id=?", req.TargetID)
	must("execute-accept-workspace")
	req.Details = json.RawMessage(fmt.Sprintf(`{"workspace":%q}`, fixtureWorkspace(t, "nor")))
	must("execute-details")
	snapshot, layout, binding := strings.Repeat("a", 24), strings.Repeat("1", 64), strings.Repeat("2", 64)
	name, sha := "nor-"+req.TaskID+"-before.bin", strings.Repeat("b", 64)
	exec(`INSERT INTO transfer_artifacts VALUES (?,'web',?,'download',?,8388608,8388608,?,'available',?,0,0)`,
		snapshot, req.Serial, name, sha, req.TaskID)
	req.Details = json.RawMessage(fmt.Sprintf(`{"inspection":{"layout_digest":%q,"storages":[
		{"id":"active","size":8388608,"verify":true,"capacity_source":"spacemit-ram-v1"}]},
		"nor_before":{"phase":"before","layout_digest":%q,"partitions":[{},{},{},{},{},{}],
		"artifact":{"id":%q,"name":%q,"size":8388608,"sha256":%q,"state":"available"}}}`,
		layout, layout, snapshot, name, sha))
	must("execute-workspace-snapshot")
	req.LayoutDigest, req.InputDigest = strings.Repeat("3", 64), binding
	req.Details = json.RawMessage(`{"confirmation_mode":"partitions","payload_candidates":[],"prepared_plan":null}`)
	_, err := call("execute-begin-selection")
	checkManualRecoveryFailure(t, err, 409, flashSelectionLayoutChanged.Detail)
	req.LayoutDigest = layout
	if reply := must("execute-begin-selection"); reply.Deadline <= desktopJournalTime() {
		t.Fatalf("wrong selection deadline: %+v", reply)
	}
	_, err = call("execute-issue")
	checkManualRecoveryFailure(t, err, 409, flashExecuteStale.Detail)

	other := strings.Repeat("c", 24)
	req.PlanID = strings.Repeat("d", 24)
	plan := func(secondPartition string) {
		req.PlanDocument = fmt.Sprintf(`{"actor":"web","serial":%q,"target_id":%q,"target_generation":%q,
			"binding_revision":1,"binding_digest":%q,"requires_prepare":false,"selection_task_id":%q,
			"intent":{"artifact_id":%q,"mode":"partitions","verify":"required","selections":[
			    {"storage":"nor","partition":"first","artifact_id":%q},
			    {"storage":"nor","partition":"second","artifact_id":%q}]},
			"executor_plan":{"ready":true,"write_layout":false,"writes":[
			    {"kind":"partition","storage":"nor","partition":"first"},
			    {"kind":"partition","storage":"nor","partition":%q}]},
			"execution_device":%s,"workspace":%q,"source_workspaces":[%q]}`,
			req.Serial, req.TargetID, req.Generation, binding, req.TaskID, artifact, artifact, other, secondPartition, req.Selector,
			fixtureWorkspace(t, "write"), fixtureWorkspace(t, "nor"))
		hash := sha256.Sum256([]byte(req.PlanDocument))
		req.PlanDigest = hex.EncodeToString(hash[:])
	}
	plan("wrong")
	_, err = call("execute-selection-plan")
	checkManualRecoveryFailure(t, err, 409, flashSelectionLayoutChanged.Detail)
	plan("second")
	must("execute-selection-plan")
	if reply := must("execute-selection-load"); len(reply.Plan) == 0 {
		t.Fatalf("selection missing from plan readback: %+v", reply)
	}
	req.RequestID = "confirm-ordinary-partitions"
	req.Details = json.RawMessage(fmt.Sprintf(`{"plan_id":%q,"digest":%q}`, req.PlanID, req.PlanDigest))
	_, err = call("execute-select")
	checkManualRecoveryFailure(t, err, 409, flashExecuteSourceChanged.Detail)
	checkClaims(0)
	exec(`INSERT INTO transfer_artifacts VALUES (?,'web','','upload','other.img',100,100,?,'ready',NULL,0,0)`, other, sha)
	public := req.Details
	req.Details = json.RawMessage(`{"plan_id":"wrong","digest":"wrong"}`)
	_, err = call("execute-select")
	checkManualRecoveryFailure(t, err, 400, flashExecuteInvalid.Detail)
	checkClaims(0)
	req.Details = public
	must("execute-select")
	checkClaims(2)
	must("execute-issue")
	must("execute-select")
	req.RequestID = "different-confirm-request"
	_, err = call("execute-select")
	checkManualRecoveryFailure(t, err, 409, flashSelectionAlreadySubmitted.Detail)
	var events int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM events WHERE action='flash-start' AND detail=?", req.TaskID).Scan(&events); err != nil || events != 1 {
		t.Fatalf("expected one write dispatch after confirmation, got %d: %v", events, err)
	}
}
