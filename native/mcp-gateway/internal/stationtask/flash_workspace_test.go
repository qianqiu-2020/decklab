//go:build decklab_registry_slice

package stationtask

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// These journal fixtures store native absolute paths without accessing the filesystem.
func fixtureWorkspace(t *testing.T, name string) string {
	t.Helper()
	path, err := filepath.Abs(filepath.Join("fixture", name))
	if err != nil {
		t.Fatal(err)
	}
	return path
}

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
	req.Details = json.RawMessage(fmt.Sprintf(`{"workspace":%q}`, fixtureWorkspace(t, "nor")))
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

func flashWorkspaceBootROMFixture(t *testing.T) (*sql.Conn, flashPrepareRequest, string) {
	t.Helper()
	db, req, artifact := flashExecuteFixture(t)
	req.Action, req.PlanID, req.PlanDigest, req.Details = "execute-accept-workspace", "", "", nil
	req.Selector = `{"usb_address":7,"vendor_id":13852,"port_path":[1,2,3]}`
	if _, err := db.ExecContext(t.Context(), `UPDATE flash_targets SET document=json_set(document,'$.mode','bootrom',
		'$.device',json(?),'$.preparable',json('true'),'$.profile.bootrom_identity',json('{"version-brom":"fixture"}')) WHERE id=?`,
		req.Selector, req.TargetID); err != nil {
		t.Fatal(err)
	}
	return db, req, artifact
}

func workspaceAction(t *testing.T, db *sql.Conn, req flashPrepareRequest, action string) flashPrepareReply {
	t.Helper()
	req.Action = "execute-" + action
	result, err := flashPrepareJournal(t.Context(), db, req)
	if err != nil {
		t.Fatalf("%s: %v", action, err)
	}
	return result
}

func TestFlashWorkspaceBootROMSealsReviewAgainstTheObservedLoader(t *testing.T) {
	db, req, artifact := flashWorkspaceBootROMFixture(t)
	ctx := t.Context()
	original := req.Generation
	workspaceAction(t, db, req, "accept-workspace")
	stale := req
	stale.Action = "execute-workspace-prepare"
	_, err := flashPrepareJournal(ctx, db, stale)
	checkDesktopFailure(t, err, 409)
	req.Details = json.RawMessage(fmt.Sprintf(`{"workspace":%q}`, fixtureWorkspace(t, "nor")))
	workspaceAction(t, db, req, "details")
	workspaceAction(t, db, req, "check")
	workspaceAction(t, db, req, "workspace-prepare")
	workspaceAction(t, db, req, "workspace-checkpoint")
	_, err = flashPrepareJournal(ctx, db, stale)
	checkDesktopFailure(t, err, 409)
	req.Selector = `{"usb_address":8,"vendor_id":13852,"port_path":[2,8]}`
	final := workspaceAction(t, db, req, "workspace-handoff")
	if final.Generation == "" || final.Generation == original {
		t.Fatalf("wrong handoff: %+v", final)
	}
	stale = req
	stale.Action = "execute-check"
	_, err = flashPrepareJournal(ctx, db, stale)
	checkDesktopFailure(t, err, 409)
	req.Generation = final.Generation
	workspaceAction(t, db, req, "check")
	stale = req
	stale.Action = "execute-workspace-snapshot"
	_, err = flashPrepareJournal(ctx, db, stale)
	checkDesktopFailure(t, err, 409)
	stale.Action = "execute-workspace-loader-observation"
	stale.Observation = json.RawMessage(fmt.Sprintf(`{"device":%s,"mode":"loader","supported":true,
		"profile":{"id":"auto-spacemit-gpt-v1","chip_family":"k3","ram_loader_protocol":"stock"},
		"identity":{"serialno":%q,"eeprom-serial":%q}}`, req.Selector, req.Serial, req.Serial))
	_, err = flashPrepareJournal(ctx, db, stale)
	checkDesktopFailure(t, err, 409)
	req.Observation = json.RawMessage(strings.Replace(string(stale.Observation), `"stock"`, `"spacemit-ram-v1"`, 1))
	workspaceAction(t, db, req, "workspace-loader-observation")
	snapshot := ReadReceipt(ctx, db, ReceiptQuery{Actor: req.Actor, TaskID: &req.TaskID})
	if snapshot.Task == nil || !strings.Contains(string(snapshot.Task.Flash), `"prepared_loader_observed":true`) ||
		!strings.Contains(string(snapshot.Task.Flash), `"prepared_target_generation":"`+req.Generation+`"`) {
		t.Fatal("confirmed handoff is not reflected in the original task")
	}
	digest, layout, backup := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 24)
	name := "nor-" + req.TaskID + "-before.bin"
	if _, err := db.ExecContext(ctx, `INSERT INTO transfer_artifacts VALUES (?,'web',?,'download',?,8388608,8388608,?,'available',?,0,0)`,
		backup, req.Serial, name, digest, req.TaskID); err != nil {
		t.Fatal(err)
	}
	req.Details = json.RawMessage(fmt.Sprintf(`{"inspection":{"layout_digest":%q,"storages":[
		{"id":"active","size":8388608,"verify":true,"capacity_source":"spacemit-ram-v1"}]},
		"nor_before":{"phase":"before","layout_digest":%q,"partitions":[{},{},{},{},{},{}],
		"artifact":{"id":%q,"name":%q,"size":8388608,"sha256":%q,"state":"available"}}}`,
		layout, layout, backup, name, digest))
	stale = req
	stale.Action, stale.Generation = "execute-workspace-snapshot", original
	_, err = flashPrepareJournal(ctx, db, stale)
	checkDesktopFailure(t, err, 409)
	workspaceAction(t, db, req, "workspace-snapshot")
	req.LayoutDigest, req.InputDigest = layout, strings.Repeat("2", 64)
	req.Details = json.RawMessage(`{"confirmation_mode":"partitions","payload_candidates":[],"prepared_plan":null}`)
	workspaceAction(t, db, req, "begin-selection")
	req.PlanID = strings.Repeat("6", 24)
	seal := func(boundGeneration, selector string) {
		t.Helper()
		req.PlanDocument = fmt.Sprintf(`{"actor":"web","serial":%q,"target_id":%q,"target_generation":%q,
			"binding_revision":1,"binding_digest":%q,"requires_prepare":false,"selection_task_id":%q,
			"intent":{"artifact_id":%q,"mode":"partitions","verify":"required","selections":[
			    {"storage":"nor","partition":"uboot","artifact_id":%q}]},
			"executor_plan":{"ready":true,"write_layout":false,"writes":[
			    {"kind":"partition","storage":"nor","partition":"uboot"}]},
			"execution_device":%s,"workspace":%q,"source_workspaces":[%q]}`,
			req.Serial, req.TargetID, boundGeneration, req.InputDigest, req.TaskID, artifact, artifact, selector,
			fixtureWorkspace(t, "write"), fixtureWorkspace(t, "nor"))
		hash := sha256.Sum256([]byte(req.PlanDocument))
		req.PlanDigest = hex.EncodeToString(hash[:])
	}
	seal(original, req.Selector)
	req.Action = "execute-selection-plan"
	_, err = flashPrepareJournal(ctx, db, req)
	checkDesktopFailure(t, err, 409)
	seal(req.Generation, `{"usb_address":7,"vendor_id":13852,"port_path":[1,2,3]}`)
	_, err = flashPrepareJournal(ctx, db, req)
	checkDesktopFailure(t, err, 409)
	seal(req.Generation, req.Selector)
	workspaceAction(t, db, req, "selection-plan")
	req.RequestID = "confirm-nor-workspace-fixture"
	req.Details = json.RawMessage(fmt.Sprintf(`{"plan_id":%q,"digest":%q}`, req.PlanID, req.PlanDigest))
	workspaceAction(t, db, req, "select")
	workspaceAction(t, db, req, "issue")
	req.Action = "execute-issue"
	_, err = flashPrepareJournal(ctx, db, req)
	checkDesktopFailure(t, err, 409)
	var anchor, outcome string
	var held int
	err = db.QueryRowContext(ctx, `SELECT r.generation,json_extract(t.result,'$._task_outcome'),
		(SELECT count(*) FROM flash_resource_holds WHERE task_id=t.id) FROM tasks t
		JOIN task_flash_targets r ON r.task_id=t.id WHERE t.id=?`, req.TaskID).Scan(&anchor, &outcome, &held)
	if err != nil || anchor != original || outcome != "issued" || held != 4 {
		t.Fatalf("original history or endpoint holds lost: %s %s %d %v", anchor, outcome, held, err)
	}
}

func TestFlashWorkspaceBootROMRecoveryKeepsBothPortsAndProvesNoWriteWasIssued(t *testing.T) {
	db, req, _ := flashWorkspaceBootROMFixture(t)
	ctx := t.Context()
	workspaceAction(t, db, req, "accept-workspace")
	req.Details = json.RawMessage(fmt.Sprintf(`{"workspace":%q}`, fixtureWorkspace(t, "nor")))
	workspaceAction(t, db, req, "details")
	workspaceAction(t, db, req, "workspace-prepare")
	req.Selector = `{"usb_address":8,"vendor_id":13852,"port_path":[2,8]}`
	final := workspaceAction(t, db, req, "workspace-handoff")
	if count, err := RecoverBoard(ctx, db); err != nil || count != 1 {
		t.Fatalf("startup recovery: %d %v", count, err)
	}
	var held int
	var outcome string
	err := db.QueryRowContext(ctx, `SELECT json_extract(t.result,'$._task_outcome'),
		(SELECT count(*) FROM flash_resource_holds WHERE task_id=t.id AND state='recovery'
		 AND resource IN ('flash-usb:local:1.2.3','flash-usb:local:2.8'))
		FROM tasks t WHERE t.id=?`, req.TaskID).Scan(&outcome, &held)
	if err != nil || held != 2 || outcome != "not-issued" {
		t.Fatalf("wrong interrupted workspace: %d %s %v", held, outcome, err)
	}
	req.Generation, req.Attempt, req.Stopped, req.Reason = final.Generation, req.TaskID, true, "confirmed the original helper stopped"
	workspaceAction(t, db, req, "recover")
	workspaceAction(t, db, req, "recover")
}

func TestK1FlashWorkspaceBindsNORLoaderAndOpenSBIReview(t *testing.T) {
	db, req, _ := flashWorkspaceBootROMFixture(t)
	ctx := t.Context()
	if _, err := db.ExecContext(ctx, `UPDATE flash_targets SET document=json_set(document,'$.profile.chip_family','k1') WHERE id=?`,
		req.TargetID); err != nil {
		t.Fatal(err)
	}
	req.Details = json.RawMessage(`{"read_system":true}`)
	_, err := flashPrepareJournal(ctx, db, req)
	checkDesktopFailure(t, err, 400)
	req.Details = nil
	workspaceAction(t, db, req, "accept-workspace")
	req.Details = json.RawMessage(fmt.Sprintf(`{"workspace":%q}`, fixtureWorkspace(t, "nor")))
	workspaceAction(t, db, req, "details")
	workspaceAction(t, db, req, "workspace-prepare")
	req.Selector = `{"usb_address":8,"vendor_id":13852,"port_path":[2,8]}`
	req.Generation = workspaceAction(t, db, req, "workspace-handoff").Generation
	req.Action = "execute-workspace-loader-observation"
	ready := fmt.Sprintf(`{"device":%s,"mode":"loader","supported":true,
		"profile":{"id":"auto-spacemit-gpt-v1","chip_family":"k1"},
		"identity":{"serialno":%q,"eeprom-serial":%q,"version-bootloader":"U-Boot 2022.10"}}`,
		req.Selector, req.Serial, req.Serial)
	req.Observation = json.RawMessage(ready)
	_, err = flashPrepareJournal(ctx, db, req)
	checkDesktopFailure(t, err, 409)
	req.Observation = json.RawMessage(strings.Replace(ready, "2022.10", "2022.10-decklab-k1-nor", 1))
	workspaceAction(t, db, req, "workspace-loader-observation")

	digest, layout, backup := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 24)
	name := "nor-" + req.TaskID + "-before.bin"
	if _, err := db.ExecContext(ctx, `INSERT INTO transfer_artifacts VALUES (?,'web',?,'download',?,4194304,4194304,?,'available',?,0,0)`,
		backup, req.Serial, name, digest, req.TaskID); err != nil {
		t.Fatal(err)
	}
	snapshot := fmt.Sprintf(`{"inspection":{"layout_digest":%q,"storages":[{"id":"active","size":4194304,
		"verify":true,"capacity_source":"spacemit-ram-v1","partitions":[{"name":"opensbi","offset":458752,"size":196608}]}]},
		"nor_before":{"phase":"before","layout_digest":%q,"partitions":[{"name":"opensbi","offset":458752,"size":196608}],
		"artifact":{"id":%q,"name":%q,"size":4194304,"sha256":%q,"state":"available"}}}`,
		layout, layout, backup, name, digest)
	req.Action = "execute-workspace-snapshot"
	req.Details = json.RawMessage(strings.Replace(snapshot, "458752", "458753", 1))
	_, err = flashPrepareJournal(ctx, db, req)
	checkDesktopFailure(t, err, 409)
	req.Details = json.RawMessage(snapshot)
	workspaceAction(t, db, req, "workspace-snapshot")
	req.LayoutDigest, req.InputDigest = layout, strings.Repeat("2", 64)
	req.Details = json.RawMessage(`{"confirmation_mode":"partitions","payload_candidates":[],"prepared_plan":null}`)
	workspaceAction(t, db, req, "begin-selection")
	req.PlanID = strings.Repeat("6", 24)
	plan := fmt.Sprintf(`{"actor":"web","serial":%q,"target_id":%q,"target_generation":%q,
		"binding_revision":1,"binding_digest":%q,"requires_prepare":false,"selection_task_id":%q,
		"intent":{"artifact_id":%q,"mode":"partitions","verify":"required","selections":[
			{"storage":"active","partition":"opensbi","artifact_id":%q}]},
		"executor_plan":{"ready":true,"write_layout":false,"writes":[{"kind":"partition","storage":"active",
		"partition":"opensbi","target":"opensbi","offset":458752,"capacity":196608,"write_size":136704}]},
		"execution_device":%s,"workspace":%q}`,
		req.Serial, req.TargetID, req.Generation, req.InputDigest, req.TaskID, backup, backup, req.Selector,
		fixtureWorkspace(t, "write"))
	seal := func(raw string) {
		req.PlanDocument = raw
		hash := sha256.Sum256([]byte(raw))
		req.PlanDigest = hex.EncodeToString(hash[:])
	}
	req.Action = "execute-selection-plan"
	for _, change := range [][2]string{
		{`"required"`, `"none"`}, {`"opensbi"`, `"uboot"`}, {`"offset":458752`, `"offset":458753`},
	} {
		seal(strings.ReplaceAll(plan, change[0], change[1]))
		_, err = flashPrepareJournal(ctx, db, req)
		checkDesktopFailure(t, err, 409)
	}
	seal(plan)
	workspaceAction(t, db, req, "selection-plan")
	if row := ReadReceipt(ctx, db, ReceiptQuery{Actor: req.Actor, TaskID: &req.TaskID}); row.Task == nil ||
		!strings.Contains(string(row.Task.Flash), `"k1_nor_only":true`) || string(row.Task.Outcome) != `"not-issued"` {
		t.Fatalf("K1 review should be waiting without any write: %+v", row.Task)
	}
}
