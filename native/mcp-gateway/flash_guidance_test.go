package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationapi"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Exercise discovery and resource reads with the SDK's negotiated protocol.
// Loading either form of the guide must not contact a device or create a task.
func TestFlashGuideClient(t *testing.T) {
	const guide = "# Flash guide\n\n核对板号"
	c := catalog{
		FlashPrompt: &flashPrompt{Name: "decklab-flash", Text: guide},
		Tools:       []*mcp.Tool{{Name: "start_flash", InputSchema: map[string]any{"type": "object"}}},
		api: stationapi.InProcess(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			t.Error("guide request reached the station API")
		})),
	}
	handler, err := serveCatalog(c)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("Authorization", "Bearer example")
		handler.ServeHTTP(w, r)
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "guide-test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: server.URL + "/mcp"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	list, err := session.ListResources(ctx, nil)
	if err != nil || len(list.Resources) != 1 || list.Resources[0].URI != flashGuideURI {
		t.Fatalf("resource list: %v %v", list, err)
	}
	read, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: list.Resources[0].URI})
	if err != nil || len(read.Contents) != 1 || read.Contents[0].Text != guide {
		t.Fatalf("resource read: %v %v", read, err)
	}
	tools, err := session.ListTools(ctx, nil)
	if err != nil || len(tools.Tools) != 1 || tools.Tools[0].Name != "start_flash" {
		t.Fatalf("tool list after guide: %v %v", tools, err)
	}
}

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
	inventoryID, loaded := strings.Repeat("c", 24), strings.Repeat("d", 24)
	var requests, streams, capabilities, probes, inspections atomic.Int32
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
		case "/api/flash-capabilities":
			capabilities.Add(1)
			q := r.URL.Query()
			if r.Method != "GET" || q.Get("target_id") != id || q.Get("target_generation") != gen || q.Get("serial") != "BOARD-1" {
				w.WriteHeader(http.StatusForbidden)
				write(doc{"error": "USB flash target board identity changed"})
				return
			}
			write(doc{"board_serial": "BOARD-1", "chip": "k1", "binding_revision": 1, "storage_inventory_supported": true,
				"storage_inventory_scope": "physical", "storage_inventory_versions_supported": false})
		case "/api/task-start":
			inspections.Add(1)
			var q doc
			if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&q) != nil || q["target_id"] != id ||
				q["target_generation"] != gen || q["serial"] != "BOARD-1" || q["kind"] != "nor-backup" ||
				q["inventory_only"] != true || q["read_system"] != true || q["include_versions"] != false ||
				q["binding_revision"] != float64(1) || q["artifact_id"] != nil {
				t.Error("K1 inspection lost the verified target or requested more than system disk inventory")
			}
			w.WriteHeader(http.StatusAccepted)
			write(doc{"task": doc{"id": inventoryID, "kind": "flash", "state": "queued", "request_id": q["request_id"],
				"flash_targets": []doc{{"target_id": id, "generation": gen}}, "flash": doc{"operation": "storage-inventory"}}})
		case "/api/flash-target":
			probes.Add(1)
			var q doc
			if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&q) != nil || q["target_id"] != id || q["target_generation"] != gen || q["serial"] != "BOARD-1" {
				t.Error("probe lost the verified USB target")
			}
			write(doc{"ok": true, "target": doc{"serial": "BOARD-1"}})
		case "/api/flash-stream":
			streams.Add(1)
			var q doc
			if err := json.NewDecoder(r.Body).Decode(&q); err != nil || q["system_storage"] != "" || q["target_generation"] != gen {
				t.Errorf("unexpected submission: %+v %v", q, err)
			}
			w.WriteHeader(409)
			write(doc{"ok": false, "code": "stream-prepare-required", "target_id": id, "target_generation": gen, "error": "use prepare_stream_flash first", "private": "do-not-echo"})
		case "/api/task-cancel", "/api/task":
			if r.URL.Query().Get("id") == inventoryID {
				write(doc{"task": doc{"id": inventoryID, "kind": "flash", "state": "completed", "request_id": "inspect-k1",
					"result": doc{"target_generation": loaded, "write_result": "not-started", "storage_inventory": doc{
						"inventory_scope": "physical", "read_only": true, "default_storage": "", "storages": []doc{
							{"id": "mmc:2", "media_type": "emmc", "capacity_verified": false, "capacity_source": "mmc-info",
								"partitions": []doc{{"name": "rootfs", "offset": 1048576, "size": 67108864}}},
							{"id": "nvme:0", "capacity_verified": true, "size": 1 << 30, "partitions": []doc{}},
						}}}}})
				return
			}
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
	verified := doc{"target_id": id, "target_generation": gen, "serial": "BOARD-1"}
	for _, name := range []string{"flash_capabilities", "probe_flash_target"} {
		result := call("tools/call", doc{"name": name, "arguments": doc{"target": verified}})
		if result["isError"] == true || result["structuredContent"] == nil {
			t.Errorf("%s: %+v", name, result)
		}
	}
	if capabilities.Load() != 2 || probes.Load() != 1 {
		t.Errorf("capability queries=%d probes=%d", capabilities.Load(), probes.Load())
	}
	inspect := call("tools/call", doc{"name": "inspect_flash_disks", "arguments": doc{
		"target": verified, "binding_revision": 1, "request_id": "inspect-k1"}})
	if inspect["isError"] == true || inspections.Load() != 1 || capabilities.Load() != 3 ||
		inspect["structuredContent"].(doc)["task"].(doc)["id"] != inventoryID {
		t.Fatal(inspect)
	}
	status := call("tools/call", doc{"name": "get_task", "arguments": doc{"task_id": inventoryID}})
	result := status["structuredContent"].(doc)["task"].(doc)["result"].(doc)
	list := result["storage_inventory"].(doc)
	disks := list["storages"].([]any)
	if result["target_generation"] != loaded || result["write_result"] != "not-started" || list["inventory_scope"] != "physical" ||
		list["read_only"] != true || list["default_storage"] != "" || len(disks) != 2 || disks[1].(doc)["id"] != "nvme:0" ||
		disks[0].(doc)["id"] != "mmc:2" || disks[0].(doc)["capacity_verified"] != false ||
		disks[0].(doc)["partitions"].([]any)[0].(doc)["name"] != "rootfs" {
		t.Fatal(status)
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
