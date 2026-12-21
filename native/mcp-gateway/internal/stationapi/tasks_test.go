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
		for _, view := range []Object{row, compact} {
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
		for _, view := range []Object{taskListRow(task), taskView(Object{"task": task}, true)} {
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
		for _, view := range []Object{taskListRow(task), taskView(Object{"task": task}, true)} {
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

func TestCompactLongPlan(t *testing.T) {
	data := Object{"source": "titanx", "total_rounds": 1000, "completed_rounds": 499, "first_issue": Object{"round": 500, "status": "failed", "command": "private"}, "recent_rounds": []any{Object{"round": 1000}}}
	task := Object{"kind": "team-plan", "state": "failed", "result": data}
	for _, row := range []Object{taskView(Object{"task": task}, true), taskListRow(task)} {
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
