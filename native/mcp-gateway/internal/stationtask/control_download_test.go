//go:build decklab_registry_slice

package stationtask

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

const controlledDownloadComplete = `{"control":{"provider":"command","observation":"not-checked","acknowledged":true},
	"control_result":"acknowledged","action":"enter-download","ok":true,"exit_code":0}`

func controlledDownloadFixture(t *testing.T, ports [][]int) (*sql.Conn, controlDownloadRequest, func(string, string, string) (bool, error)) {
	return controlledDownloadWithReceipt(t, ports, mockControlPrepared)
}

func controlledDownloadWithReceipt(t *testing.T, ports [][]int, receipt string) (*sql.Conn, controlDownloadRequest, func(string, string, string) (bool, error)) {
	t.Helper()
	db, probe := flashProbeFixture(t)
	var connection string
	if err := db.QueryRowContext(t.Context(), "SELECT connection_id FROM connection_identities WHERE serial=?", probe.Serial).
		Scan(&connection); err != nil {
		t.Fatal(err)
	}
	admission := boardAdmission{desktopAdmission: desktopAdmission{Actor: probe.Actor, ClientID: probe.ClientID, Serial: probe.Serial,
		ConnectionID: connection, RequestID: "controlled-download-fixture", InputDigest: strings.Repeat("a", 64), Limit: 4},
		Kind: controlDownloadKind, ResolveDownload: true, Proof: probe.Proof}
	id, transition := prepareControlTaskWithReceipt(t, db, admission, receipt)
	return db, controlDownloadRequest{Action: "prepare", TaskID: id, Actor: probe.Actor, Serial: probe.Serial,
		Connection: connection, Proof: probe.Proof, Ports: ports}, transition
}

func controlledDownloadProbe(req controlDownloadRequest, selector, identity, eeprom, console string) json.RawMessage {
	var fields = map[string]any{"device": json.RawMessage(selector), "mode": "bootrom", "preparable": true, "supported": true,
		"identity": map[string]string{"serialno": identity, "eeprom-serial": eeprom},
		"profile":  map[string]any{"id": "auto-spacemit-gpt-v1", "chip_family": "k3", "bootrom_identity": map[string]any{"version-brom": "fixture"}}}
	if console != "" {
		fields["uart_link"] = map[string]string{"state": "linked", "serial": req.Serial, "connection_id": console}
	}
	raw, _ := json.Marshal(fields)
	return raw
}

func TestControlledDownloadPublishesOnlyOriginalFreshPeerAfterDispatch(t *testing.T) {
	const base = `"provider":"esphome-board","observation":"not-checked","controller":"controller-id","slot":0,"transport":"serial"`
	const written = `"control":{` + base + `,"serial_written":true},"control_result":"written"`
	for _, tc := range []struct{ name, prepared, dispatched, outcome, completed string }{
		{"controller acknowledgement", mockControlPrepared, mockControlAck, "acknowledged", controlledDownloadComplete},
		{"serial write without acknowledgement", `{"control":{` + base + `}}`, "{" + written + "}", "",
			"{" + written + `,"action":"enter-download","ok":true}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkControlledDownloadObservesFreshPeer(t, tc.prepared, tc.dispatched, tc.outcome, tc.completed)
		})
	}
}

func checkControlledDownloadObservesFreshPeer(t *testing.T, prepared, dispatched, outcome, completed string) {
	t.Helper()
	db, req, transition := controlledDownloadWithReceipt(t, [][]int{{1, 2, 3}, {2, 2, 3}}, prepared)
	ctx := t.Context()
	call := func(action string) controlDownloadReply {
		t.Helper()
		req.Action = action
		reply, err := controlDownloadJournal(ctx, db, req)
		if err != nil {
			t.Fatalf("%s: %v", action, err)
		}
		return reply
	}
	_, err := transition("issue", "", "")
	checkManualRecoveryFailure(t, err, 409, controlDownloadStale.Detail)
	before := flashObservation{Selector: `{"port_path":[1,2,3],"usb_address":7}`, Mode: "bootrom"}
	if _, err := commitFlashSnapshot(ctx, db, []flashObservation{before}); err != nil {
		t.Fatal(err)
	}
	call("prepare")
	if changed, err := transition("issue", "", ""); err != nil || !changed {
		t.Fatalf("issue: %t %v", changed, err)
	}
	req.Action = "candidate"
	_, err = controlDownloadJournal(ctx, db, req)
	checkManualRecoveryFailure(t, err, 409, controlDownloadStale.Detail)
	if changed, err := transition("update", dispatched, outcome); err != nil || !changed {
		t.Fatalf("dispatch receipt: %t %v", changed, err)
	}
	if _, err := commitFlashSnapshot(ctx, db, []flashObservation{before}); err != nil {
		t.Fatal(err)
	}
	if reply := call("candidate"); reply.Target == nil || *reply.Target != nil {
		t.Fatalf("old generation should not be a download target: %+v", reply)
	}
	chosen := flashObservation{Selector: `{"port_path":[1,2,3],"usb_address":8}`, Mode: "bootrom"}
	if _, err := commitFlashSnapshot(ctx, db, []flashObservation{chosen}); err != nil {
		t.Fatal(err)
	}
	reply := call("candidate")
	if reply.Target == nil || *reply.Target == nil || reply.RequireUART == nil || *reply.RequireUART {
		t.Fatalf("peer candidate not reserved: %+v", reply)
	}
	row := *reply.Target
	req.TargetID, req.Generation, req.Selector = row.ID, row.Generation, chosen.Selector
	if row.Serial != nil {
		t.Fatal("the task attached the candidate before verifying it")
	}
	second := flashObservation{Selector: `{"port_path":[2,2,3],"usb_address":9}`, Mode: "bootrom"}
	if _, err := commitFlashSnapshot(ctx, db, []flashObservation{chosen, second}); err != nil {
		t.Fatal(err)
	}
	req.Action, req.Observation = "publish", controlledDownloadProbe(req, chosen.Selector, "", "", "")
	_, err = controlDownloadJournal(ctx, db, req)
	checkManualRecoveryFailure(t, err, 409, controlDownloadAmbiguous.Detail)
	if _, err := commitFlashSnapshot(ctx, db, []flashObservation{chosen}); err != nil {
		t.Fatal(err)
	}
	req.Observation, req.StrongSerial = controlledDownloadProbe(req, chosen.Selector, "wrong-serial", "", ""), true
	_, err = controlDownloadJournal(ctx, db, req)
	checkManualRecoveryFailure(t, err, 409, controlDownloadIdentity.Detail)
	req.Observation, req.StrongSerial = controlledDownloadProbe(req, chosen.Selector, "", "", ""), false
	target := call("publish").FlashTarget
	if target == nil || target.Serial != req.Serial || target.TargetID != req.TargetID || target.Generation != req.Generation {
		t.Fatalf("incorrect verified download result: %+v", target)
	}
	if changed, err := transition("complete", completed, ""); err != nil || !changed {
		t.Fatalf("completion: %t %v", changed, err)
	}
	var result string
	var holds int
	if err := db.QueryRowContext(ctx, `SELECT result,(SELECT count(*) FROM flash_resource_holds WHERE task_id=?) FROM tasks WHERE id=?`,
		req.TaskID, req.TaskID).Scan(&result, &holds); err != nil || holds != 0 || !strings.Contains(result, `"_task_outcome":"observed"`) ||
		!strings.Contains(result, `"observation":"usb-identity-verified"`) || !strings.Contains(result, req.TargetID) {
		t.Fatalf("incorrect durable observed result or hold: %s %d %v", result, holds, err)
	}
	read := ReadReceipt(ctx, db, ReceiptQuery{Actor: req.Actor, RequestID: addressOfString("controlled-download-fixture")})
	if read.Status != 200 || read.Task == nil || read.Task.ID != req.TaskID || len(read.Task.FlashTargets) != 1 {
		t.Fatalf("request history lost original attempt: %+v", read)
	}
}

func addressOfString(value string) *string { return &value }

func TestControlledDownloadPersistsTimeoutObservation(t *testing.T) {
	for _, test := range []struct {
		observation, message string
		ports                [][]int
	}{
		{downloadOriginalADB, "原 ADB USB 仍保持同一次枚举", [][]int{{1, 2, 3}}},
		{downloadNoMatch, "未发现匹配的 USB 下载设备", [][]int{}},
	} {
		t.Run(test.observation, func(t *testing.T) {
			db, req, transition := controlledDownloadFixture(t, test.ports)
			ctx := t.Context()
			if _, err := controlDownloadJournal(ctx, db, req); err != nil {
				t.Fatal(err)
			}
			if changed, err := transition("issue", "", ""); err != nil || !changed {
				t.Fatalf("issue: %t %v", changed, err)
			}
			if changed, err := transition("update", mockControlAck, "acknowledged"); err != nil || !changed {
				t.Fatalf("acknowledge: %t %v", changed, err)
			}
			req.Action, req.USBObservation = "candidate", test.observation
			_, err := controlDownloadJournal(ctx, db, req)
			checkManualRecoveryFailure(t, err, 400, controlDownloadInvalid.Detail)
			req.Action = "stopped"
			if _, err := controlDownloadJournal(ctx, db, req); err != nil {
				t.Fatal(err)
			}
			// A retry of the same receipt is harmless, while the original
			// observation cannot be replaced once the check has ended.
			if _, err := controlDownloadJournal(ctx, db, req); err != nil {
				t.Fatal(err)
			}
			if test.observation == downloadOriginalADB {
				req.USBObservation = downloadNoMatch
				_, err = controlDownloadJournal(ctx, db, req)
				checkManualRecoveryFailure(t, err, 409, controlDownloadStale.Detail)
			}
			if changed, err := transition("fail", "", ""); err != nil || !changed {
				t.Fatalf("fail: %t %v", changed, err)
			}
			var state, outcome, observation, message string
			var holds int
			err = db.QueryRowContext(ctx, `SELECT state,json_extract(result,'$._task_outcome'),
				json_extract(result,'$.download_observation'),error,
				(SELECT count(*) FROM flash_resource_holds WHERE task_id=?) FROM tasks WHERE id=?`, req.TaskID, req.TaskID).
				Scan(&state, &outcome, &observation, &message, &holds)
			if err != nil || state != "failed" || outcome != "acknowledged" || observation != test.observation ||
				!strings.Contains(message, test.message) || holds != 0 {
				t.Fatalf("timeout receipt: %q %q %q %q holds=%d, %v", state, outcome, observation, message, holds, err)
			}
		})
	}
}

func TestControlledDownloadUARTAndInterruptedResourceRecovery(t *testing.T) {
	for _, stopped := range []bool{false, true} {
		t.Run(fmt.Sprintf("inspection stopped=%t", stopped), func(t *testing.T) {
			db, req, transition := controlledDownloadFixture(t, [][]int{})
			ctx := t.Context()
			if _, err := controlDownloadJournal(ctx, db, req); err != nil {
				t.Fatal(err)
			}
			for _, event := range []string{"issue", "update"} {
				payload, outcome := "", ""
				if event == "update" {
					payload, outcome = mockControlAck, "acknowledged"
				}
				if changed, err := transition(event, payload, outcome); err != nil || !changed {
					t.Fatalf("%s: %t %v", event, changed, err)
				}
			}
			chosen := flashObservation{Selector: `{"port_path":[8,10],"usb_address":8}`, Mode: "bootrom"}
			if _, err := commitFlashSnapshot(ctx, db, []flashObservation{chosen}); err != nil {
				t.Fatal(err)
			}
			req.Action = "candidate"
			withoutUART, err := controlDownloadJournal(ctx, db, req)
			if err != nil || withoutUART.Target == nil || *withoutUART.Target != nil {
				t.Fatalf("unchecked UART fallback candidate was returned: %+v %v", withoutUART, err)
			}
			req.AllowUART = true
			reply, err := controlDownloadJournal(ctx, db, req)
			if err != nil || reply.Target == nil || *reply.Target == nil || reply.RequireUART == nil || !*reply.RequireUART {
				t.Fatalf("UART fallback not reserved: %+v %v", reply, err)
			}
			row := *reply.Target
			req.Action, req.TargetID, req.Generation, req.Selector = "publish", row.ID, row.Generation, chosen.Selector
			req.Observation = controlledDownloadProbe(req, req.Selector, "", "", "other-console")
			_, err = controlDownloadJournal(ctx, db, req)
			checkManualRecoveryFailure(t, err, 409, controlDownloadIdentity.Detail)
			if stopped {
				if _, err := Schedule(ctx, db, QueueRequest{TaskID: req.TaskID, Operation: "cancel", Requester: req.Actor}); err != nil {
					t.Fatal(err)
				}
				req.Observation = controlledDownloadProbe(req, req.Selector, "", "", req.Connection)
				_, err = controlDownloadJournal(ctx, db, req)
				checkManualRecoveryFailure(t, err, 409, "task cancelled")
				req.Action = "stopped"
				req.USBObservation = downloadNoMatch
				_, err = controlDownloadJournal(ctx, db, req)
				checkManualRecoveryFailure(t, err, 400, controlDownloadInvalid.Detail)
				req.USBObservation = ""
				if _, err := controlDownloadJournal(ctx, db, req); err != nil {
					t.Fatal(err)
				}
			}
			if count, err := RecoverBoard(ctx, db); err != nil || count != 1 {
				t.Fatalf("restart: %d %v", count, err)
			}
			var state, outcome string
			var holds int
			var updated float64
			if err := db.QueryRowContext(ctx, `SELECT state,updated,json_extract(result,'$._task_outcome'),
				(SELECT count(*) FROM flash_resource_holds WHERE task_id=? AND state='recovery') FROM tasks WHERE id=?`, req.TaskID, req.TaskID).
				Scan(&state, &updated, &outcome, &holds); err != nil || state != "interrupted" {
				t.Fatalf("no interrupted receipt: %s %v", state, err)
			}
			if stopped {
				if outcome != "acknowledged" || holds != 0 {
					t.Fatalf("known stopped worker retained %d holds with outcome %s", holds, outcome)
				}
				return
			}
			if outcome != "unknown" || holds != 3 {
				t.Fatalf("uncertain worker retained %d holds with outcome %s", holds, outcome)
			}
			recovery := manualRecoveryRequest{TaskID: req.TaskID, Actor: "web", ExpectedUpdated: &updated, Stopped: true, Reason: "confirmed stopped"}
			if changed, err := recoverSupportedOperation(ctx, db, recovery, false, true); err != nil || !changed {
				t.Fatalf("exact board, USB and flash target holds not recoverable: %t %v", changed, err)
			}
		})
	}
}
