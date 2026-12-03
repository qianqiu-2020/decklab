//go:build decklab_registry_slice

package stationtask

import (
	"encoding/json"
	"fmt"
	"testing"
)

func TestRegistryRTCRequiresOriginalBootAndVerifiedWake(t *testing.T) {
	ctx := t.Context()
	conn, admission := boardJournalFixture(t)
	const boot = "12345678-1234-1234-1234-123456789abc"
	const wrongBoot = "22345678-1234-1234-1234-123456789abc"
	admission.Kind = shellBoardTask
	admission.CaseRun = &shellCaseAttempt{ID: rtcWakeCaseID, Revision: 1, Rounds: 2, Builtin: true}
	_, err := acceptBoard(ctx, conn, admission)
	checkDesktopFailure(t, err, 400)
	admission.CaseRun.Revision = 0
	id := claimBoardJournalTask(t, conn, admission)
	change := func(event string, round int, state, issuedBoot string, evidence *rtcObservation) (bool, error) {
		t.Helper()
		report, err := json.Marshal(evidence)
		if err != nil {
			t.Fatal(err)
		}
		data := json.RawMessage(fmt.Sprintf(`{"case":"rtc-wake","in_flight":%d,"service":"decklab-case-%s-%d",
			"adb_receipt":{"command":"rtcwake fixture","rtc_boot":%q,"round":%d,"usb_port":%q,"state":%q,
			"transport_id":"23","serial_window":{"connection_id":%q,"start_off":12}},"rtc_observation":%s}`,
			round, id, round, issuedBoot, round, admission.USBPort, state, admission.ConnectionID, report))
		req := boardTransition{desktopTransition: desktopTransition{TaskID: id, Event: event, Result: data}, ShellCase: true}
		if event == "issue" {
			req.Proof = admission.Proof
		}
		return changeBoard(ctx, conn, req)
	}
	if ok, err := change("issue", 1, "running", boot, nil); err != nil || !ok {
		t.Fatalf("issue: %t, %v", ok, err)
	}
	before, after, exit := uint64(0), uint64(2), 0
	wake := &rtcWakeEvidence{CounterBefore: &before, CounterAfter: &after,
		CounterSource: "RTC 设备唤醒事件", DeepEntries: 1, DeepExits: 1,
		ServiceResult: "success", ServiceExitCode: &exit, AlarmCleared: true}
	observed := &rtcObservation{Serial: admission.Serial, BootID: wrongBoot, Armed: true, Status: "passed", Wake: wake}
	_, err = change("observed", 1, "unconfirmed", boot, observed)
	checkDesktopFailure(t, err, 409)
	observed.BootID, wake.AlarmCleared = boot, false
	_, err = change("observed", 1, "unconfirmed", boot, observed)
	checkDesktopFailure(t, err, 409)
	wake.AlarmCleared = true
	_, err = change("issue", 2, "running", boot, nil)
	checkDesktopFailure(t, err, 409)
	if ok, err := change("observed", 1, "unconfirmed", boot, observed); err != nil || !ok {
		t.Fatalf("verified serial wake after lost ADB reply: %t, %v", ok, err)
	}
	_, err = change("issue", 2, "running", wrongBoot, nil)
	checkDesktopFailure(t, err, 409)
	if ok, err := change("issue", 2, "running", boot, nil); err != nil || !ok {
		t.Fatalf("same boot in second round: %t, %v", ok, err)
	}
	if count, err := RecoverBoard(ctx, conn); err != nil || count != 1 {
		t.Fatalf("restart with unresolved wake: %d, %v", count, err)
	}
	var state, outcome string
	var holds int
	if err := conn.QueryRowContext(ctx, `SELECT state,json_extract(result,'$._task_outcome'),
		(SELECT count(*) FROM flash_resource_holds WHERE task_id=t.id AND state='recovery')
		FROM tasks t WHERE id=?`, id).Scan(&state, &outcome, &holds); err != nil {
		t.Fatal(err)
	}
	if state != "interrupted" || outcome != "unknown" || holds != 2 {
		t.Fatalf("uncertain wake lost its holds: %s %s %d", state, outcome, holds)
	}
	replay, err := acceptBoard(ctx, conn, admission)
	if err != nil || !replay.Replayed || replay.TaskID != id {
		t.Fatalf("retry attempted a new RTC dispatch: %+v, %v", replay, err)
	}
}
