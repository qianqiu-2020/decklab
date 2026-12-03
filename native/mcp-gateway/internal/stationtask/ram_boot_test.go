//go:build decklab_registry_slice

package stationtask

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func ramBootFixture(t *testing.T) (*sql.Conn, flashPrepareRequest) {
	t.Helper()
	db, req, artifact := flashExecuteFixture(t)
	if _, err := db.ExecContext(t.Context(), `UPDATE flash_targets SET document=json_set(document,'$.mode','loader',
        '$.profile.ram_loader_protocol','spacemit-ram-v1') WHERE id=?`, req.TargetID); err != nil {
		t.Fatal(err)
	}
	req.ArtifactID, req.RequestID = artifact, "native-ram-boot-fixture"
	req.Workspace = "/fixture/cache/plan-abcdefgh"
	return db, req
}

func ramBootFixturePayload(disabled string) json.RawMessage {
	image := strings.Repeat("5", 64)
	return json.RawMessage(fmt.Sprintf(`{"image_sha256":%q,"board_model":%q,"chip":"k3","architecture":"riscv64",
        "disabled_device_tree_nodes":%s,"files":{"Image":{"size":18,"sha256":%q},
        "board.dtb":{"size":18,"sha256":%q},"initrd.img":{"size":18,"sha256":%q}}}`, image, ramBootModel, disabled, image, image, image))
}

func runRamBootRequest(t *testing.T, db *sql.Conn, req flashPrepareRequest, phase string) flashPrepareReply {
	t.Helper()
	req.Action = "ram-" + phase
	reply, err := flashPrepareJournal(t.Context(), db, req)
	if err != nil {
		t.Fatalf("%s: %v", phase, err)
	}
	return reply
}

func TestReadyRAMBootReservesOriginalGenerationAndIssuesOnlyRAMOnce(t *testing.T) {
	db, req := ramBootFixture(t)
	ctx := t.Context()
	accepted := runRamBootRequest(t, db, req, "accept")
	if *accepted.TaskID != req.TaskID || *accepted.Replayed {
		t.Fatalf("bad admission: %+v", accepted)
	}
	replay := runRamBootRequest(t, db, req, "accept")
	if *replay.TaskID != req.TaskID || !*replay.Replayed {
		t.Fatalf("bad replay: %+v", replay)
	}
	alien := req
	alien.Action, alien.Actor = "ram-accept", "agent:test-other-owner"
	_, err := flashPrepareJournal(ctx, db, alien)
	checkDesktopFailure(t, err, 423)
	var holds int
	var state, task string
	if err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM flash_resource_holds WHERE task_id=?),
        state,task_id FROM transfer_artifacts WHERE id=?`, req.TaskID, req.ArtifactID).Scan(&holds, &state, &task); err != nil || holds != 4 || state != "claimed" || task != req.TaskID {
		t.Fatalf("unreserved %d %s %s %v", holds, state, task, err)
	}
	runRamBootRequest(t, db, req, "issue")
	req.Action = "ram-issue"
	_, err = flashPrepareJournal(ctx, db, req)
	checkDesktopFailure(t, err, 409)
	runRamBootRequest(t, db, req, "workspace")
	req.Action, req.Result = "ram-transfer", ramBootFixturePayload("[]")
	_, err = flashPrepareJournal(ctx, db, req)
	checkDesktopFailure(t, err, 409)
	req.Result = ramBootFixturePayload(`["/soc/mmc"]`)
	stale := req
	stale.Generation = strings.Repeat("8", 24)
	_, err = flashPrepareJournal(ctx, db, stale)
	checkDesktopFailure(t, err, 409)
	runRamBootRequest(t, db, req, "transfer")
	_, err = flashPrepareJournal(ctx, db, req)
	checkDesktopFailure(t, err, 409)
	req.Event = json.RawMessage(`{"event":"phase","phase":"ramboot-handoff","done":1,"total":1}`)
	runRamBootRequest(t, db, req, "event")
	if _, err := db.ExecContext(ctx, `UPDATE flash_targets SET present=0 WHERE id=?`, req.TargetID); err != nil {
		t.Fatal(err)
	}
	req.Result, req.Cleanup = json.RawMessage(`{"handoff":"acknowledged","write_result":"verified"}`), true
	runRamBootRequest(t, db, req, "finish")
	var write, boot, outcome string
	if err := db.QueryRowContext(ctx, `SELECT state,json_extract(result,'$.write_result'),json_extract(result,'$.handoff'),
        json_extract(result,'$._task_outcome'),(SELECT count(*) FROM flash_resource_holds WHERE task_id=?) FROM tasks WHERE id=?`,
		req.TaskID, req.TaskID).Scan(&state, &write, &boot, &outcome, &holds); err != nil || state != "completed" || write != "not-started" ||
		boot != "acknowledged" || outcome != "observed" || holds != 0 {
		t.Fatalf("bad final evidence %s %s %s %s %d %v", state, write, boot, outcome, holds, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT state FROM transfer_artifacts WHERE id=?`, req.ArtifactID).Scan(&state); err != nil || state != "ready" {
		t.Fatalf("artifact not released %s %v", state, err)
	}
}

func TestNativeRAMBootRestartKeepsUnknownHandoffAndOriginalClaim(t *testing.T) {
	db, req := ramBootFixture(t)
	ctx := t.Context()
	for _, phase := range []string{"accept", "issue", "workspace"} {
		runRamBootRequest(t, db, req, phase)
	}
	req.Result = ramBootFixturePayload(`["/soc/mmc"]`)
	runRamBootRequest(t, db, req, "transfer")
	if count, err := RecoverBoard(ctx, db); err != nil || count != 1 {
		t.Fatalf("restart %d %v", count, err)
	}
	var state, outcome, write string
	var holds int
	if err := db.QueryRowContext(ctx, `SELECT state,json_extract(result,'$._task_outcome'),json_extract(result,'$.write_result'),
        (SELECT count(*) FROM flash_resource_holds WHERE task_id=? AND state='recovery') FROM tasks WHERE id=?`, req.TaskID, req.TaskID).
		Scan(&state, &outcome, &write, &holds); err != nil || state != "interrupted" || outcome != "unknown" || write != "not-started" || holds != 4 {
		t.Fatalf("bad interrupted receipt %s %s %s %d %v", state, outcome, write, holds, err)
	}
	if original := runRamBootRequest(t, db, req, "match"); *original.TaskID != req.TaskID {
		t.Fatalf("bad replay %+v", original)
	}
	req.Attempt, req.Stopped, req.Reason = req.TaskID, true, "confirmed RAM helper stopped"
	if reply := runRamBootRequest(t, db, req, "recover"); reply.Workspace != req.Workspace {
		t.Fatalf("missing workspace %+v", reply)
	}
	runRamBootRequest(t, db, req, "recover")
	if err := db.QueryRowContext(ctx, `SELECT state,(SELECT count(*) FROM flash_resource_holds WHERE task_id=?)
        FROM transfer_artifacts WHERE id=?`, req.TaskID, req.ArtifactID).Scan(&state, &holds); err != nil || state != "ready" || holds != 0 {
		t.Fatalf("bad recovery %s %d %v", state, holds, err)
	}
}
