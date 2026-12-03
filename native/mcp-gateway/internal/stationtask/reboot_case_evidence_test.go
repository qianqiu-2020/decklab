//go:build decklab_registry_slice

package stationtask

import (
	"encoding/json"
	"fmt"
	"testing"
)

func TestRegistryRebootMaintainsVerifiedMediaAndNewUARTBinding(t *testing.T) {
	ctx := t.Context()
	conn, admission := boardJournalFixture(t)
	if _, err := conn.ExecContext(ctx, "ALTER TABLE connection_identities ADD COLUMN identified REAL DEFAULT 0"); err != nil {
		t.Fatal(err)
	}
	const boot, reboot = "12345678-1234-1234-1234-123456789abc", "22345678-1234-1234-1234-123456789abc"
	const newUART, staleUART = "mock-fresh-uart", "mock-historical-uart"
	if _, err := conn.ExecContext(ctx, "INSERT INTO connection_identities VALUES (?,?,0)", staleUART, admission.Serial); err != nil {
		t.Fatal(err)
	}
	media := rebootMedia{Model: "SpacemiT K3 Pico-ITX", Firmware: "fixture", Disk: "TY7B-128",
		RootUUID: "32345678-1234-1234-1234-123456789abc", ESP: "42345678-1234-1234-1234-123456789abc",
		Entry: "/UFS(0)/HD(42345678-1234-1234-1234-123456789abc)"}
	admission.Kind = shellBoardTask
	admission.CaseRun = &shellCaseAttempt{ID: rebootCaseID, Rounds: 2, Builtin: true}
	id := claimBoardJournalTask(t, conn, admission)
	change := func(event string, round int, state, issueBoot, connection string, observed *rebootObservation) (bool, error) {
		t.Helper()
		preflight, err := json.Marshal(media)
		if err != nil {
			t.Fatal(err)
		}
		proof, err := json.Marshal(observed)
		if err != nil {
			t.Fatal(err)
		}
		data := json.RawMessage(fmt.Sprintf(`{"case":"reboot-aging","in_flight":%d,"service":"decklab-case-%s-%d",
			"adb_receipt":{"command":"reboot fixture","reboot_boot":%q,"reboot_media":%s,"round":%d,
			"usb_port":%q,"state":%q,"transport_id":"23","serial_window":{"connection_id":%q,"start_off":12}},
			"reboot_observation":%s}`, round, id, round, issueBoot, preflight, round, admission.USBPort, state, connection, proof))
		req := boardTransition{desktopTransition: desktopTransition{TaskID: id, Event: event, Result: data}, ShellCase: true}
		if event == "issue" {
			req.Proof = admission.Proof
		}
		return changeBoard(ctx, conn, req)
	}
	if ok, err := change("issue", 1, "running", boot, admission.ConnectionID, nil); err != nil || !ok {
		t.Fatalf("initial dispatch: %t, %v", ok, err)
	}
	if _, err := conn.ExecContext(ctx, "INSERT INTO connection_identities VALUES (?,?,?)",
		newUART, admission.Serial, desktopJournalTime()); err != nil {
		t.Fatal(err)
	}
	observation := &rebootObservation{Serial: admission.Serial, USBPort: admission.USBPort, BootID: reboot,
		Media: media, UARTBefore: admission.ConnectionID, UARTAfter: staleUART, Issued: true, NOR: true}
	_, err := change("observed", 1, "unconfirmed", boot, admission.ConnectionID, observation)
	checkDesktopFailure(t, err, 409)
	observation.UARTAfter, observation.Media.Firmware = newUART, "wrong firmware"
	_, err = change("observed", 1, "unconfirmed", boot, admission.ConnectionID, observation)
	checkDesktopFailure(t, err, 409)
	observation.Media, observation.USBPort = media, "1-2.9"
	_, err = change("observed", 1, "unconfirmed", boot, admission.ConnectionID, observation)
	checkDesktopFailure(t, err, 409)
	observation.USBPort = admission.USBPort
	if ok, err := change("observed", 1, "unconfirmed", boot, admission.ConnectionID, observation); err != nil || !ok {
		t.Fatalf("confirmed new boot after transport loss: %t, %v", ok, err)
	}
	_, err = change("issue", 2, "running", reboot, admission.ConnectionID, nil)
	checkDesktopFailure(t, err, 409)
	_, err = change("issue", 2, "running", boot, newUART, nil)
	checkDesktopFailure(t, err, 409)
	if ok, err := change("issue", 2, "running", reboot, newUART, nil); err != nil || !ok {
		t.Fatalf("dispatch after confirmed handoff: %t, %v", ok, err)
	}
	if count, err := RecoverBoard(ctx, conn); err != nil || count != 1 {
		t.Fatalf("restart before any proof of second reboot: %d, %v", count, err)
	}
	var holds int
	var target string
	if err := conn.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM flash_resource_holds WHERE task_id=? AND state='recovery'), connection_id
			FROM task_targets WHERE task_id=?`, id, id).Scan(&holds, &target); err != nil {
		t.Fatal(err)
	}
	replay, err := acceptBoard(ctx, conn, admission)
	if holds != 2 || target != admission.ConnectionID || err != nil || !replay.Replayed || replay.TaskID != id {
		t.Fatalf("restart changed task identity or authorized a repeat dispatch: %d %q %+v %v", holds, target, replay, err)
	}
}
