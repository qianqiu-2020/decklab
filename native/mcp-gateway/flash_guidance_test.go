package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"decklab/mcp-gateway/internal/stationapi"
)

// Exercise the actual installed catalog and MCP serialization, including
// clients that show only text and those that read structuredContent.
func TestFlashToolGuidance(t *testing.T) {
	type doc = map[string]any
	data, err := os.ReadFile("mcp-catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	var c catalog
	if err = json.Unmarshal(data, &c); err != nil {
		t.Fatal(err)
	}
	id, gen := strings.Repeat("a", 24), strings.Repeat("b", 24)
	var requests, streams atomic.Int32
	c.api = stationapi.InProcess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		write := func(v doc) {
			if err := json.NewEncoder(w).Encode(v); err != nil {
				t.Error(err)
			}
		}
		switch r.URL.Path {
		case "/api/devices":
			write(doc{"devices": []any{doc{"key": "board", "serial": "BOARD-1", "connection_id": "here", "alive": true}}})
		case "/api/input-owner":
			write(doc{"input_owner": doc{"generation": 5, "scope": "board"}})
		case "/api/flash-stream":
			streams.Add(1)
			var q doc
			if err := json.NewDecoder(r.Body).Decode(&q); err != nil || q["system_storage"] != "" || q["target_generation"] != gen {
				t.Errorf("unexpected submission: %+v %v", q, err)
			}
			w.WriteHeader(409)
			write(doc{"ok": false, "code": "stream-prepare-required", "target_id": id, "target_generation": gen, "error": "use prepare_stream_flash first", "private": "do-not-echo"})
		case "/api/task-cancel", "/api/task":
			write(doc{"task": doc{"id": id, "kind": "image-prepare", "state": "running", "progress": doc{"phase": "checking-payloads"}, "cancel_requested": true, "cancel_requested_at": 110, "cancel_effective": false, "cancel_hint": "pending", "elapsed_seconds": 20, "created": 100, "updated": 120}})
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	}))
	handler, err := serveCatalog(c)
	if err != nil {
		t.Fatal(err)
	}
	call := func(method string, params doc) doc {
		t.Helper()
		wire, _ := json.Marshal(doc{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/mcp", bytes.NewReader(wire))
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Mcp-Protocol-Version", "2025-11-25")
		req.Header.Set("Authorization", "Bearer example")
		req.Header.Set("X-DeckLab-MCP-Owner", "1")
		req.Header.Set("X-DeckLab-MCP-Caller", "mcpc-0123456789abcdef")
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		var response struct {
			Result doc `json:"result"`
		}
		if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &response) != nil || response.Result == nil || strings.Contains(res.Body.String(), "do-not-echo") {
			t.Fatalf("invalid response %d: %.600s", res.Code, res.Body.String())
		}
		return response.Result
	}
	init := call("initialize", doc{"protocolVersion": "2025-11-25", "clientInfo": doc{"name": "test", "version": "1"}, "capabilities": doc{}})
	if !strings.Contains(init["instructions"].(string), "result.stream_preparation") {
		t.Fatal(init)
	}
	target := doc{"target_id": id, "target_generation": gen}
	for _, tc := range []struct {
		name  string
		args  doc
		field string
	}{
		{"flash_capabilities", doc{"target": "do-not-echo"}, "target"},
		{"flash_capabilities", doc{"target": doc{"target_id": id}}, "target.target_generation"},
		{"flash_capabilities", doc{"target": doc{"target_generation": gen}}, "target.target_id"},
		{"get_flash_events", doc{"task_id": id, "target": doc{"target_id": id, "target_generation": 2}}, "target.target_generation"},
		{"inspect_flash_disks", doc{"target": target, "request_id": "example-inspect"}, "binding_revision"},
		{"start_flash", doc{"target": doc{"target_id": id}, "plan_id": id, "binding_revision": 1, "request_id": "example-start"}, "target.target_generation"},
		{"stream_flash", doc{"target": doc{"device": "board"}, "url": "do-not-echo", "request_id": "example-stream"}, "target.target_id"},
		{"stream_flash", doc{"target": doc{"target_id": id, "target_generation": 1}, "url": "do-not-echo", "request_id": "example-stream"}, "target.target_generation"},
		{"stream_flash", doc{"target": doc{"target_id": id, "target_generation": "do-not-echo"}, "url": "do-not-echo", "request_id": "example-stream"}, "target.target_generation"},
		{"preview_flash", doc{"target": target, "artifact_id": id, "mode": "full", "binding_revision": 1}, "request_id"},
	} {
		result := call("tools/call", doc{"name": tc.name, "arguments": tc.args})
		content := result["structuredContent"].(doc)
		text := result["content"].([]any)[0].(doc)["text"].(string)
		if result["isError"] != true || content["ok"] != false || content["field"] != tc.field || content["code"] != "invalid-arguments" || !strings.Contains(text, tc.field) || requests.Load() != 0 {
			t.Errorf("%s: %+v", tc.name, result)
		}
	}
	for _, name := range []string{"claim_board", "release_board"} {
		result := call("tools/call", doc{"name": name, "arguments": doc{"device": "board"}})
		content := result["structuredContent"].(doc)
		if content["code"] != "lease-proof-unavailable" || !strings.Contains(content["hint"].(string), "expected_generation=input_owner.generation") || !strings.Contains(content["hint"].(string), "operator confirms") {
			t.Fatal(result)
		}
	}
	for _, name := range []string{"stream_flash", "prepare_stream_flash"} {
		args := doc{"target": target, "url": "https://images.example.test/k3/os.tar.gz", "request_id": "example-stream"}
		if name == "prepare_stream_flash" {
			args["binding_revision"] = 1
		}
		result := call("tools/call", doc{"name": name, "arguments": args})
		content := result["structuredContent"].(doc)
		if content["code"] != "stream-prepare-required" || content["status"] != float64(409) || content["target_generation"] != gen || !strings.Contains(content["hint"].(string), "prepare_stream_flash") {
			t.Fatal(result)
		}
	}
	if streams.Load() != 2 {
		t.Fatal("unexpected stream submission count", streams.Load())
	}
	for _, name := range []string{"cancel_task", "get_task"} {
		args := doc{"task_id": id}
		if name == "get_task" {
			args["compact"] = true
		}
		result := call("tools/call", doc{"name": name, "arguments": args})
		task := result["structuredContent"].(doc)
		if name == "cancel_task" {
			task = task["task"].(doc)
		}
		if task["cancel_effective"] != false || task["cancel_requested_at"] != float64(110) || task["cancel_hint"] == nil || task["elapsed_seconds"] == nil {
			t.Fatal(result)
		}
	}
}
