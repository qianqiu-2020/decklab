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
	if err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM flash_resource_holds WHERE task_id=? AND resource NOT LIKE 'usb-enum:%'),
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

func ramBootROMFixture(t *testing.T) (*sql.Conn, flashPrepareRequest) {
	t.Helper()
	db, req := ramBootFixture(t)
	if _, err := db.ExecContext(t.Context(), `UPDATE flash_targets SET document=json_remove(json_set(document,
		 '$.mode','bootrom','$.preparable',json('true'),'$.profile.bootrom_identity',json('{"version-brom":"fixture"}')),
		 '$.profile.ram_loader_protocol') WHERE id=?`, req.TargetID); err != nil {
		t.Fatal(err)
	}
	return db, req
}

func ramBootROMNextStage(t *testing.T, db *sql.Conn, req flashPrepareRequest) flashPrepareRequest {
	t.Helper()
	for _, phase := range []string{"accept", "issue", "workspace", "loader-issue"} {
		runRamBootRequest(t, db, req, phase)
	}
	req.Selector = fmt.Sprintf(`{"port_path":[2,4,1],"usb_address":8,"usb_serial":%q}`, req.Serial)
	staged := runRamBootRequest(t, db, req, "handoff")
	if !taskReceiptID.MatchString(staged.Generation) || staged.Generation == req.Generation {
		t.Fatalf("invalid staged USB generation %+v", staged)
	}
	req.Generation = staged.Generation
	return req
}

func TestRAMBootROMRequiresDedicatedLoaderOnVerifiedNewGeneration(t *testing.T) {
	db, original := ramBootROMFixture(t)
	req := ramBootROMNextStage(t, db, original)
	ctx := t.Context()
	wrong := original
	wrong.Action, wrong.Result = "ram-transfer", ramBootFixturePayload(`["/soc/mmc"]`)
	_, err := flashPrepareJournal(ctx, db, wrong)
	checkDesktopFailure(t, err, 409)
	req.Action, req.Result = "ram-transfer", wrong.Result
	_, err = flashPrepareJournal(ctx, db, req)
	checkDesktopFailure(t, err, 409)
	observation := func(serial, protocol string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"mode":"loader","device":%s,"supported":true,"preparable":false,
			"identity":{"serialno":%q,"eeprom-serial":%q},"profile":{"id":"auto-spacemit-gpt-v1",
			"chip_family":"k3","ram_loader_protocol":%q}}`, req.Selector, req.Serial, serial, protocol))
	}
	req.Action = "ram-loader-observation"
	for _, invalid := range []json.RawMessage{observation("another-board", k3ReadyRamProtocol), observation(req.Serial, "stock")} {
		req.Observation = invalid
		_, err = flashPrepareJournal(ctx, db, req)
		checkDesktopFailure(t, err, 409)
	}
	req.Observation = observation(req.Serial, k3ReadyRamProtocol)
	runRamBootRequest(t, db, req, "loader-observation")
	var holds int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM flash_resource_holds WHERE task_id=? AND state='active' AND resource NOT LIKE 'usb-enum:%'`, req.TaskID).
		Scan(&holds); err != nil || holds != 5 {
		t.Fatalf("missing original or prepared USB reservation %d %v", holds, err)
	}
	runRamBootRequest(t, db, req, "transfer")
	req.Cleanup, req.Result = true, json.RawMessage(`{"handoff":"acknowledged"}`)
	runRamBootRequest(t, db, req, "finish")
	var generation, prepared, write string
	if err := db.QueryRowContext(ctx, `SELECT x.generation,json_extract(f.document,'$.prepared_target_generation'),
		json_extract(t.result,'$.write_result') FROM tasks t JOIN flash_details f ON f.task_id=t.id
		JOIN task_flash_targets x ON x.task_id=t.id WHERE t.id=?`, req.TaskID).Scan(&generation, &prepared, &write); err != nil || generation != original.Generation || prepared != req.Generation || write != "not-started" {
		t.Fatalf("wrong RAM metadata %s %s %s %v", generation, prepared, write, err)
	}
}

func TestRAMBootROMRestartKeepsBothEndpointsEvenBeforeOSTransfer(t *testing.T) {
	db, original := ramBootROMFixture(t)
	req := ramBootROMNextStage(t, db, original)
	ctx := t.Context()
	if count, err := RecoverBoard(ctx, db); err != nil || count != 1 {
		t.Fatalf("restart %d %v", count, err)
	}
	var state, outcome, write string
	var holds int
	if err := db.QueryRowContext(ctx, `SELECT state,json_extract(result,'$._task_outcome'),json_extract(result,'$.write_result'),
		(SELECT count(*) FROM flash_resource_holds WHERE task_id=? AND state='recovery') FROM tasks WHERE id=?`, req.TaskID, req.TaskID).
		Scan(&state, &outcome, &write, &holds); err != nil || state != "interrupted" || outcome != "unknown" || write != "not-started" || holds != 5 {
		t.Fatalf("wrong intermediate recovery %s %s %s %d %v", state, outcome, write, holds, err)
	}
	if resumed := runRamBootRequest(t, db, original, "match"); *resumed.TaskID != req.TaskID {
		t.Fatalf("lost original attempt %+v", resumed)
	}
	req.Attempt, req.Stopped, req.Reason = req.TaskID, true, "verified all loader helpers stopped"
	if recovered := runRamBootRequest(t, db, req, "recover"); recovered.Workspace != req.Workspace {
		t.Fatalf("workspace was not retained %+v", recovered)
	}
}

func k1RAMBootROMFixture(t *testing.T) (*sql.Conn, flashPrepareRequest) {
	t.Helper()
	db, req := ramBootROMFixture(t)
	req.Selector = `{"port_path":[1,2,3],"usb_address":7,"vendor_id":13852,"product_id":256}`
	if _, err := db.ExecContext(t.Context(), `UPDATE flash_targets SET document=json_set(document,
		'$.profile.chip_family','k1','$.device',json(?)) WHERE id=?`, req.Selector, req.TargetID); err != nil {
		t.Fatal(err)
	}
	return db, req
}

func k1RAMBootLoaderFixture(t *testing.T, db *sql.Conn, req flashPrepareRequest) flashPrepareRequest {
	t.Helper()
	for _, phase := range []string{"accept", "issue", "workspace", "loader-issue"} {
		runRamBootRequest(t, db, req, phase)
	}
	req.Action = "ram-handoff"
	_, err := flashPrepareJournal(t.Context(), db, req)
	checkDesktopFailure(t, err, 409)
	req.Selector = `{"port_path":[2,2,3],"usb_address":8,"vendor_id":13852,"product_id":256}`
	_, err = flashPrepareJournal(t.Context(), db, req)
	checkDesktopFailure(t, err, 409)
	req.Selector = `{"port_path":[1,2,3],"usb_address":8,"vendor_id":13852,"product_id":256}`
	if _, err := commitFlashSnapshot(t.Context(), db, []flashObservation{{Selector: req.Selector, Mode: "loader"}}); err != nil {
		t.Fatal(err)
	}
	staged := runRamBootRequest(t, db, req, "handoff")
	if !taskReceiptID.MatchString(staged.Generation) || staged.Generation == req.Generation {
		t.Fatalf("invalid same-port USB generation %+v", staged)
	}
	req.Generation = staged.Generation
	runRamBootRequest(t, db, req, "check")
	return req
}

func k1RAMBootObservation(req flashPrepareRequest, serial, model, protocol string, memory int64) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"device":%s,"protocol":%q,"board":{"serial":%q,"model":%q,"ram_bytes":%d}}`,
		req.Selector, protocol, serial, model, memory))
}

func k1RAMBootPayload(memory, minimum int64) json.RawMessage {
	image := strings.Repeat("5", 64)
	return json.RawMessage(fmt.Sprintf(`{"image_sha256":%q,"board_model":%q,"chip":"k1","architecture":"riscv64",
		"ram_bytes":%d,"estimated_min_ram_bytes":%d,"disabled_device_tree_nodes":["/soc/mmc"],
		"files":{"Image":{"size":18,"sha256":%q},"board.dtb":{"size":18,"sha256":%q},"initrd.img":{"size":18,"sha256":%q}}}`,
		image, k1RAMBootModel, memory, minimum, image, image, image))
}

func TestK1RAMBootGatesTransferOnExactSamePortLoaderAndScopedProof(t *testing.T) {
	db, original := k1RAMBootROMFixture(t)
	req := k1RAMBootLoaderFixture(t, db, original)
	ctx := t.Context()
	req.Action, req.Result = "ram-transfer", k1RAMBootPayload(k1RAMBootBytes, 5<<30)
	_, err := flashPrepareJournal(ctx, db, req)
	checkDesktopFailure(t, err, 409)

	req.Action = "ram-loader-observation"
	for _, observation := range []json.RawMessage{
		k1RAMBootObservation(original, req.Serial, k1RAMBootModel, k1RAMBootProtocol, k1RAMBootBytes),
		k1RAMBootObservation(req, "another-board", k1RAMBootModel, k1RAMBootProtocol, k1RAMBootBytes),
		k1RAMBootObservation(req, req.Serial, ramBootModel, k1RAMBootProtocol, k1RAMBootBytes),
		k1RAMBootObservation(req, req.Serial, k1RAMBootModel, k3ReadyRamProtocol, k1RAMBootBytes),
		k1RAMBootObservation(req, req.Serial, k1RAMBootModel, k1RAMBootProtocol, 8<<30),
	} {
		req.Observation = observation
		_, err := flashPrepareJournal(ctx, db, req)
		checkDesktopFailure(t, err, 409)
	}
	req.Observation = k1RAMBootObservation(req, req.Serial, k1RAMBootModel, k1RAMBootProtocol, k1RAMBootBytes)
	runRamBootRequest(t, db, req, "loader-observation")
	_, err = flashPrepareJournal(ctx, db, req)
	checkDesktopFailure(t, err, 409)
	runRamBootRequest(t, db, req, "check")

	req.Action = "ram-transfer"
	for _, payload := range []json.RawMessage{
		ramBootFixturePayload(`["/soc/mmc"]`),
		k1RAMBootPayload(8<<30, 5<<30),
		k1RAMBootPayload(k1RAMBootBytes, k1RAMBootBytes+1),
	} {
		req.Result = payload
		_, err := flashPrepareJournal(ctx, db, req)
		checkDesktopFailure(t, err, 409)
	}
	req.Result = k1RAMBootPayload(k1RAMBootBytes, 5<<30)
	runRamBootRequest(t, db, req, "transfer")
	_, err = flashPrepareJournal(ctx, db, req)
	checkDesktopFailure(t, err, 409)
	req.Cleanup, req.Result = true, json.RawMessage(`{"handoff":"acknowledged"}`)
	runRamBootRequest(t, db, req, "finish")

	var originalGeneration, activeGeneration, state, write, protocol string
	var supported bool
	var holds int
	if err := db.QueryRowContext(ctx, `SELECT x.generation,y.generation,t.state,json_extract(t.result,'$.write_result'),
		json_extract(f.document,'$.k1_ram_loader.protocol'),json_extract(y.document,'$.supported'),
		(SELECT count(*) FROM flash_resource_holds WHERE task_id=t.id)
		FROM tasks t JOIN flash_details f ON f.task_id=t.id JOIN task_flash_targets x ON x.task_id=t.id
		JOIN flash_targets y ON y.id=x.target_id WHERE t.id=?`, req.TaskID).Scan(&originalGeneration, &activeGeneration,
		&state, &write, &protocol, &supported, &holds); err != nil || originalGeneration != original.Generation ||
		activeGeneration != req.Generation || state != "completed" || write != "not-started" || protocol != k1RAMBootProtocol ||
		supported || holds != 0 {
		t.Fatalf("incorrect K1 receipt %q %q %q %q %q %v %d: %v", originalGeneration, activeGeneration,
			state, write, protocol, supported, holds, err)
	}
	req.Action, req.RequestID, req.TaskID = "ram-accept", "another-k1-admission", strings.Repeat("7", 24)
	_, err = flashPrepareJournal(ctx, db, req)
	checkDesktopFailure(t, err, 409)
}

func TestK1RAMBootSelectorChangeStopsTransferAndRestartRetainsHold(t *testing.T) {
	db, original := k1RAMBootROMFixture(t)
	req := k1RAMBootLoaderFixture(t, db, original)
	ctx := t.Context()
	req.Observation = k1RAMBootObservation(req, req.Serial, k1RAMBootModel, k1RAMBootProtocol, k1RAMBootBytes)
	runRamBootRequest(t, db, req, "loader-observation")
	if _, err := db.ExecContext(ctx, `UPDATE flash_targets SET document=json_set(document,'$.device.usb_address',9)
		WHERE id=?`, req.TargetID); err != nil {
		t.Fatal(err)
	}
	req.Action, req.Result = "ram-transfer", k1RAMBootPayload(k1RAMBootBytes, 5<<30)
	_, err := flashPrepareJournal(ctx, db, req)
	checkDesktopFailure(t, err, 409)
	if count, err := RecoverBoard(ctx, db); err != nil || count != 1 {
		t.Fatalf("restart %d %v", count, err)
	}
	var state, artifactState, outcome string
	var holds int
	if err := db.QueryRowContext(ctx, `SELECT t.state,a.state,json_extract(t.result,'$._task_outcome'),
		(SELECT count(*) FROM flash_resource_holds WHERE task_id=t.id AND state='recovery')
		FROM tasks t JOIN transfer_artifacts a ON a.task_id=t.id WHERE t.id=?`, req.TaskID).
		Scan(&state, &artifactState, &outcome, &holds); err != nil || state != "interrupted" || artifactState != "claimed" ||
		outcome != "unknown" || holds != 4 {
		t.Fatalf("incorrect K1 recovery state %q %q %q %d: %v", state, artifactState, outcome, holds, err)
	}
	if match := runRamBootRequest(t, db, original, "match"); match.TaskID == nil || *match.TaskID != req.TaskID {
		t.Fatalf("original K1 attempt not found: %+v", match)
	}
	req.Attempt, req.Stopped, req.Reason = req.TaskID, true, "confirmed interrupted K1 RAM helper stopped"
	runRamBootRequest(t, db, req, "recover")
}
