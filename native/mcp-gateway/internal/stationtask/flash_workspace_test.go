//go:build decklab_registry_slice

package stationtask

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestFlashWorkspaceOnlyPublishesOriginalSealedSnapshot(t *testing.T) {
	db, req, artifact := flashExecuteFixture(t)
	ctx := t.Context()
	exec := func(statement string, params ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, statement, params...); err != nil {
			t.Fatal(err)
		}
	}
	req.Action = "execute-accept-workspace"
	req.PlanID, req.PlanDigest = "", ""
	req.Details = json.RawMessage(`{"read_system":true,"temporary_snapshot":true}`)
	exec("UPDATE flash_targets SET document=json_set(document,'$.mode','loader') WHERE id=?", req.TargetID)
	wrong := req
	wrong.Selector = `{"usb_address":8,"port_path":[1,2,3]}`
	_, err := flashPrepareJournal(ctx, db, wrong)
	checkDesktopFailure(t, err, 409)
	call := func(action string) flashPrepareReply {
		t.Helper()
		req.Action = action
		reply, err := flashPrepareJournal(ctx, db, req)
		if err != nil {
			t.Fatalf("%s failed: %v", action, err)
		}
		return reply
	}
	reply := call("execute-accept-workspace")
	if reply.TaskID == nil || *reply.TaskID != req.TaskID || reply.Replayed == nil || *reply.Replayed {
		t.Fatalf("wrong reservation: %+v", reply)
	}
	if replay := call("execute-accept-workspace"); replay.Replayed == nil || !*replay.Replayed {
		t.Fatalf("wrong replay: %+v", replay)
	}
	req.Details = json.RawMessage(`{"workspace":"/tmp/fixture/nor"}`)
	call("execute-details")
	digest, layout := strings.Repeat("5", 64), strings.Repeat("1", 64)
	name := "nor-" + req.TaskID + "-before.bin"
	exec(`UPDATE transfer_artifacts SET actor='web',serial=?,direction='download',name=?,size=8388608,
		received=8388608,state='available', task_id=? WHERE id=?`, req.Serial, name, strings.Repeat("b", 24), artifact)
	req.Action = "execute-workspace-snapshot"
	req.Details = json.RawMessage(fmt.Sprintf(`{"inspection":{"layout_digest":%q,"storages":[
		{"id":"active","size":8388608,"verify":true,"capacity_source":"spacemit-ram-v1"}]},
		"nor_before":{"phase":"before","layout_digest":%q,
		"artifact":{"id":%q,"name":%q,"size":8388608,"sha256":%q,"state":"available"},
		"partitions":[{},{},{},{},{},{}]}}`, layout, layout, artifact, name, digest))
	_, err = flashPrepareJournal(ctx, db, req)
	checkManualRecoveryFailure(t, err, 409, flashExecuteSourceChanged.Detail)
	exec("UPDATE transfer_artifacts SET task_id=? WHERE id=?", req.TaskID, artifact)
	call("execute-workspace-snapshot")
	_, err = flashPrepareJournal(ctx, db, req)
	checkDesktopFailure(t, err, 409)
	var published, outcome string
	err = db.QueryRowContext(ctx, `SELECT json_extract(d.document,'$.nor_before.artifact.sha256'),
		json_extract(t.result,'$._task_outcome') FROM tasks t JOIN flash_details d ON d.task_id=t.id
		WHERE t.id=?`, req.TaskID).Scan(&published, &outcome)
	if err != nil || published != digest || outcome != "not-issued" {
		t.Fatalf("snapshot=%s outcome=%s err=%v", published, outcome, err)
	}
}
