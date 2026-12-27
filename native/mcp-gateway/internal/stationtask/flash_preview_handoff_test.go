//go:build decklab_registry_slice

package stationtask

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func flashBootROMPreviewFixture(t *testing.T) (*sql.Conn, flashPreviewRequest, string) {
	t.Helper()
	db, req, artifact := flashPreviewFixture(t)
	if _, err := db.ExecContext(t.Context(), `UPDATE flash_targets SET document=json_set(document,'$.mode','bootrom',
		'$.preparable',json('true'),'$.profile.bootrom_identity',json('{"version-brom":"fixture"}')) WHERE id=?`, req.TargetID); err != nil {
		t.Fatal(err)
	}
	return db, req, artifact
}

func preparedFlashFixtureObservation(req flashPreviewRequest, selector, serial string) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"mode":"loader","device":%s,"endpoint":"8.7","fingerprint":"stale-fixture",
		"supported":true,"preparable":false,"identity":{"serialno":%q,"eeprom-serial":%q},
		"profile":{"id":"auto-spacemit-gpt-v1","chip_family":"k3"}}`, selector, req.Serial, serial))
}

func sealBootROMFixturePreview(t *testing.T, req *flashPreviewRequest, selector string) {
	t.Helper()
	var private map[string]json.RawMessage
	if err := json.Unmarshal([]byte(req.PlanDocument), &private); err != nil {
		t.Fatal(err)
	}
	private["target_generation"], _ = json.Marshal(req.Generation)
	private["execution_device"] = json.RawMessage(selector)
	encoded, err := json.Marshal(private)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(encoded)
	req.PlanDocument = string(encoded)
	req.Result = json.RawMessage(fmt.Sprintf(`{"ok":true,"requires_prepare":false,"plan":
		{"id":%q,"plan_id":%q,"digest":%q,"binding_revision":1,"target_id":%q,"target_generation":%q}}`,
		req.PlanID, req.PlanID, hex.EncodeToString(digest[:]), req.TargetID, req.Generation))
}

func TestFlashBootROMPreviewRequiresReservedAndObservedLoader(t *testing.T) {
	for _, selector := range []string{
		`{"port_path":[1,2,3],"usb_address":8}`, `{"port_path":[2,2,3],"usb_address":8}`,
		`{"port_path":[2,2,3],"usb_address":8,"usb_serial":"MOCK-BOARD"}`,
	} {
		t.Run(selector, func(t *testing.T) {
			db, req, artifact := flashBootROMPreviewFixture(t)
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
			call("accept")
			original := req.Generation
			before := ReadReceipt(ctx, db, ReceiptQuery{Actor: req.Actor, TaskID: &req.TaskID})
			if before.Task == nil || !strings.Contains(string(before.Task.Flash), `"bootrom_preview":true`) {
				t.Fatal("preview did not expose the original BootROM binding")
			}
			blocked := req
			blocked.Action, blocked.Selector = "handoff", selector
			_, err := flashPreviewJournal(ctx, db, blocked)
			checkManualRecoveryFailure(t, err, 409, flashPreviewStale.Detail)
			call("issue")
			// The descriptor on the new bus can match another registered serial exactly.
			blocked.Serial = strings.ToUpper(req.Serial)
			if _, err = db.ExecContext(ctx, "INSERT INTO boards(serial) VALUES(?)", blocked.Serial); err != nil {
				t.Fatal(err)
			}
			_, err = flashPreviewJournal(ctx, db, blocked)
			checkManualRecoveryFailure(t, err, 409, flashPreviewStale.Detail)
			blocked.Serial = req.Serial
			blocked.Selector = `{"port_path":[2,2,3],"usb_address":8,"usb_serial":"other-board"}`
			_, err = flashPreviewJournal(ctx, db, blocked)
			checkManualRecoveryFailure(t, err, 409, flashPreviewStale.Detail)
			// A simultaneous browser refresh sees the new USB address before the handoff.
			if _, err := commitFlashSnapshot(ctx, db, []flashObservation{{Selector: selector, Mode: "loader"}}); err != nil {
				t.Fatal(err)
			}
			req.Selector = selector
			handoff := call("handoff")
			if handoff.Generation == "" || handoff.Generation == original {
				t.Fatalf("missing new generation: %+v", handoff)
			}
			_, err = flashPreviewJournal(ctx, db, req)
			checkManualRecoveryFailure(t, err, 409, flashPreviewStale.Detail)
			req.Generation = handoff.Generation
			call("check")
			if _, err := db.ExecContext(ctx, "UPDATE transfer_artifacts SET state='claimed',task_id=? WHERE id=?", req.TaskID, artifact); err != nil {
				t.Fatal(err)
			}
			sealBootROMFixturePreview(t, &req, selector)
			req.Action, req.Cleanup = "finish", true
			_, err = flashPreviewJournal(ctx, db, req)
			checkManualRecoveryFailure(t, err, 400, flashPreviewInvalid.Detail)
			req.Observation = preparedFlashFixtureObservation(req, selector, "wrong-eeprom")
			req.Action = "loader-observation"
			_, err = flashPreviewJournal(ctx, db, req)
			checkManualRecoveryFailure(t, err, 409, flashPreviewStale.Detail)
			req.Observation = preparedFlashFixtureObservation(req, selector, req.Serial)
			call("loader-observation")
			call("finish")
			var savedOriginal, savedFinal, serial, endpoint, supported string
			if err := db.QueryRowContext(ctx, `SELECT x.generation,f.generation,f.serial,json_extract(f.document,'$.endpoint'),
				json_extract(f.document,'$.supported') FROM task_flash_targets x JOIN flash_targets f ON f.id=x.target_id WHERE x.task_id=?`,
				req.TaskID).Scan(&savedOriginal, &savedFinal, &serial, &endpoint, &supported); err != nil ||
				savedOriginal != original || savedFinal != handoff.Generation || serial != req.Serial || endpoint == "8.7" || supported != "1" {
				t.Fatalf("bad handoff receipt: %q %q %q %q %q %v", savedOriginal, savedFinal, serial, endpoint, supported, err)
			}
			ready := flashPrepareRequest{Action: "execute-plan", Actor: req.Actor, Serial: req.Serial, TargetID: req.TargetID,
				Generation: handoff.Generation, PlanID: req.PlanID}
			if _, err := flashPrepareJournal(ctx, db, ready); err != nil {
				t.Fatalf("the separately confirmed writer cannot read the final plan: %v", err)
			}
			ready.Generation = original
			_, err = flashPrepareJournal(ctx, db, ready)
			checkDesktopFailure(t, err, 409)
		})
	}
}

func TestFlashBootROMPreviewRejectsOccupiedEndpointAndRetainsBothOnRestart(t *testing.T) {
	ctx := t.Context()
	db, req, _ := flashBootROMPreviewFixture(t)
	if _, err := flashPreviewJournal(ctx, db, req); err != nil {
		t.Fatal(err)
	}
	req.Action = "issue"
	if _, err := flashPreviewJournal(ctx, db, req); err != nil {
		t.Fatal(err)
	}
	req.Action, req.Selector = "handoff", `{"port_path":[2,3],"usb_address":8}`
	for _, address := range []int{9, 8} {
		if _, err := commitFlashSnapshot(ctx, db, []flashObservation{{
			Selector: fmt.Sprintf(`{"port_path":[2,3],"usb_address":%d}`, address), Mode: "loader",
		}}); err != nil {
			t.Fatal(err)
		}
		_, err := flashPreviewJournal(ctx, db, req)
		if address == 9 {
			checkDesktopFailure(t, err, 409)
		} else if err != nil {
			t.Fatal(err)
		}
	}
	count, err := RecoverBoard(ctx, db)
	if err != nil || count != 1 {
		t.Fatalf("restart: %d %v", count, err)
	}
	var held int
	var state, observed string
	if err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM flash_resource_holds WHERE task_id=? AND state='recovery'
		AND resource IN ('flash-usb:local:1.2.3','flash-usb:local:2.3')),t.state,json_extract(t.result,'$._task_outcome')
		FROM tasks t WHERE t.id=?`, req.TaskID, req.TaskID).Scan(&held, &state, &observed); err != nil || held != 2 || state != "interrupted" ||
		observed != "unknown" {
		t.Fatalf("lost held attachments after restart: %d %q %q %v", held, state, observed, err)
	}
	req.Action, req.Attempt, req.Stopped, req.Reason = "recover", req.TaskID, true, "confirmed worker stopped"
	if _, err := flashPreviewJournal(ctx, db, req); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM flash_resource_holds WHERE task_id=?", req.TaskID).Scan(&held); err != nil || held != 0 {
		t.Fatalf("manual recovery did not release both physical ports: %d %v", held, err)
	}
}
