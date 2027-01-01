//go:build decklab_registry_slice

package stationtask

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationcases"
)

func TestPlanImageUsesLastAttemptOnSelectedBoard(t *testing.T) {
	db, req, artifact := flashExecuteFixture(t)
	ctx := t.Context()
	exec := func(stmt string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, stmt, args...); err != nil {
			t.Fatal(err)
		}
	}
	issue := func(action string) {
		t.Helper()
		req.Action = action
		if _, e := flashPrepareJournal(ctx, db, req); e != nil {
			t.Fatal(action, e)
		}
	}
	digest := strings.Repeat("5", 64)
	plan := fmt.Sprintf(`{"artifact":{"name":"debian.img","sha256":%q,"id":%q},"artifact_id":%q,
		"mode":"full","physical_storage":"mmc:2","target_id":%q,"target_generation":%q,"board_serial":%q,"plan_id":%q,"digest":%q,
		"writes":[{"storage":"mmc:2","partition":"rootfs","kind":"partition","sha256":%q}],
		"payload_metadata":[
		{"storage":"mmc:2","partition":"rootfs","sha256":%q,"content":{"os":{"id":"debian","version_id":"13"},"kernels":[{"release":"6.12.1+example","source":"kernel-banner"}]}},
		{"storage":"nor","partition":"rootfs","sha256":%q,"content":{"os":{"id":"debian","version_id":"12"}}},
		{"storage":"mmc:2","partition":"rootfs","sha256":%q,"content":{"os":{"id":"debian","version_id":"11"}}}] }`,
		digest, artifact, artifact, req.TargetID, req.Generation, req.Serial, req.PlanID, req.PlanDigest, digest, digest, digest, strings.Repeat("4", 64))
	req.Details = json.RawMessage(`{"plan":` + plan + `,"retain_backup":false,"temporary_snapshot":false}`)
	issue("execute-accept")
	exec("UPDATE transfer_artifacts SET state='claimed',task_id=? WHERE id=?", req.TaskID, artifact)
	issue("execute-issue")
	exec("UPDATE transfer_artifacts SET state='ready',task_id=NULL WHERE id=?", artifact)
	req.Cleanup = true
	req.Result = json.RawMessage(`{"ok":true,"write_result":"completed","verify_result":"verified","system_os":"debian"}`)
	issue("execute-finish")
	original, err := latestPlanImage(ctx, db, req.Serial)
	if err != nil || original == nil || original.TaskID != req.TaskID || original.SystemDisk != "mmc:2" || original.SHA256 != digest || original.VersionID != "13" || original.Kernel != "6.12.1+example" || original.CaseID != "" {
		t.Fatalf("unexpected system receipt: %v %+v", err, original)
	}
	if other, err := latestPlanImage(ctx, db, "OTHER"); err != nil || other != nil {
		t.Fatal("foreign board", other, err)
	}
	raw, _ := json.Marshal(stationcases.StepPlan{Name: "Check", Steps: []stationcases.PlanStep{{Kind: "check", Systems: []string{"debian"}, Channels: []string{"adb"}, ImageTaskID: req.TaskID}}})
	p := PlanAdmission{Serial: req.Serial, Definition: raw, Steps: 1}
	check := func(linked bool) {
		t.Helper()
		item, err := latestPlanImage(ctx, db, req.Serial)
		if err != nil || (item != nil) != linked || linked && *item != *original {
			t.Fatal("incorrect latest write", item, err)
		}
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		err = checkPlanInputs(ctx, tx, p)
		if linked && err != nil {
			t.Fatal(err)
		}
		if !linked {
			if e, ok := err.(*QueueFailure); !ok || e.Status != 409 {
				t.Fatal("stale plan admitted", err)
			}
		}
	}
	check(true)
	// The NOR table can be part of the OS archive, with no distinct firmware ID.
	var originalDoc string
	if err := db.QueryRowContext(ctx, "SELECT document FROM flash_details WHERE task_id=?", req.TaskID).Scan(&originalDoc); err != nil {
		t.Fatal(err)
	}
	parts := fmt.Sprintf(`[{"label":"Firmware","id":%q,"sha256":%q},{"label":"OS","id":%q,"sha256":%q}]`, artifact, digest, artifact, digest)
	exec(`UPDATE flash_details SET document=json_set(document,'$.plan.image_type','bundle','$.plan.firmware_table','partition_4M.json',
	    '$.plan.components',json(?),'$.component_results',json('{"nor":{"write_result":"completed"},"system":{"write_result":"completed"}}')) WHERE task_id=?`, parts, req.TaskID)
	if item, e := latestPlanImage(ctx, db, req.Serial); e != nil || item == nil || item.FirmwareSHA256 != digest || item.SHA256 != digest || item.CaseID != "" {
		t.Fatal("same-archive system and firmware were not bound", item, e)
	}
	exec(`UPDATE flash_details SET document=json_set(document,'$.plan.components[0].sha256',?) WHERE task_id=?`, strings.Repeat("3", 64), req.TaskID)
	check(false)
	exec(`UPDATE flash_details SET document=json_remove(?, '$.plan.artifact.id','$.plan.artifact_id') WHERE task_id=?`, originalDoc, req.TaskID)
	check(false)
	exec("UPDATE flash_details SET document=? WHERE task_id=?", originalDoc, req.TaskID)
	exec(`UPDATE flash_details SET document=json_set(document,'$.plan.target_generation',?) WHERE task_id=?`, strings.Repeat("6", 24), req.TaskID)
	check(false)
	exec(`UPDATE flash_details SET document=json_set(document,'$.plan.target_generation',?,'$.system_os','bianbu') WHERE task_id=?`, req.Generation, req.TaskID)
	check(false)
	exec(`UPDATE flash_details SET document=json_set(document,'$.system_os','debian','$.plan.mode','partitions') WHERE task_id=?`, req.TaskID)
	check(false)
	exec(`UPDATE flash_details SET document=json_set(document,'$.plan.mode','full') WHERE task_id=?`, req.TaskID)
	other := strings.Repeat("8", 24)
	exec(`INSERT INTO tasks SELECT ?,'flash',actor,'','failed','{}','{}','',created+1,updated+1,0 FROM tasks WHERE id=?`, other, req.TaskID)
	exec("INSERT INTO task_board_targets VALUES(?,?)", other, req.Serial)
	exec(`INSERT INTO flash_details(task_id,document) VALUES(?, '{"write_result":"not-started"}')`, other)
	check(true)
	exec("UPDATE tasks SET state='running' WHERE id=?", other)
	check(false)
	exec("UPDATE tasks SET state='failed' WHERE id=?", other)
	exec(`UPDATE flash_details SET document='{"write_result":"unknown-or-partial"}' WHERE task_id=?`, other)
	check(false)
	exec(`UPDATE flash_details SET document='{"requested_media":"card","write_result":"completed"}' WHERE task_id=?`, other)
	check(true)
}
