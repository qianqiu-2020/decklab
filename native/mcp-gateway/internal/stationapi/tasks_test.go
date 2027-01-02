package stationapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

func TestSelectUsesKeyThenOneLiveAlias(t *testing.T) {
	row := Object{"key": "key", "label": "label", "serial": serial, "by_path": "usb-wire", "port_alias": "A", "connection_id": "conn", "alive": true}
	other := Object{"key": "port:A", "label": "label", "by_path": "usb-alt", "port_alias": "A", "alive": true}
	directory := Object{"devices": []any{row, other}}
	if a, err := Select(directory, "port:A"); err != nil || a.Key != "port:A" || a.Alias != nil {
		t.Fatal(a, err)
	}
	for _, selector := range []string{"label", "unseen", "conn", "port:a", "port:", "port:absent"} {
		if _, err := Select(directory, selector); err == nil {
			t.Fatal(selector)
		}
	}
	other["alive"] = false
	row["by_path"] = "COM260"
	if _, err := Select(directory, "port:a"); err == nil || !strings.HasPrefix(err.Error(), "port-not-addressable:") {
		t.Fatal(err)
	}
	row["by_path"] = "path"
	a, err := Select(directory, "PORT:a")
	if err != nil || a.Serial != serial || a.Alias["connection_id"] != "conn" {
		t.Fatal(a, err)
	}
	if merged := a.WithSelection(Object{"resolved_device": "keep"}); merged["resolved_device"] != "keep" {
		t.Fatal(merged)
	}
}

func TestPortSelectorRequiresExplicitCOMManagementAndPinsTheConnection(t *testing.T) {
	row := Object{"key": "interface-17", "label": "DUT6", "by_path": "COM17", "port_alias": "DUT6", "serial": "",
		"management_mode": "board", "connection_id": "first", "alive": true, "port_addressable": true}
	dir := Object{"devices": []any{row}}
	if _, err := Select(dir, "port:DUT6"); err == nil {
		t.Fatal("ordinary COM alias accepted")
	}
	row["management_mode"] = "port"
	first, err := Select(dir, "port:dut6")
	if err != nil || first.Serial != "" || first.Connection != "first" {
		t.Fatal(first, err)
	}
	row["connection_id"] = "second"
	second, err := Select(dir, "port:DUT6")
	if err != nil || second.Connection != "second" || first.Alias["connection_id"] != "first" {
		t.Fatal(first, second, err)
	}
	out, err := Directory(dir, DirectoryOptions{Device: "port:DUT6", Compact: true})
	if err != nil || list(out, "devices")[0].(Object)["management_mode"] != "port" {
		t.Fatal(out, err)
	}
	row["alive"] = false
	if _, err := Select(dir, "port:DUT6"); err == nil {
		t.Fatal("detached port remained addressable")
	}
}

func TestTaskProjection(t *testing.T) {
	for _, tc := range []struct{ script, writes string }{
		{"stage boot\ncontinue", "none"}, {"# omitted\nfastboot erase:boot", "possible"}, {"vendor-operation", "unknown"},
	} {
		task := Object{"id": "example", "request_id": "req", "kind": "flash", "progress": Object{"phase": "running"},
			"flash":  Object{"fastboot_sequence": Object{"script": tc.script}, "steps_completed": 3, "failure": Object{"error": "failure"}},
			"result": Object{"control": Object{"observation": "banner", "private": 1}, "steps_completed": 2, "unrelated": 1}}
		result := taskView(Object{"task": task}, true)
		summary := obj(result, "result")
		if result["phase"] != "running" || summary["storage_writes"] != tc.writes || summary["steps_completed"] != 3 ||
			has(summary, "unrelated") || !reflect.DeepEqual(summary["control"], Object{"observation": "banner"}) {
			t.Fatal(result)
		}
		obj(task, "flash")["storage_writes"] = "possible"
		if v := taskView(Object{"task": task}, true); obj(v, "result")["storage_writes"] != "possible" {
			t.Fatal(v)
		}
	}
}

func TestOriginalTaskWaitAndLookup(t *testing.T) {
	for _, until := range []string{"change", "terminal"} {
		var count atomic.Int32
		s := httpStation(t, func(w http.ResponseWriter, r *http.Request) {
			n := count.Add(1)
			want := url.Values{"request_id": {request}, "lookup_actor": {"web"}, "key": {"k"}}
			if r.Method != "GET" || r.URL.Path != "/api/task" || !reflect.DeepEqual(r.URL.Query(), want) {
				t.Errorf("query %v", r.URL)
			}
			task := Object{"id": taskID, "kind": "flash", "state": "running", "request_id": request, "outcome": "issued", "updated": n}
			if n == 3 {
				task["state"] = "completed"
				task["outcome"] = "unknown"
			}
			json.NewEncoder(w).Encode(Object{"task": task})
		})
		result, err := s.GetTask(context.Background(), Attachment{Key: "k", Alias: Object{"key": "k"}}, Object{
			"request_id": request, "compact": true, "wait_seconds": json.Number("3"), "until": until})
		if err != nil || result["id"] != taskID || result["resolved_device"] == nil || result["timed_out"] != nil {
			t.Fatal(result, err)
		}
		if until == "change" && count.Load() != 2 || until == "terminal" && (count.Load() != 3 || result["outcome"] != "unknown") {
			t.Error(result)
		}
	}
}

func TestTaskFilterAndInputValidation(t *testing.T) {
	var calls atomic.Int32
	s := httpStation(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		want := url.Values{"target_serial": {serial}, "key": {"k"}, "offset": {"0"}, "limit": {"20"}, "category": {"flashing"}}
		if r.Method != "GET" || r.URL.Path != "/api/tasks" || !reflect.DeepEqual(r.URL.Query(), want) {
			t.Error(r.URL)
		}
		json.NewEncoder(w).Encode(Object{"tasks": []any{}})
	})
	ctx := context.Background()
	a := Attachment{Key: "k", Serial: serial, Connection: "link"}
	for _, args := range []Object{{"limit": json.Number("51")}, {"offset": true}, {"target_id": "invalid"}} {
		if _, err := s.ListTasks(ctx, a, args); err == nil {
			t.Fatal(args)
		}
	}
	for _, args := range []Object{{"task_id": "a", "request_id": request}, {"task_id": "a", "wait_seconds": json.Number("1.0")}, {"request_id": "bad"}} {
		if _, err := s.GetTask(ctx, a, args); err == nil {
			t.Fatal(args)
		}
	}
	if _, err := s.ListTasks(ctx, Attachment{Key: "k", Connection: "link"}, Object{"connection_id": "old"}); err == nil {
		t.Fatal("stale")
	}
	if _, err := s.ListTasks(ctx, a, Object{"category": "flashing"}); err != nil || calls.Load() != 1 {
		t.Fatal(err, calls.Load())
	}
}

func TestTaskStatusSeparatesCommandAndIdentityChannels(t *testing.T) {
	task := Object{"kind": "ssh-command", "lease_channel": "ssh", "lease_generation": json.Number("4"), "session_name": "load", "result": Object{
		"ssh_receipt": Object{"identity_channel": "uart", "command": "fixture", "exit_code": nil},
	}}
	row := taskStatus(task)
	receipt := obj(obj(row, "result"), "ssh_receipt")
	if row["lease_channel"] != "ssh" || row["lease_generation"] != json.Number("4") || row["session_name"] != "load" || receipt["identity_channel"] != "uart" ||
		!has(receipt, "exit_code") || receipt["exit_code"] != nil || has(receipt, "command") {
		t.Fatal(row)
	}
}

func TestTaskStatusWaitByRequest(t *testing.T) {
	for _, mode := range []string{"terminal", "timeout", "wrong-task", "wrong-request"} {
		t.Run(mode, func(t *testing.T) {
			var calls atomic.Int32
			s := httpStation(t, func(w http.ResponseWriter, r *http.Request) {
				want := url.Values{"request_id": {request}, "lookup_actor": {"web"}, "key": {"k"}}
				if r.Method != "GET" || r.URL.Path != "/api/task" || !reflect.DeepEqual(r.URL.Query(), want) {
					t.Error(r.URL)
				}
				task := Object{"id": taskID, "request_id": request, "kind": "team-plan", "state": "running",
					"outcome": "issued", "cancel_requested": true, "cancel_effective": false,
					"progress": Object{"phase": "running", "done": 0, "total": 500}}
				if calls.Add(1) > 1 && mode != "timeout" {
					task["state"], task["outcome"] = "interrupted", "unknown"
					task["result"] = Object{"cleanup_confirmed": false, "completed_rounds": 40}
					if mode == "wrong-task" {
						task["id"] = "other"
					}
					if mode == "wrong-request" {
						task["request_id"] = "other"
					}
				}
				json.NewEncoder(w).Encode(Object{"task": task, "plan_url": "omitted"})
			})
			args := Object{"status_only": true, "request_id": request, "wait_seconds": json.Number("1"), "until": "terminal"}
			out, err := s.GetTask(t.Context(), Attachment{Key: "k", Alias: Object{"key": "k"}}, args)
			if strings.HasPrefix(mode, "wrong") {
				if err == nil || !strings.Contains(err.Error(), "invalid-task-receipt") || out != nil {
					t.Fatal("accepted changed identity", out, err)
				}
				return
			}
			task := obj(out, "task")
			result := obj(task, "result")
			if err != nil || out["resolved_device"] == nil || has(out, "plan_url") || task["id"] != taskID ||
				task["request_id"] != request || task["cancel_requested"] != true || task["cancel_effective"] != false {
				t.Fatal(out, err)
			}
			if mode == "timeout" {
				if out["timed_out"] != true || task["state"] != "running" || has(result, "completed_rounds") {
					t.Fatal("invented a terminal status or a passed count", out)
				}
			} else if calls.Load() != 2 || has(out, "timed_out") || task["outcome"] != "unknown" ||
				result["cleanup_confirmed"] != false || result["completed_rounds"] != json.Number("40") {
				t.Fatal("lost partial result", out)
			}
		})
	}
}

func TestTaskStatusListPage(t *testing.T) {
	var calls atomic.Int32
	s := httpStation(t, func(w http.ResponseWriter, r *http.Request) {
		want := url.Values{"target_serial": {serial}, "key": {"k"}, "offset": {"5"}, "limit": {"1"},
			"target_id": {taskID}, "connection_id": {"prior"}, "category": {"cases"}}
		if calls.Add(1) == 1 {
			want.Set("summary", "1")
		}
		if r.Method != "GET" || r.URL.Path != "/api/tasks" || !reflect.DeepEqual(r.URL.Query(), want) {
			t.Error(r.URL)
		}
		task := Object{"id": taskID, "state": "failed", "error": "serial", "result": Object{"cleanup_confirmed": false,
			"serial_receipt": Object{"state": "unconfirmed", "command": "private", "exit_code": nil, "wait_rx_bytes": 0}}}
		json.NewEncoder(w).Encode(Object{"tasks": []Object{task}, "has_more": true})
	})
	args := Object{"category": "cases", "target_id": taskID, "connection_id": "prior", "offset": json.Number("5"), "limit": json.Number("1")}
	a := Attachment{Key: "k", Serial: serial, Connection: "current"}
	if _, err := s.ListTasks(t.Context(), a, args); err != nil {
		t.Fatal(err)
	}
	args["status_only"] = true
	out, err := s.ListTasks(t.Context(), a, args)
	if err != nil || calls.Load() != 2 || out["has_more"] != true || len(list(out, "tasks")) != 1 {
		t.Fatal(out, err)
	}
	task := list(out, "tasks")[0].(Object)
	result := obj(task, "result")
	receipt := obj(result, "serial_receipt")
	if task["id"] != taskID || task["error"] != "serial" || result["cleanup_confirmed"] != false ||
		has(receipt, "command") || !has(receipt, "exit_code") || receipt["exit_code"] != nil || receipt["wait_rx_bytes"] != json.Number("0") {
		t.Fatal(out)
	}
}

func TestTaskStatusRejectsMissingOrWrongIdentity(t *testing.T) {
	s := httpStation(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/task" {
			json.NewEncoder(w).Encode(Object{"task": Object{"id": "other", "state": "completed"}})
			return
		}
		json.NewEncoder(w).Encode(Object{"tasks": []Object{{"state": "completed"}}})
	})
	if _, err := s.GetTask(t.Context(), Attachment{}, Object{"task_id": taskID, "status_only": true}); err == nil {
		t.Fatal("accepted a different task")
	}
	if _, err := s.ListTasks(t.Context(), Attachment{}, Object{"status_only": true}); err == nil {
		t.Fatal("accepted a task with no ID")
	}
}

func TestTaskStatusPlan(t *testing.T) {
	task := Object{
		"kind": "case-plan", "state": "running", "outcome": "issued",
		"progress": Object{"phase": "case-plan", "step": 2, "total": 4, "run_id": "current", "status": "running", "name": "omit"},
		"result": Object{"case_plan": Object{"name": "omit"}, "report": []any{
			Object{"step": 1, "kind": "titanx", "case_id": "7", "platform_task_id": 8, "completed_rounds": 499, "total_rounds": 499,
				"state": "completed", "attempts": []any{Object{"task_id": taskID, "request_id": request, "output": "omit"}}},
			Object{"step": 2, "kind": "visual", "state": "interrupted", "lease_released": false, "desktop_cleanup_confirmed": false,
				"attempts": []any{Object{"run_id": "current", "status": "failed", "outcome": "unknown"}}},
		}},
	}
	live := taskStatus(task)
	if has(live, "result") || obj(live, "progress")["run_id"] != "current" || has(obj(live, "progress"), "name") {
		t.Fatal("live status repeated prior steps or lost child identity", live)
	}
	task["state"], task["outcome"] = "interrupted", "unknown"
	row := taskStatus(task)
	b, _ := json.Marshal(row)
	report := obj(row, "result")["report"].([]Object)
	if strings.Contains(string(b), "omit") || len(report) != 2 || report[0]["completed_rounds"] != 499 ||
		report[0]["attempts"].([]Object)[0]["task_id"] != taskID || report[1]["desktop_cleanup_confirmed"] != false ||
		report[1]["lease_released"] != false || report[1]["attempts"].([]Object)[0]["outcome"] != "unknown" {
		t.Fatal(row)
	}
}

func TestTaskStatusRecoveryAndVerification(t *testing.T) {
	task := Object{"kind": "flash", "state": "failed", "outcome": "unknown",
		"result": Object{
			"control":           Object{"observation": "not-checked", "private": "omit"},
			"cleanup_confirmed": false, "write_result": "completed", "verify_result": "failed",
			"component_results":     Object{"nor": Object{"write_result": "completed"}, "system": Object{"verify_result": "failed", "private": "omit"}},
			"recovery_confirmation": Object{"confirmed_stopped": true, "reason": "omit"},
		},
		"flash": Object{"recovery_required": true, "failure": Object{"step": 4, "code": "readback", "command": "omit"},
			"serial_evidence": Object{"verified": false, "checks": "omit"}},
	}
	row := taskStatus(task)
	result, flash := obj(row, "result"), obj(row, "flash")
	raw, _ := json.Marshal(row)
	if strings.Contains(string(raw), "omit") || obj(result, "control")["observation"] != "not-checked" ||
		result["cleanup_confirmed"] != false || result["write_result"] != "completed" || result["verify_result"] != "failed" ||
		obj(obj(result, "component_results"), "system")["verify_result"] != "failed" || obj(result, "recovery_confirmation")["confirmed_stopped"] != true ||
		flash["recovery_required"] != true || obj(flash, "failure")["code"] != "readback" || row["outcome"] != "unknown" ||
		obj(flash, "serial_evidence")["verified"] != false {
		t.Fatal(row)
	}
}

func TestTaskListKeepsReceiptIdentityAndFailures(t *testing.T) {
	task := Object{
		"id": taskID, "request_id": request, "state": "running", "kind": "flash", "outcome": "unknown", "error": "failed",
		"targets": []Object{{"serial": serial, "connection_id": "prior"}}, "board_targets": []string{serial},
		"flash_targets":    []Object{{"target_id": taskID, "generation": "gen1"}},
		"cancel_requested": true, "cancel_effective": false, "cancel_requested_at": 30, "cancel_wait_seconds": 4,
		"elapsed_seconds": 34, "cancel_hint": "wait",
		"progress": Object{"phase": "writing", "done": 12, "total": 32, "details": "verbose"},
		"flash":    Object{"failure": "transfer failed", "recovery_required": true, "step_receipts": []string{"verbose"}},
		"result":   Object{"write_result": "unknown-or-partial", "verify_result": "not-completed", "source": "local", "stdout": "verbose"},
	}
	s := httpStation(t, func(w http.ResponseWriter, r *http.Request) {
		want := url.Values{"key": {"k"}, "target_serial": {serial}, "connection_id": {"prior"}, "offset": {"2"}, "limit": {"1"}}
		if r.URL.Path != "/api/tasks" || !reflect.DeepEqual(r.URL.Query(), want) {
			t.Error(r.URL)
		}
		json.NewEncoder(w).Encode(Object{"tasks": []Object{task}})
	})
	a := Attachment{Key: "k", Serial: serial, Connection: "current", Alias: Object{"key": "k"}}
	args := Object{"connection_id": "prior", "limit": json.Number("1"), "offset": json.Number("2")}
	get := func() Object {
		t.Helper()
		result, err := s.ListTasks(t.Context(), a, args)
		if err != nil || result["resolved_device"] == nil || len(list(result, "tasks")) != 1 {
			t.Fatal(result, err)
		}
		return list(result, "tasks")[0].(Object)
	}
	summary := get()
	args["compact"] = false
	full := get()
	if obj(full, "result")["stdout"] != "verbose" || obj(full, "flash")["step_receipts"] == nil {
		t.Fatal("full listing lost evidence")
	}
	delete(obj(full, "result"), "stdout")
	delete(obj(full, "flash"), "step_receipts")
	delete(obj(full, "progress"), "details")
	if !reflect.DeepEqual(summary, full) {
		t.Fatal("listing lost cancellation, failure or target details", summary)
	}
}

func TestSerialCheckInListsAndCompactTask(t *testing.T) {
	for _, state := range []string{"input-discarded", "input-unconfirmed"} {
		record := Object{"state": state, "command": "sample", "stdin_path": "/tmp/sample"}
		task := Object{"kind": "serial-command", "error": "readback", "progress": Object{"phase": "verifying-command"},
			"result": Object{"serial_receipt": record}}
		row, compact := taskListRow(task), taskView(Object{"task": task}, true)
		if compact["phase"] != "verifying-command" || obj(row, "progress")["phase"] != "verifying-command" {
			t.Fatal("missing pre-execution phase")
		}
		for _, view := range []Object{row, compact, taskStatus(task)} {
			if got := obj(obj(view, "result"), "serial_receipt"); len(got) != 1 || got["state"] != state || view["error"] != "readback" {
				t.Fatal("unexpected execution or private input in summary", got)
			}
		}
	}
}

func TestSerialWaitEvidenceInListsAndCompactTask(t *testing.T) {
	for _, n := range []any{nil, json.Number("0"), json.Number("9")} {
		record := Object{"state": "unconfirmed", "command": "sample"}
		if n != nil {
			record["wait_rx_bytes"] = n
		}
		task := Object{"kind": "serial-command", "result": Object{"serial_receipt": record}}
		for _, view := range []Object{taskListRow(task), taskView(Object{"task": task}, true), taskStatus(task)} {
			got := obj(obj(view, "result"), "serial_receipt")
			if got["wait_rx_bytes"] != n || has(got, "exit_code") || has(got, "command") {
				t.Fatal("missing count, silence and partial response must remain distinct", got)
			}
		}
	}
}

func TestWirelessCommandStatusInListAndCompactTask(t *testing.T) {
	for _, channel := range []string{"serial", "adb", "ssh"} {
		key := channel + "_receipt"
		record := Object{"state": "exited", "exit_code": 7, "command_redacted": true, "output_redacted": true,
			"command": "sample", "stdout": "output", "command_hmac": "tag"}
		task := Object{"kind": channel + "-command", "result": Object{key: record}}
		for _, view := range []Object{taskListRow(task), taskView(Object{"task": task}, true), taskStatus(task)} {
			got := obj(obj(view, "result"), key)
			if got["exit_code"] != 7 || got["state"] != "exited" || got["command_redacted"] != true ||
				got["output_redacted"] != true || len(got) != 4 {
				t.Fatal("compact receipt contains incorrect evidence", channel)
			}
		}
	}
}

func TestCompactTeamTaskIdentifiesOriginalCase(t *testing.T) {
	for _, kind := range []string{"team-plan", "board-test"} {
		data := Object{"source": "titanx", "case_id": 37, "case_code": "DEMO_1", "platform_task_id": 76,
			"completed_rounds": 1, "execution_mode": "ai_visual", "visual_sha256": strings.Repeat("c", 64),
			"platform_origin": "internal", "recent_rounds": []any{Object{"task_case_id": 52}}}
		task := Object{"kind": kind, "state": "failed", "result": data}
		got := taskView(Object{"task": task}, true)
		summary := obj(got, "result")
		if got["state"] != "failed" || summary["case_id"] != 37 || summary["case_code"] != "DEMO_1" ||
			summary["platform_task_id"] != 76 || summary["completed_rounds"] != 1 || summary["visual_sha256"] != data["visual_sha256"] ||
			summary["recent_rounds"] != nil || summary["platform_origin"] != nil {
			t.Fatal("unexpected compact team receipt", got)
		}
	}
}

func TestCompactReleaseEnvironment(t *testing.T) {
	env := Object{"debian": true, "chip": "K1", "boot_id": "01234567-0123-4567-8901-0123456789ab", "memtester": true, "raw": "private"}
	row := Object{"kind": "titanx", "release_check": "SYS-09", "project": "K3", "chip": "K1", "total_rounds": 1, "environment": env}
	parent := Object{"kind": "case-plan", "state": "completed", "result": Object{"report": []any{row}}}
	child := Object{"kind": "team-plan", "state": "completed", "result": Object{"source": "titanx", "project": "K3", "environment": env}}
	step := obj(taskView(Object{"task": parent}, true), "result")["case_results"].([]Object)[0]
	for _, v := range []Object{step, obj(taskView(Object{"task": child}, true), "result")} {
		data := obj(v, "environment")
		if v["project"] != "K3" || data["chip"] != "K1" || data["memtester"] != true || has(data, "raw") {
			t.Fatal(v)
		}
	}
	if step["release_check"] != "SYS-09" || step["chip"] != "K1" {
		t.Fatal(step)
	}
}

func TestCompactLongPlan(t *testing.T) {
	data := Object{"source": "titanx", "total_rounds": 1000, "completed_rounds": 499, "first_issue": Object{"round": 500, "status": "failed", "command": "private"}, "recent_rounds": []any{Object{"round": 1000}}}
	task := Object{"kind": "team-plan", "state": "failed", "result": data}
	for _, row := range []Object{taskView(Object{"task": task}, true), taskListRow(task), taskStatus(task)} {
		summary := obj(row, "result")
		issue := obj(summary, "first_issue")
		if summary["total_rounds"] != 1000 || summary["completed_rounds"] != 499 || issue["round"] != 500 || issue["status"] != "failed" || len(issue) != 2 || summary["recent_rounds"] != nil {
			t.Fatal("incomplete long plan summary", row)
		}
	}
}

func TestTaskCancellationProjection(t *testing.T) {
	task := Object{"id": taskID, "state": "running", "cancel_requested": true, "cancel_requested_at": json.Number("102"), "elapsed_seconds": 10, "cancel_wait_seconds": 8, "cancel_effective": false, "cancel_hint": "pending",
		"flash": Object{"verify_result": "not-completed", "write_result": "partial-or-unknown", "prepared_target_generation": "new"}}
	got := taskView(Object{"task": task}, true)
	for _, k := range []string{"cancel_requested", "cancel_requested_at", "cancel_effective", "elapsed_seconds", "cancel_wait_seconds", "cancel_hint"} {
		if got[k] != task[k] {
			t.Errorf("%s missing from %v", k, got)
		}
	}
	if obj(got, "result")["verify_result"] != "not-completed" || obj(got, "result")["prepared_target_generation"] != "new" {
		t.Fatal(got)
	}
}

func TestTaskStatusListKeepsUnscopedAndSharedTargets(t *testing.T) {
	s := httpStation(t, func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(Object{"tasks": []Object{
			{"id": taskID, "board_targets": []string{serial}},
			{"id": taskID, "board_targets": []string{serial, "other"}},
		}})
	})
	for _, a := range []Attachment{{}, {Key: "k", Serial: serial}} {
		out, err := s.ListTasks(t.Context(), a, Object{"status_only": true})
		if err != nil {
			t.Fatal(err)
		}
		rows := list(out, "tasks")
		if has(rows[0].(Object), "board_targets") != (a.Key == "") || len(list(rows[1].(Object), "board_targets")) != 2 {
			t.Fatal(out)
		}
	}
}

func TestImageRetryReceipts(t *testing.T) {
	id, next := strings.Repeat("b", 24), strings.Repeat("d", 24)
	flash := Object{"operation": "image-preparation", "native_image_prepare": true, "attempt_id": id, "write_result": "not-started", "cleanup_confirmed": true, "recovery_required": false,
		"recovery_confirmation": Object{"attempt_id": id, "actor": "collector", "process_stopped_confirmed": true, "reason": "private reason", "retry_task_id": next}}
	original := Object{"id": id, "kind": "image-prepare", "state": "interrupted", "outcome": "unknown", "flash": flash}
	pending := Object{"id": id, "kind": "image-prepare", "state": "interrupted", "image_recovery_pending": true, "flash": Object{"recovery_required": true}}
	if taskStatus(pending)["image_recovery_pending"] != true || !strings.Contains(MCPTaskProgress(pending), "自动") {
		t.Error("pending cleanup looks like a request for manual release")
	}
	final, failed := MCPTaskResult(original)
	if !failed || !strings.Contains(MCPTaskProgress(original), "重新准备") {
		t.Fatal(final)
	}
	for _, v := range []Object{obj(taskStatus(original), "flash"), obj(taskListRow(original), "flash"), obj(taskView(Object{"task": original}, true), "result"), obj(obj(final, "task"), "flash")} {
		proof := obj(v, "recovery_confirmation")
		if proof["retry_task_id"] != next || proof["process_stopped_confirmed"] != true || proof["reason"] != nil {
			t.Fatal(v)
		}
	}
	proof := obj(flash, "recovery_confirmation")
	for _, tc := range []struct {
		target Object
		key    string
		value  any
	}{
		{proof, "actor", "web"}, {proof, "attempt_id", next}, {proof, "retry_task_id", id},
		{flash, "retry_of", next}, {flash, "cleanup_confirmed", false}, {flash, "write_result", "started"},
		{original, "state", "failed"}, {original, "id", nil},
	} {
		saved, exists := tc.target[tc.key]
		tc.target[tc.key] = tc.value
		if strings.Contains(MCPTaskProgress(original), "retry_task_id") || obj(obj(taskStatus(original), "flash"), "recovery_confirmation")["retry_task_id"] != nil {
			t.Errorf("unverified link via %s", tc.key)
		}
		if exists {
			tc.target[tc.key] = saved
		} else {
			delete(tc.target, tc.key)
		}
	}
	delete(flash, "recovery_confirmation")
	flash["retry_of"] = id
	flash["attempt_id"] = next
	retry := Object{"id": next, "kind": "image-prepare", "state": "running", "flash": flash}
	for _, v := range []Object{obj(taskStatus(retry), "flash"), obj(taskListRow(retry), "flash"), obj(taskView(Object{"task": retry}, true), "result")} {
		if v["retry_of"] != id {
			t.Fatal(v)
		}
	}
	retry["kind"] = "flash"
	if obj(taskStatus(retry), "flash")["retry_of"] != nil {
		t.Fatal("non-image link")
	}
}
