package main

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// Compare the complete JSON-RPC response, including both MCP representations.
// Synthetic progress and plan data only, no board or live station.
func TestMCPFlashEventBudget(t *testing.T) {
	type doc = map[string]any
	const id = "abcdef0123456789abcdef01"
	var events []doc
	for i := 1; i <= 103; i++ {
		events = append(events, doc{"cursor": i, "event": "progress", "phase": "writing", "done": i, "total": 104,
			"storage": "mmc:0", "partition": "system", "invocation": "write-1", "step_started_ms": 120, "elapsed_ms": i * 5})
	}
	events[102] = doc{"cursor": 103, "event": "executor-error", "boundary": "usb-bulk-write", "code": "protocol-failed"}
	details := doc{"request_id": "request-0001", "write_result": "unknown", "recovery_required": true,
		"plan": doc{"description": strings.Repeat("test", 4096)}}
	probe := receiptProbe(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		after, err := strconv.Atoi(q.Get("after"))
		if err != nil || after < 0 || after > len(events) || q.Get("id") != id || r.Method != "GET" ||
			r.URL.Path != "/api/flash-events" || r.Header.Get("Authorization") != "Bearer example" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(400)
			return
		}
		next := min(after+100, len(events))
		page := doc{"events": events[after:next], "next_after": next, "next_cursor": next,
			"has_more": next < len(events), "truncated_before": false, "gap": false, "details": details}
		if q.Get("include_task") == "1" {
			page["task_id"], page["state"], page["outcome"], page["error"] = id, "failed", "unknown", "USB disconnected"
		}
		json.NewEncoder(w).Encode(page)
	})
	call := func(args doc, fail bool) (doc, int) {
		t.Helper()
		args["task_id"] = id
		raw, n := probe("get_flash_events", args, nil, fail)
		if fail {
			return nil, n
		}
		return decodeTestReceipt(t, raw), n
	}
	for _, invalid := range []doc{{"limit": 0}, {"limit": 101}, {"limit": 1.5}, {"compact": "true"}} {
		call(invalid, true)
	}
	full, fullBytes := call(doc{}, false)
	explicit, _ := call(doc{"compact": false}, false)
	if !reflect.DeepEqual(full, explicit) || len(full["events"].([]any)) != 100 || full["task_id"] != nil ||
		full["next_after"] != 100.0 || full["next_cursor"] != 100.0 || full["has_more"] != true || !reflect.DeepEqual(full["details"], details) {
		t.Fatal("default archived page changed")
	}
	short, shortBytes := call(doc{"limit": 20}, false)
	brief, briefBytes := call(doc{"compact": true}, false)
	if len(short["events"].([]any)) != 20 || short["next_after"] != 20.0 || short["next_cursor"] != 20.0 ||
		short["has_more"] != true || !reflect.DeepEqual(short["details"], details) ||
		brief["next_after"] != 20.0 || brief["details"].(doc)["plan"] != nil || briefBytes >= shortBytes {
		t.Fatal("smaller page lost the cursor, changed full details or did not reduce size")
	}
	var seen int
	for {
		if seen >= len(events) || brief["task_id"] != id || brief["outcome"] != "unknown" || brief["state"] != "failed" ||
			brief["error"] != "USB disconnected" || brief["details"].(doc)["write_result"] != "unknown" ||
			brief["details"].(doc)["recovery_required"] != true || brief["truncated_before"] != false {
			t.Fatal("lost original outcome or stalled page")
		}
		for _, raw := range brief["events"].([]any) {
			event := raw.(doc)
			seen++
			if event["cursor"] != float64(seen) || seen == 103 && (event["code"] != "protocol-failed" || event["boundary"] != "usb-bulk-write") {
				t.Fatal("event omitted or replaced", event)
			}
		}
		if brief["next_after"] != float64(seen) || brief["has_more"] != (seen < len(events)) {
			t.Fatal("wrong continuation")
		}
		if seen == len(events) {
			break
		}
		brief, _ = call(doc{"compact": true, "after": brief["next_after"], "limit": 17}, false)
	}
	_, oldIdle := call(doc{"after": seen}, false)
	empty, newIdle := call(doc{"compact": true, "after": seen, "wait_seconds": 30}, false)
	if len(empty["events"].([]any)) != 0 || empty["next_after"] != float64(seen) || empty["state"] != "failed" ||
		empty["outcome"] != "unknown" || newIdle > 1024 || newIdle >= oldIdle {
		t.Fatal("empty page hid the original result or repeated plan data")
	}
	t.Logf("MCP bytes (16 KiB synthetic plan): default 100 events %d, same 20 events %d -> %d, empty %d -> %d", fullBytes, shortBytes, briefBytes, oldIdle, newIdle)
}
