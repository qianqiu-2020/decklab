//go:build decklab_registry_slice

package stationtask

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

const (
	driverPreflight = `{"control":{"provider":"serial-driver","observation":"not-checked","driver":"meter","slot":0,"unit":255,"driver_action":"read-current"}}`
	driverAck       = `{"control":{"provider":"serial-driver","observation":"not-checked","driver":"meter","slot":0,"unit":255,"driver_action":"read-current","acknowledged":true},"control_result":"acknowledged"}`
	driverReading   = `"reading":{"value":"-0.01200E+03","unit":"mA"}`
	driverDone      = `{"control":{"provider":"serial-driver","observation":"not-checked","driver":"meter","slot":0,"unit":255,"driver_action":"read-current","acknowledged":true},"control_result":"acknowledged","action":"driver","ok":true,"provider":"serial-driver","driver":"meter","slot":0,"unit":255,"duration_ms":21,` + driverReading + `}`
)

func TestSerialDriverTaskRetainsOriginalDispatchAndReading(t *testing.T) {
	conn, req := boardJournalFixture(t)
	req.Kind, req.USBPort = "hardware-driver", ""
	ctx := t.Context()
	if _, err := conn.ExecContext(ctx, "ALTER TABLE task_flash_targets ADD COLUMN generation TEXT"); err != nil {
		t.Fatal(err)
	}
	missing := req
	missing.Proof = nil
	_, err := acceptBoard(ctx, conn, missing)
	checkDesktopFailure(t, err, 423)
	id, change := prepareControlTaskWithReceipt(t, conn, req, driverPreflight)
	conflict := req
	conflict.RequestID = "attempt-another-action"
	_, err = acceptBoard(ctx, conn, conflict)
	checkDesktopFailure(t, err, 423)
	access := boardLeaseRequest{Action: "serial-access", Actor: "service", Serial: req.Serial}
	_, err = mutateBoardLease(ctx, conn, access)
	checkDesktopFailure(t, err, 423)
	access.TaskID = id
	if _, err = mutateBoardLease(ctx, conn, access); err != nil {
		t.Fatalf("runner cannot access its own hold: %v", err)
	}
	_, err = change("update", driverAck, "acknowledged")
	checkDesktopFailure(t, err, 400)
	if changed, err := change("issue", "", ""); err != nil || !changed {
		t.Fatalf("dispatch failed: %v", err)
	}
	_, err = change("issue", "", "")
	checkDesktopFailure(t, err, 409)
	_, err = change("complete", driverDone, "")
	checkDesktopFailure(t, err, 409)
	for _, mismatch := range [][2]string{
		{"read-current", "other-action"}, {"meter", "other-controller"}, {`"slot":0`, `"slot":1`}, {`"unit":255`, `"unit":1`},
	} {
		_, err = change("update", strings.Replace(driverAck, mismatch[0], mismatch[1], 1), "acknowledged")
		checkDesktopFailure(t, err, 409)
	}
	if changed, err := change("update", driverAck, "acknowledged"); err != nil || !changed {
		t.Fatalf("acknowledgement lost: %v", err)
	}
	_, err = change("update", driverDone, "")
	checkDesktopFailure(t, err, 400)
	if changed, err := change("complete", driverDone, ""); err != nil || !changed {
		t.Fatalf("completion failed: %v", err)
	}
	assertControlRecord(t, conn, id, "completed", "acknowledged", "")
	replay, err := acceptBoard(ctx, conn, req)
	if err != nil || !replay.Replayed || replay.TaskID != id {
		t.Fatalf("controller request not replayed: %+v, %v", replay, err)
	}
	read := ReadReceipt(ctx, conn, ReceiptQuery{Actor: req.Actor, RequestID: &req.RequestID})
	if read.Status != 200 || read.Task == nil || read.Task.ID != id || !strings.Contains(string(read.Task.Result), driverReading) ||
		!strings.Contains(string(read.Task.Result), `"driver_action":"read-current"`) {
		t.Fatalf("lost original reading: %+v", read)
	}
	req.InputDigest = strings.Repeat("b", 64)
	_, err = acceptBoard(ctx, conn, req)
	checkDesktopFailure(t, err, 409)
	base := t.TempDir()
	checkDesktopFailure(t, initKey(ctx, conn, base, filepath.Join(base, "key")), 503)
}

func TestSerialDriverInterruptedRequestKeepsBoardFenced(t *testing.T) {
	conn, req := boardJournalFixture(t)
	req.Kind, req.USBPort = "hardware-driver", ""
	id, change := prepareControlTaskWithReceipt(t, conn, req, driverPreflight)
	if changed, err := change("issue", "", ""); err != nil || !changed {
		t.Fatalf("dispatch failed: %v", err)
	}
	if n, err := RecoverBoard(t.Context(), conn); err != nil || n != 1 {
		t.Fatalf("interrupted controller request not recovered: %d %v", n, err)
	}
	assertControlRecord(t, conn, id, "interrupted", "unknown", "recovery")
	replay, err := acceptBoard(t.Context(), conn, req)
	if err != nil || !replay.Replayed || replay.TaskID != id {
		t.Fatalf("interrupted request should replay original: %+v %v", replay, err)
	}
	req.RequestID = "new-request"
	_, err = acceptBoard(t.Context(), conn, req)
	checkDesktopFailure(t, err, 423)
}

func TestSerialDriverTaskBindsPublicActionLabel(t *testing.T) {
	with := func(raw, label string) json.RawMessage {
		return json.RawMessage(strings.Replace(raw, `"driver_action":`, `"driver_action_label":`+label+`,"driver_action":`, 1))
	}
	const name = `"表 2 · 读取电流"`
	before, valid := readControlResult(with(driverPreflight, name))
	if !valid || before.Control.DriverActionLabel != "表 2 · 读取电流" {
		t.Fatal("the original profile name was not retained")
	}
	for _, item := range []struct {
		raw  json.RawMessage
		same bool
	}{{with(driverDone, name), true}, {with(driverAck, `"另一项"`), false}, {json.RawMessage(driverAck), false}} {
		after, ok := readControlResult(item.raw)
		if !ok || sameControlBinding(before.Control, after.Control) != item.same {
			t.Fatalf("incorrect label binding: %s", item.raw)
		}
	}
	for _, label := range []string{`null`, `""`, `[]`, `"测量 "`, `"测\n量"`, `"` + strings.Repeat("电", 65) + `"`} {
		if _, ok := readControlResult(with(driverPreflight, label)); ok {
			t.Fatalf("invalid action label accepted: %s", label)
		}
	}
	if _, ok := readControlResult(with(strings.Replace(driverPreflight, "read-current", "reset", 1), name)); ok {
		t.Fatal("a custom name must not relabel a standard action")
	}
}

func TestSerialDriverTaskRestrictsPreflightToMatchingKind(t *testing.T) {
	for _, scenario := range []struct{ kind, action string }{
		{"driver", "reset"}, {"driver", "power-on"}, {"driver", "power-off"}, {"driver", "wake"}, {"driver", "enter-download"},
		{"driver", "flash"}, {"driver", "driver"}, {"driver", "command-provider"}, {"reset", "wake"}, {"reset", "read-current"},
		{"flash", "read-current"}, {"enter-download", "read-current"},
	} {
		t.Run(scenario.kind+"/"+scenario.action, func(t *testing.T) {
			conn, req := boardJournalFixture(t)
			req.Kind, req.USBPort = "hardware-"+scenario.kind, ""
			id := claimBoardJournalTask(t, conn, req)
			receipt := strings.Replace(driverPreflight, "read-current", scenario.action, 1)
			if scenario.action == "command-provider" {
				receipt = mockControlPrepared
			}
			step := boardTransition{Control: true, desktopTransition: desktopTransition{
				TaskID: id, Event: "update", Result: json.RawMessage(receipt),
			}}
			_, err := changeBoard(t.Context(), conn, step)
			checkDesktopFailure(t, err, 400)
			assertControlRecord(t, conn, id, "running", "not-issued", "active")
		})
	}
}

func TestSerialDriverTaskRequiresLiveBoardBeforeDispatch(t *testing.T) {
	conn, req := boardJournalFixture(t)
	req.Kind, req.USBPort, req.Offline = "hardware-driver", "", true
	_, err := acceptBoard(t.Context(), conn, req)
	checkDesktopFailure(t, err, 400)
	binding := boardTaskBinding{Attempt: req.RequestID, Offline: true}
	if binding.valid(req.Serial, req.Kind) || !binding.valid(req.Serial, "hardware-power-on") {
		t.Fatal("offline binding must be limited to standard actions")
	}
	req.Offline = false
	id, change := prepareControlTaskWithReceipt(t, conn, req, driverPreflight)
	if _, err := conn.ExecContext(t.Context(), "DELETE FROM connection_identities WHERE connection_id=?", req.ConnectionID); err != nil {
		t.Fatal(err)
	}
	_, err = change("issue", "", "")
	checkDesktopFailure(t, err, 409)
	assertControlRecord(t, conn, id, "running", "not-issued", "active")
}

func TestSerialDriverTaskCannotRequestDownloadOrSlotIdentification(t *testing.T) {
	conn, req := boardJournalFixture(t)
	req.Kind, req.USBPort = "hardware-driver", ""
	req.ResolveDownload = true
	_, err := acceptBoard(t.Context(), conn, req)
	checkDesktopFailure(t, err, 400)
	req.ResolveDownload, req.DownloadUSBOnly = false, true
	_, err = acceptBoard(t.Context(), conn, req)
	checkDesktopFailure(t, err, 400)
	req.DownloadUSBOnly = false
	req.Serial, req.ConnectionID, req.Proof = "", strings.Repeat("1", 24), nil
	req.SlotControl = &slotControlAdmission{Controller: "board", SlotDigest: strings.Repeat("a", 64)}
	if !req.SlotControl.valid() {
		t.Fatal("invalid slot fixture")
	}
	_, err = acceptBoard(t.Context(), conn, req)
	checkDesktopFailure(t, err, 400)
	req.SlotControl = nil
	req.Port = &PortTarget{ID: strings.Repeat("2", 24), Path: "fixture"}
	if !req.Port.valid("hardware-reset") || req.Port.valid("hardware-driver") {
		t.Fatal("port mode must reject custom drivers but preserve existing reset controls")
	}
	_, err = acceptBoard(t.Context(), conn, req)
	checkDesktopFailure(t, err, 400)
}

func TestSerialDriverReceiptBindsTypedValues(t *testing.T) {
	for _, action := range []string{"reset", "power-on", "power-off", "wake", "enter-download", "driver"} {
		raw := strings.Replace(driverDone, ","+driverReading, "", 1)
		if action != "driver" {
			raw = strings.Replace(raw, "read-current", action, 1)
			raw = strings.Replace(raw, `"action":"driver"`, `"action":"`+action+`"`, 1)
		}
		if r, ok := readControlResult(json.RawMessage(raw)); !ok || !r.completed(action) {
			t.Fatalf("valid action without reading rejected: %s", raw)
		}
	}
	for _, change := range [][2]string{
		{`"driver":"meter"`, `"driver":"Not-valid"`},
		{`"ok":true,"provider":"serial-driver"`, `"ok":true,"provider":""`},
		{`"driver":"meter","slot":0,"unit":255,"duration_ms"`, `"driver":"","slot":0,"unit":255,"duration_ms"`},
		{`"driver_action":"read-current"`, `"driver_action":""`},
		{"read-current", "flash"}, {"read-current", "driver"}, {"read-current", "reset"},
		{`"slot":0`, `"slot":-1`}, {`"unit":255`, `"unit":256`}, {`"slot":0,`, ""}, {`"unit":255,`, ""},
		{`"acknowledged":true`, `"acknowledged":false`},
		{`"acknowledged":true`, `"acknowledged":true,"serial_written":false`},
		{`"acknowledged":true`, `"acknowledged":true,"driver_receipt_id":""`},
		{`"duration_ms":21`, `"driver_receipt_id":null`},
		{"not-checked", "usb-identity-verified"},
		{`"ok":true`, `"ok":false`}, {`"action":"driver"`, `"action":"wake"`},
		{"-0.01200E+03", "1e400"}, {"-0.01200E+03", "NaN"}, {"-0.01200E+03", "1 mA"},
		{`"-0.01200E+03"`, "12.0"}, {`"mA"`, `""`}, {`"mA"`, `"mA "`},
		{driverReading, `"reading":null`}, {driverReading, `"reading":{"value":"1","unit":"V","raw":"fixture"}`},
		{`"value":`, `"value":"1","value":`}, {`"value":`, `"Value":`},
	} {
		raw := strings.Replace(driverDone, change[0], change[1], 1)
		if _, ok := readControlResult(json.RawMessage(raw)); ok {
			t.Errorf("invalid receipt accepted: %s", raw)
		}
	}
	for _, raw := range []string{
		strings.Replace(mockControlComplete, `"provider"`, `"driver_action":"","provider"`, 1),
		strings.Replace(mockControlComplete, `"action"`, driverReading+`,"action"`, 1),
	} {
		if _, ok := readControlResult(json.RawMessage(raw)); ok {
			t.Errorf("legacy provider accepted serial driver fields: %s", raw)
		}
	}
}

func TestSerialDriverDownloadRequiresFreshUSBIdentity(t *testing.T) {
	prepared := strings.Replace(driverPreflight, "read-current", "enter-download", 1)
	ack := strings.Replace(driverAck, "read-current", "enter-download", 1)
	done := strings.TrimSuffix(ack, "}") + `,"ok":true,"action":"enter-download"}`
	checkControlledDownloadObservesFreshPeer(t, prepared, ack, "acknowledged", done)
}
