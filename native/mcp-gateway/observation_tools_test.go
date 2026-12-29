package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"decklab/mcp-gateway/internal/stationlog"
	"decklab/mcp-gateway/internal/teamrounds"
)

// Compare the same question (which board, who owns it, how did the boot
// end?) on the actual MCP wire, including both client representations.
// This is an explicit call sequence, not a prediction of model behaviour.
func TestMCPObservationBudget(t *testing.T) {
	type doc = map[string]any
	const step = 5120
	const prompt = "test login:"
	boot := strings.Repeat("a", 128*step) + prompt
	var devices []doc
	var directories, taskReads atomic.Int32
	owner := doc{"scope": "board", "generation": 7, "state": "active"}
	var tasks, boots []doc
	for i := range 20 {
		tasks = append(tasks, doc{
			"id": fmt.Sprintf("%024x", i), "kind": "serial-command", "state": "completed", "outcome": "observed",
			"created": 1000 - i, "updated": 1001 - i, "cancel_requested": false, "cancel_effective": false, "error": "",
			"targets": []doc{{"serial": "s0", "connection_id": "link0"}},
			"result":  doc{"serial_receipt": doc{"state": "exited", "exit_code": 0, "stdout": strings.Repeat("log\n", 256)}},
		})
	}
	rounds := teamrounds.Archive{Job: "sample-job", Case: 12, States: make([]string, 1000)}
	for i := range rounds.States {
		rounds.States[i] = "uncertain"
		if i < 499 {
			rounds.States[i] = "passed"
		}
	}
	var recent []doc
	for n := len(rounds.States) - teamrounds.Recent + 1; n <= len(rounds.States); n++ {
		recent = append(recent, rounds.Row(n))
	}
	plan := doc{
		"id": strings.Repeat("b", 24), "kind": "team-plan", "request_id": "long-run-1",
		"state": "failed", "outcome": "observed", "error": "incomplete", "updated": 1100, "elapsed_seconds": 7200,
		"progress": doc{"phase": "team-test-incomplete", "done": 499, "total": 1000},
		"result": doc{
			"source": "titanx", "case_id": 42, "platform_task_id": 101, "case_code": "SAMPLE_42",
			"case_name": "Power cycle and check", "target": "pc", "script_sha256": strings.Repeat("a", 64),
			"execution_mode": "script", "cleanup_confirmed": true, "completed_rounds": 499, "total_rounds": 1000,
			"first_issue": rounds.Row(500), "recent_rounds": recent,
		},
	}
	for i := range 1000 {
		boots = append(boots, doc{
			"id": fmt.Sprintf("boot-%016x", i), "number": 1000 - i, "size": 1024, "marker": "Linux",
			"started": "2026-01-01 00:00:00", "ended": "2026-01-01 00:00:01", "files": 1,
			"dates": []string{"2026-01-01"}, "cross_day": false, "alias": "",
			"start_file": "serial-20260101.log", "start_off": 1024 * (999 - i),
		})
	}
	archive := doc{"boots": boots, "files": []doc{{"name": "serial-20260101.log"}}, "connections": []doc{}, "current_boot": boots[0]["id"]}
	probe := receiptProbe(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer example" {
			t.Error("unexpected write or caller")
		}
		serialKey := "serial"
		if r.URL.Path == "/api/tasks" {
			serialKey = "target_serial"
		}
		if r.URL.Path != "/api/devices" && r.URL.Path != "/api/task" && (q.Get("key") != "k0" || q.Get(serialKey) != "s0") {
			t.Error("lost exact device")
		}
		switch r.URL.Path {
		case "/api/devices":
			directories.Add(1)
			json.NewEncoder(w).Encode(doc{"server_time": 10, "registry_degraded": false, "devices": devices})
		case "/api/input-owner":
			json.NewEncoder(w).Encode(doc{"input_owner": owner})
		case "/api/tasks":
			taskReads.Add(1)
			if q.Get("limit") != "20" || q.Get("offset") != "0" {
				t.Error(q)
			}
			json.NewEncoder(w).Encode(doc{"tasks": tasks})
		case "/api/task":
			taskReads.Add(1)
			if len(q) != 1 || q.Get("id") != plan["id"] {
				t.Error(q)
			}
			json.NewEncoder(w).Encode(doc{"task": plan})
		case "/api/logs":
			if q.Get("view") != "page" || q.Get("limit") != "10" || q.Get("connection_id") != "link0" {
				t.Error(q)
			}
			// Exercise the compatibility path that receives the full index.
			json.NewEncoder(w).Encode(archive)
		case "/api/boot-log":
			if q.Get("id") != "boot-1" || q.Get("connection_id") != "link0" || q.Get("view") != "bytes" {
				t.Error(q)
			}
			// The old collector ignores view=bytes. The MCP adapter must
			// still produce just one page, without a second request.
			page := stationlog.Body([]byte(boot), 0, int64(len(boot)))
			page["id"] = "boot-1"
			if q.Get("tail") == "1" {
				page = stationlog.Body([]byte(boot[len(boot)-2048:]), int64(len(boot)-2048), int64(len(boot)))
				page["id"], page["view"], page["current"] = "boot-1", "bytes", true
			}
			json.NewEncoder(w).Encode(page)
		case "/api/session":
			if q.Get("connection_id") != "link0" || q.Get("include_owner") != "1" || q.Get("window") != "page" || q.Get("off") != "12" || q.Get("wait_seconds") != "5" {
				t.Error(q)
			}
			json.NewEncoder(w).Encode(doc{"key": "k0", "sid": "serial", "input_owner": owner, "data_b64": "", "off": 12})
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	})
	call := func(name string, args doc) (doc, int) {
		t.Helper()
		raw, n := probe(name, args, nil, false)
		return decodeTestReceipt(t, raw), n
	}
	for _, count := range []int{4, 20} {
		devices = nil
		for i := range count {
			suffix := fmt.Sprint(i)
			line := doc{"text": strings.Repeat("line", 32), "at": 100}
			devices = append(devices, doc{
				"key": "k" + suffix, "serial": "s" + suffix, "connection_id": "link" + suffix, "dev": "COM" + suffix, "alive": true, "input_owner": owner,
				"links":         doc{"uart": doc{"state": "connected", "capabilities": []string{"serial"}}},
				"recent_output": []doc{line, line, line}, "ssh_settings": doc{"enabled": false}, "last_line": line["text"],
			})
		}
		full, before := call("list_devices", doc{"compact": false})
		brief, after := call("list_devices", doc{})
		first := brief["devices"].([]any)[0].(doc)
		if len(brief["devices"].([]any)) != count || first["connection_id"] != "link0" || first["dev"] != "COM0" || first["links"].(doc)["uart"] != "connected" ||
			first["recent_output"] != nil || full["devices"].([]any)[0].(doc)["recent_output"] == nil || after >= before {
			t.Fatal("default projection dropped identity, leaked details or did not reduce the listing")
		}
		subset, _ := call("list_devices", doc{"device": "s0", "compact": false})
		if len(subset["devices"].([]any)) != 1 || !reflect.DeepEqual(subset["devices"].([]any)[0], full["devices"].([]any)[0]) {
			t.Fatal("detailed lookup did not recover the original row")
		}
		old := before
		for range 2 {
			lease, size := call("get_input_owner", doc{"device": "s0"})
			if !reflect.DeepEqual(lease["input_owner"], first["input_owner"]) {
				t.Fatal("lease missing from list")
			}
			old += size
		}
		var last doc
		for off := len(boot) - 3*step; off < len(boot); off += step {
			page, size := call("read_boot", doc{"device": "s0", "boot_id": "boot-1", "limit": step, "offset": off})
			if page["off"] != float64(off+step) || page["more"] != (off+step < len(boot)) || page["data"] != boot[off:off+step] {
				t.Fatal("lost boot cursor")
			}
			last = page
			old += size
		}
		tail, size := call("read_boot", doc{"device": "s0", "boot_id": "boot-1", "limit": 2048, "tail": true})
		if !strings.HasSuffix(last["data"].(string), tail["data"].(string)) || !strings.HasSuffix(tail["data"].(string), prompt) ||
			tail["off"] != last["off"] || tail["more"] != false || tail["current"] != true || tail["truncated_bytes"] != float64(len(boot)-2048) || size+after >= old {
			t.Fatal("single tail did not preserve the requested boot evidence")
		}
		wait, n := call("read_terminal", doc{"device": "s0", "connection_id": "link0", "mode": "page", "limit": 2048, "offset": 12, "wait_seconds": 5})
		if wait["off"] != float64(12) || wait["data"] != "" || !reflect.DeepEqual(wait["input_owner"], first["input_owner"]) {
			t.Fatal("live wait did not retain ownership and cursor")
		}
		// A monitor that already selected its board needs only one call.
		// Keep the byte cursor even at EOF so the next check reads only new data.
		guard := doc{"device": "s0", "connection_id": "link0", "boot_id": "boot-1", "include_status": true, "offset": last["off"]}
		idle, idleBytes := call("read_boot", guard)
		snapshot, ok := idle["device_status"].(doc)
		if !ok || snapshot["key"] != "k0" || snapshot["serial"] != "s0" || snapshot["connection_id"] != "link0" ||
			snapshot["alive"] != true || !reflect.DeepEqual(snapshot["input_owner"], first["input_owner"]) ||
			idle["off"] != last["off"] || idle["data"] != "" || idle["more"] != false || idleBytes >= 1024 {
			t.Fatalf("idle observation lost cursor or status: %.320v", idle)
		}
		original := boot
		boot += "additional line\n"
		appended, appendBytes := call("read_boot", guard)
		if appended["data"] != "additional line\n" || appended["start_off"] != idle["off"] || appended["off"] != float64(len(boot)) {
			t.Fatal("observation reread the prefix or dropped a new line")
		}
		boot = original
		t.Logf("selected device + same boot: no change %d bytes, one new line %d bytes, one call each", idleBytes, appendBytes)
		t.Logf("%d devices: list %d -> %d bytes; boot end + owner (6 calls -> 2) %d -> %d bytes; single idle wait %d bytes", count, before, after, old, size+after, n)
	}
	detailed, fullBytes := call("list_tasks", doc{"device": "s0", "limit": 20, "compact": false})
	brief, briefBytes := call("list_tasks", doc{"device": "s0", "limit": 20})
	receipt := func(row any) doc { return row.(doc)["result"].(doc)["serial_receipt"].(doc) }
	rows := brief["tasks"].([]any)
	if len(rows) != 20 || rows[0].(doc)["state"] != "completed" || receipt(rows[0])["exit_code"] != float64(0) ||
		receipt(rows[0])["stdout"] != nil || receipt(detailed["tasks"].([]any)[0])["stdout"] == nil || briefBytes >= fullBytes {
		t.Fatal("unexpected task projection")
	}
	status, statusBytes := call("list_tasks", doc{"device": "s0", "limit": 20, "status_only": true})
	items := status["tasks"].([]any)
	if len(items) != len(rows) || items[0].(doc)["targets"] != nil || !reflect.DeepEqual(receipt(items[0]), receipt(rows[0])) ||
		statusBytes >= briefBytes || status["device_status"] != nil {
		t.Fatal("status_only lost command status or kept repeated metadata")
	}
	t.Logf("20 command tasks with 1 KiB output each: full %d, compact %d, status_only %d bytes", fullBytes, briefBytes, statusBytes)
	monitored, _ := call("list_tasks", doc{"device": "s0", "limit": 20, "include_status": true})
	if !reflect.DeepEqual(monitored["tasks"], brief["tasks"]) || monitored["device_status"].(doc)["connection_id"] != "link0" || brief["device_status"] != nil {
		t.Fatal("task list with status changed the task query")
	}
	beforeDirs, beforeTasks := directories.Load(), taskReads.Load()
	live, _ := call("list_tasks", doc{"device": "s0", "status_only": true, "compact": false, "include_status": true})
	if directories.Load() != beforeDirs+1 || taskReads.Load() != beforeTasks+1 ||
		!reflect.DeepEqual(live["tasks"], status["tasks"]) || !reflect.DeepEqual(live["device_status"], monitored["device_status"]) {
		t.Fatal("status_only changed live device selection")
	}
	fullPlan, fullSize := call("get_task", doc{"task_id": plan["id"]})
	briefPlan, briefSize := call("get_task", doc{"task_id": plan["id"], "compact": true, "status_only": false})
	statusPlan, statusSize := call("get_task", doc{"task_id": plan["id"], "compact": true, "status_only": true})
	if directories.Load() != beforeDirs+1 || taskReads.Load() != beforeTasks+4 {
		t.Fatal("task lookup added an inventory scan or repeated the receipt request")
	}
	row := statusPlan["task"].(doc)
	result := row["result"].(doc)
	if fullPlan["task"].(doc)["result"].(doc)["recent_rounds"] == nil || briefPlan["id"] != row["id"] ||
		briefPlan["result"].(doc)["script_sha256"] == nil || result["script_sha256"] != nil || result["recent_rounds"] != nil ||
		row["state"] != "failed" || row["request_id"] != plan["request_id"] || result["completed_rounds"] != float64(499) ||
		result["first_issue"].(doc)["status"] != "uncertain" || result["cleanup_confirmed"] != true ||
		statusSize >= briefSize || briefSize >= fullSize {
		t.Fatal("status_only lost established rounds or included large evidence")
	}
	t.Logf("1000-round plan with 20 recent receipts: full %d, compact %d, status_only %d bytes", fullSize, briefSize, statusSize)
	// Recreate the previous unpaged JSON-RPC response with the same encoder.
	legacy := func(v doc) int {
		b, err := json.Marshal(doc{"jsonrpc": "2.0", "id": 1, "result": stationResult(v)})
		if err != nil {
			t.Fatal(err)
		}
		return len(b)
	}
	if n := legacy(doc{"tasks": tasks}); n != fullBytes {
		t.Fatalf("old framing differs from MCP: %d, %d", n, fullBytes)
	}
	before := legacy(archive)
	page, after := call("list_logs", doc{"device": "s0"})
	last, _ := call("list_logs", doc{"device": "s0", "offset": 990, "compact": false})
	if len(page["boots"].([]any)) != 10 || page["next_offset"] != float64(10) || page["more"] != true ||
		page["boots"].([]any)[0].(doc)["start_file"] != nil || last["boots"].([]any)[9].(doc)["start_file"] == nil ||
		last["boots"].([]any)[9].(doc)["id"] != boots[999]["id"] || last["more"] != false || after >= before {
		t.Fatal("archive page did not bound the index or recover original metadata")
	}
	t.Logf("1000 boots, newest lookup: %d -> %d bytes", before, after)
}
