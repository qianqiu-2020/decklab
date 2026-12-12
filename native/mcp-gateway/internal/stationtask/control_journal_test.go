//go:build decklab_registry_slice

package stationtask

import (
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
)

const mockControlPrepared = `{"control":{"provider":"command","observation":"not-checked"}}`
const mockControlAck = `{"control":{"provider":"command","observation":"not-checked","acknowledged":true},"control_result":"acknowledged"}`
const mockControlComplete = `{"control":{"provider":"command","observation":"not-checked","acknowledged":true},"control_result":"acknowledged","action":"reset","ok":true,"exit_code":0}`

func prepareControlTask(t *testing.T, conn *sql.Conn, req boardAdmission) (string, func(event, result, outcome string) (bool, error)) {
	return prepareControlTaskWithReceipt(t, conn, req, mockControlPrepared)
}

func prepareControlTaskWithReceipt(t *testing.T, conn *sql.Conn, req boardAdmission, receipt string) (string, func(event, result, outcome string) (bool, error)) {
	t.Helper()
	id := claimBoardJournalTask(t, conn, req)
	transition := func(event, result, outcome string) (bool, error) {
		change := boardTransition{Control: true, desktopTransition: desktopTransition{
			TaskID: id, Event: event, Outcome: outcome,
		}}
		if result != "" {
			change.Result = json.RawMessage(result)
		}
		if event == "issue" {
			change.Proof = req.Proof
		}
		return changeBoard(t.Context(), conn, change)
	}
	if changed, err := transition("update", receipt, ""); err != nil || !changed {
		t.Fatalf("cannot save hardware preflight: %v", err)
	}
	return id, transition
}

func TestNativeUSBControllerCompletesWithoutFalselyAcknowledging(t *testing.T) {
	const base = `"provider":"esphome-board","observation":"not-checked","controller":"controller-id","slot":0`
	const prepared = `{"control":{` + base + `}}`
	const serial = `{"control":{` + base + `,"transport":"serial"}}`
	const written = `"control":{` + base + `,"transport":"serial","serial_written":true},"control_result":"written"`
	const claimedAck = `"control":{` + base + `,"transport":"serial","serial_written":true,"acknowledged":true},"control_result":"acknowledged"`
	const ha = `{"control":{` + base + `,"transport":"home-assistant"}}`
	const complete = `,"action":"reset","ok":true}`

	conn, req := boardJournalFixture(t)
	req.Kind, req.USBPort = "hardware-reset", ""
	id, change := prepareControlTaskWithReceipt(t, conn, req, prepared)
	for _, step := range []struct {
		event, result, outcome string
		accepted               bool
	}{
		{"issue", "", "", false},
		{"update", serial, "", true},
		{"update", "{" + written + "}", "", false},
		{"issue", "", "", true},
		{"update", "{" + claimedAck + "}", "acknowledged", false},
		{"update", "{" + written + "}", "", true},
		{"update", ha, "", false},
		{"issue", "", "", false},
		{"complete", "{" + claimedAck + complete, "", false},
		{"complete", "{" + written + complete, "", true},
	} {
		changed, err := change(step.event, step.result, step.outcome)
		if changed != step.accepted || (err == nil) != step.accepted {
			t.Fatalf("transition %q with result %s: accepted=%t, error=%v", step.event, step.result, changed, err)
		}
	}
	assertControlRecord(t, conn, id, "completed", "issued", "")
}

func TestNativePowerKeyBusyReleasesOnlyOnSerialRejection(t *testing.T) {
	const binding = `"provider":"esphome-board","observation":"not-checked","controller":"controller-id","slot":0,"transport":"serial"`
	const prepared = `{"control":{` + binding + `}}`
	const written = `{"control":{` + binding + `,"serial_written":true},"control_result":"written"}`
	for _, tc := range []struct {
		name, kind, errorCode, outcome, hold string
		wrote                                bool
	}{
		{"busy", "hardware-power-on", "esphome-power-key-busy", "not-issued", "", true},
		{"wrong-action", "hardware-reset", "esphome-power-key-busy", "unknown", "recovery", true},
		{"no-write-receipt", "hardware-power-on", "esphome-power-key-busy", "unknown", "recovery", false},
		{"lost-reply", "hardware-power-on", "controller disconnected", "unknown", "recovery", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, req := boardJournalFixture(t)
			req.Kind, req.USBPort = tc.kind, ""
			id, change := prepareControlTaskWithReceipt(t, conn, req, prepared)
			if changed, err := change("issue", "", ""); err != nil || !changed {
				t.Fatalf("issue hardware task: %v", err)
			}
			if tc.wrote {
				if changed, err := change("update", written, ""); err != nil || !changed {
					t.Fatalf("record UART write: %v", err)
				}
			}
			changed, err := changeBoard(t.Context(), conn, boardTransition{Control: true,
				desktopTransition: desktopTransition{TaskID: id, Event: "fail", Error: tc.errorCode, Entered: true}})
			if err != nil || !changed {
				t.Fatalf("record failed power press: %v", err)
			}
			assertControlRecord(t, conn, id, "failed", tc.outcome, tc.hold)
			if tc.hold == "" {
				var message string
				var cleanup bool
				err := conn.QueryRowContext(t.Context(), "SELECT error,json_extract(result,'$.cleanup_confirmed') FROM tasks WHERE id=?", id).
					Scan(&message, &cleanup)
				if err != nil || !cleanup || message != "电源键仍在执行上一次操作，请等按键释放后再试。" {
					t.Fatalf("missing rejection receipt: %q, cleanup=%t, err=%v", message, cleanup, err)
				}
			}
		})
	}
}

func assertControlRecord(t *testing.T, conn *sql.Conn, id, state, outcome, hold string) {
	t.Helper()
	var gotState, gotOutcome string
	var gotHold sql.NullString
	err := conn.QueryRowContext(t.Context(), `SELECT state,json_extract(result,'$._task_outcome'),
		(SELECT state FROM flash_resource_holds WHERE task_id=?) FROM tasks WHERE id=?`, id, id).
		Scan(&gotState, &gotOutcome, &gotHold)
	if err != nil || gotState != state || gotOutcome != outcome || gotHold.String != hold {
		t.Fatalf("unexpected hardware task outcome or hold: %q/%q/%q, %v", gotState, gotOutcome, gotHold.String, err)
	}
}

func TestNativeControlAcknowledgementReleasesOnlyOriginalHold(t *testing.T) {
	conn, req := boardJournalFixture(t)
	req.Kind, req.USBPort = "hardware-reset", ""
	noProof := req
	noProof.Proof = nil
	_, err := acceptBoard(t.Context(), conn, noProof)
	checkDesktopFailure(t, err, 423)

	id, change := prepareControlTask(t, conn, req)
	_, err = change("complete", mockControlComplete, "")
	checkDesktopFailure(t, err, 409)
	_, err = mutateBoardLease(t.Context(), conn, boardLeaseRequest{Action: "serial-access", Actor: "service", Serial: req.Serial})
	checkDesktopFailure(t, err, 423)
	if _, err = mutateBoardLease(t.Context(), conn, boardLeaseRequest{
		Action: "serial-access", Actor: "service", Serial: req.Serial, TaskID: id,
	}); err != nil {
		t.Fatalf("original hardware runner blocked by its own hold: %v", err)
	}
	for _, step := range [][3]string{
		{"issue", "", ""},
		{"update", mockControlAck, "acknowledged"},
		{"complete", mockControlComplete, ""},
	} {
		if changed, err := change(step[0], step[1], step[2]); err != nil || !changed {
			t.Fatalf("control transition %q not recorded: %v", step[0], err)
		}
		if step[0] == "issue" {
			_, err = change("issue", "", "")
			checkDesktopFailure(t, err, 409)
		}
	}
	assertControlRecord(t, conn, id, "completed", "acknowledged", "")
	replay, err := acceptBoard(t.Context(), conn, req)
	if err != nil || !replay.Replayed || replay.TaskID != id {
		t.Fatalf("hardware operation not replayed as same receipt: %+v %v", replay, err)
	}
	var audits int
	err = conn.QueryRowContext(t.Context(), `SELECT count(*) FROM events
		WHERE serial=? AND detail='reset' AND action IN ('hardware-start','hardware-complete')`, req.Serial).Scan(&audits)
	if err != nil || audits != 2 {
		t.Fatalf("hardware audit entries missing: %d %v", audits, err)
	}
}

func TestExternalControlReceiptAcceptsExplicitSlotZero(t *testing.T) {
	for _, tc := range []struct {
		provider, fields string
		valid            bool
	}{
		{"external", `"driver":"esphome-board","slot":0`, true},
		{"external", `"driver":"esphome-board","slot":-1`, false},
		{"external", `"driver":"esphome-board"`, false},
		{"serial-relay", `"unit":1,"slot":0`, false},
	} {
		raw := json.RawMessage(`{"control":{"observation":"not-checked","provider":"` + tc.provider + `",` + tc.fields + `}}`)
		receipt, ok := readControlResult(raw)
		if ok != tc.valid || (ok && (receipt.Control.Slot == nil || *receipt.Control.Slot != 0)) {
			t.Fatalf("unexpected slot receipt validation for %s: %+v (%v)", raw, receipt, ok)
		}
	}
}

func TestNativeControlKeepsInterruptedAndFailedCleanupFenced(t *testing.T) {
	for _, scenario := range []struct {
		name, event, state, outcome, hold string
	}{
		{"clean-preflight", "fail", "failed", "not-issued", ""},
		{"failed-preflight-cleanup", "retain", "failed", "not-issued", "recovery"},
		{"lost-receipt", "issue", "failed", "unknown", "recovery"},
		{"restart-during-preflight", "restart", "interrupted", "not-issued", "recovery"},
		{"restart-after-issue", "issue-restart", "interrupted", "unknown", "recovery"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			conn, req := boardJournalFixture(t)
			req.Kind, req.USBPort = "hardware-reset", ""
			id, change := prepareControlTask(t, conn, req)
			switch scenario.event {
			case "retain", "issue", "issue-restart":
				event := scenario.event
				if event == "issue-restart" {
					event = "issue"
				}
				if changed, err := change(event, "", ""); err != nil || !changed {
					t.Fatalf("transition %q: %v", event, err)
				}
			}
			if scenario.state == "interrupted" {
				if changed, err := RecoverBoard(t.Context(), conn); err != nil || changed != 1 {
					t.Fatalf("hardware restart outcome: %d %v", changed, err)
				}
			} else if changed, err := change("fail", "", ""); err != nil || !changed {
				t.Fatalf("hardware failure not recorded: %v", err)
			}
			assertControlRecord(t, conn, id, scenario.state, scenario.outcome, scenario.hold)
			if scenario.hold == "" {
				return
			}
			var updated float64
			if err := conn.QueryRowContext(t.Context(), "SELECT updated FROM tasks WHERE id=?", id).Scan(&updated); err != nil {
				t.Fatal(err)
			}
			request := manualRecoveryRequest{TaskID: id, Actor: "web", ExpectedUpdated: &updated, Stopped: true, Reason: "confirmed stopped"}
			if changed, err := recoverSupportedOperation(t.Context(), conn, request, false, true); err != nil || !changed {
				t.Fatalf("original hardware hold not recoverable: %v", err)
			}
			assertControlRecord(t, conn, id, scenario.state, scenario.outcome, "")
		})
	}
}

func TestNativeOfflineControlRejectsIdentityConflictAndDoesNotRequireNewLease(t *testing.T) {
	conn, req := boardJournalFixture(t)
	req.Kind, req.USBPort, req.Proof, req.Offline = "hardware-power-on", "", nil, true
	req.ConnectionID = "offline-fixture-connection"
	if _, err := conn.ExecContext(t.Context(), "UPDATE board_input_owners SET state='released'"); err != nil {
		t.Fatal(err)
	}
	id, change := prepareControlTask(t, conn, req)
	if _, err := conn.ExecContext(t.Context(), "INSERT INTO identity_conflicts (serial) VALUES (?)", req.Serial); err != nil {
		t.Fatal(err)
	}
	_, err := change("issue", "", "")
	checkDesktopFailure(t, err, 409)
	assertControlRecord(t, conn, id, "running", "not-issued", "active")
}

func TestControlPreflightReceipt(t *testing.T) {
	const reason = "该槽位的原板卡已上线或被占用，未发送控制请求"
	for _, tc := range []struct {
		name, reason, message string
		cancelled             bool
	}{
		{"refused", reason, reason, false},
		{"empty", "\n\t", "发送前检查未通过，没有向控制器发出请求。请查看任务记录。", false},
		{"cancelled", reason, "任务已取消，未向控制器发出指令。", true},
		{"bounded", "甲\n\t乙\u0085\u2028" + strings.Repeat("板", 1000), "甲 乙 " + strings.Repeat("板", 396) + "…", false},
		{"unverified", reason + "（阻塞任务：" + strings.Repeat("a", 24) + "）", reason, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, req, _ := setupPendingSlot(t)
			if _, err := conn.ExecContext(t.Context(), "ALTER TABLE task_flash_targets ADD COLUMN generation TEXT"); err != nil {
				t.Fatal(err)
			}
			id, change := prepareControlTaskWithReceipt(t, conn, req, pendingSlotPrepared)
			state, code := "failed", "control-not-sent"
			e := baseEvidence(wiringDiagnosisModeIdentity)
			e.Control = &wiringControl{Result: "not-sent"}
			if tc.cancelled {
				state, code = "cancelled", "cancelled"
				e.Control, e.Error = nil, "cancelled"
			}
			d, err := classifyWiringDiagnosis(e)
			if err != nil {
				t.Fatal(err)
			}
			update := strings.TrimSuffix(pendingSlotPrepared, "}") + `,"control_result":"","diagnosis":` + string(mustJSON(t, d)) + "}"
			if changed, err := change("update", update, ""); err != nil || !changed {
				t.Fatalf("store diagnosis: %v", err)
			}
			if !tc.cancelled {
				if changed, err := change("issue", "", ""); err == nil || changed {
					t.Fatal("issued a previously refused request")
				}
			}
			fail := boardTransition{Control: true, desktopTransition: desktopTransition{TaskID: id, Event: "fail", Error: tc.reason, Cancelled: tc.cancelled, Entered: true}}
			if changed, err := changeBoard(t.Context(), conn, fail); err != nil || !changed {
				t.Fatalf("record refusal: %v", err)
			}
			if changed, err := change("fail", "", ""); err != nil || changed {
				t.Fatalf("replayed refusal: %v", err)
			}
			assertControlRecord(t, conn, id, state, "not-issued", "")
			reply := ReadReceipt(t.Context(), conn, ReceiptQuery{Actor: "web", TaskID: &id})
			var result struct{ Diagnosis wiringDiagnosis }
			if reply.Status != 200 || reply.Task.Error != tc.message || string(reply.Task.Outcome) != "\"not-issued\"" ||
				json.Unmarshal(reply.Task.Result, &result) != nil || result.Diagnosis.Code != code {
				t.Fatalf("wrong archived receipt: %+v %+v", reply, reply.Task)
			}
			if other := ReadReceipt(t.Context(), conn, ReceiptQuery{Actor: "agent/other", TaskID: &id}); other.Status != 404 || other.Task != nil {
				t.Fatalf("another actor read the slot task: %+v", other)
			}
		})
	}
}

func TestControlPreflightTranslations(t *testing.T) {
	for input, want := range map[string]string{
		"BMC control preflight failed; no control request sent":             "BMC 控制器预检未通过，未发出控制请求。",
		"BMC board mapping changed; no control request sent":                "BMC 槽位映射已变化，未发出控制请求。",
		"BMC observation failed":                                            "BMC 状态读取失败，未发出控制请求。",
		"Redfish control preflight failed; no control request sent":         "Redfish 控制器预检未通过，未发出控制请求。",
		"Redfish system or chassis mapping changed":                         "Redfish 系统或机箱映射已变化，未发出控制请求。",
		"external control driver preflight failed; no control request sent": "外部控制器预检未通过，未发出控制请求。",
	} {
		req := boardTransition{desktopTransition: desktopTransition{Error: input}}
		if got := controlPreflightError(t.Context(), nil, req, nil); got != want {
			t.Errorf("%s: %q", input, got)
		}
	}
}

func TestControlPreflightBlockerMustControlPriorBoard(t *testing.T) {
	conn, req := boardJournalFixture(t)
	req.Kind, req.USBPort = "hardware-reset", ""
	id, _ := prepareControlTask(t, conn, req)
	tx, err := conn.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	reason := strings.Repeat("板", 600)
	suffix := "（阻塞任务：" + id + "）"
	fail := boardTransition{desktopTransition: desktopTransition{Error: reason + suffix}}
	for _, prior := range []string{req.Serial, "", "other-board"} {
		message := controlPreflightError(t.Context(), tx, fail, &slotControlAdmission{PriorSerial: prior})
		if len([]rune(message)) != 401 || strings.HasSuffix(message, suffix) != (prior == req.Serial) {
			t.Fatalf("unexpected blocker for %q: %q", prior, message)
		}
	}
}

func TestControlPreflightReasonIgnoredAfterDispatch(t *testing.T) {
	conn, req, _ := setupPendingSlot(t)
	id, change := prepareControlTaskWithReceipt(t, conn, req, pendingSlotPrepared)
	if changed, err := change("issue", "", ""); err != nil || !changed {
		t.Fatalf("issue: %v", err)
	}
	e := baseEvidence(wiringDiagnosisModeIdentity)
	e.Control = &wiringControl{Result: "not-sent"}
	d, err := classifyWiringDiagnosis(e)
	if err != nil {
		t.Fatal(err)
	}
	stale := strings.TrimSuffix(pendingSlotPrepared, "}") + `,"diagnosis":` + string(mustJSON(t, d)) + "}"
	if changed, err := change("update", stale, ""); err == nil || changed {
		t.Fatal("stored a refusal after issue")
	}
	fail := boardTransition{Control: true, desktopTransition: desktopTransition{TaskID: id, Event: "fail", Error: "未发送控制请求", Entered: true}}
	if changed, err := changeBoard(t.Context(), conn, fail); err != nil || !changed {
		t.Fatalf("fail: %v", err)
	}
	assertControlRecord(t, conn, id, "failed", "unknown", "recovery")
	var message string
	if err := conn.QueryRowContext(t.Context(), "SELECT error FROM tasks WHERE id=?", id).Scan(&message); err != nil || !strings.Contains(message, "outcome unknown") {
		t.Fatalf("lost uncertainty after dispatch: %q %v", message, err)
	}
}

func TestControlPreflightRejectsInconsistentDiagnosis(t *testing.T) {
	for _, issued := range []bool{false, true} {
		conn, req, _ := setupPendingSlot(t)
		id, change := prepareControlTaskWithReceipt(t, conn, req, pendingSlotPrepared)
		if issued {
			if changed, err := change("issue", "", ""); err != nil || !changed {
				t.Fatalf("issue: %v", err)
			}
		}
		for _, mutate := range []func(*wiringDiagnosis){
			func(d *wiringDiagnosis) { d.Code = "unknown" },
			func(d *wiringDiagnosis) { d.Checks[1].Code = "controller-not-acknowledged" },
			func(d *wiringDiagnosis) { d.Checks[1].Status = "ok" },
			func(d *wiringDiagnosis) { d.Step = "controller" },
			func(d *wiringDiagnosis) { d.Checks[0].Code = "control-not-sent" },
		} {
			e := baseEvidence(wiringDiagnosisModeIdentity)
			e.Control = &wiringControl{Result: "not-sent"}
			d, err := classifyWiringDiagnosis(e)
			if err != nil {
				t.Fatal(err)
			}
			mutate(&d)
			update := strings.TrimSuffix(pendingSlotPrepared, "}") + `,"diagnosis":` + string(mustJSON(t, d)) + "}"
			if changed, err := change("update", update, ""); err == nil || changed {
				t.Errorf("issued=%v: stored contradictory diagnosis %+v", issued, d)
			}
		}
		if issued {
			if changed, err := change("fail", "", ""); err != nil || !changed {
				t.Fatalf("fail: %v", err)
			}
			assertControlRecord(t, conn, id, "failed", "unknown", "recovery")
		} else {
			// A previously stored inconsistent check must not authorize
			// a new issue on an old worker's running record.
			e := baseEvidence(wiringDiagnosisModeIdentity)
			e.Control = &wiringControl{Result: "not-sent"}
			d, err := classifyWiringDiagnosis(e)
			if err != nil {
				t.Fatal(err)
			}
			d.Code = "unknown"
			if _, err := conn.ExecContext(t.Context(), "UPDATE tasks SET result=json_set(result,'$.diagnosis',json(?)) WHERE id=?", string(mustJSON(t, d)), id); err != nil {
				t.Fatal(err)
			}
			if changed, err := change("issue", "", ""); err == nil || changed {
				t.Fatal("issued over an inconsistent historical refusal")
			}
			assertControlRecord(t, conn, id, "running", "not-issued", "active")
		}
	}
}
