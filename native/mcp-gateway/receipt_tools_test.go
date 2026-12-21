package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationapi"
)

// Use the real gateway and a synthetic read-only collector to measure the
// complete JSON-RPC response, including both client representations.
func receiptProbe(t *testing.T, source http.HandlerFunc) func(string, map[string]any, any, bool) (string, int) {
	t.Helper()
	type doc = map[string]any
	var c catalog
	data, err := os.ReadFile("mcp-catalog.json")
	if err != nil || json.Unmarshal(data, &c) != nil {
		t.Fatal("cannot load catalogue", err)
	}
	c.api = stationapi.InProcess(source)
	handler, err := serveCatalog(c)
	if err != nil {
		t.Fatal(err)
	}
	return func(name string, args doc, meta any, wantError bool) (string, int) {
		t.Helper()
		params := doc{"name": name, "arguments": args}
		if meta != nil {
			params["_meta"] = doc{"io.decklab/structuredOnly": meta}
		}
		wire, err := json.Marshal(doc{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": params})
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(wire))
		r.Header.Set("Accept", "application/json, text/event-stream")
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Mcp-Protocol-Version", "2025-11-25")
		r.Header.Set("Authorization", "Bearer example")
		r.Header.Set("X-DeckLab-MCP-Caller", "mcpc-0123456789abcdef")
		r.Header.Set("X-DeckLab-MCP-Grant-Scope", "all:maintainer")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		var reply struct {
			Result struct {
				IsError           bool
				Content           []struct{ Text string }
				StructuredContent json.RawMessage
			}
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &reply) != nil || reply.Result.IsError != wantError {
			t.Fatalf("%s: %.400s", name, w.Body.String())
		}
		items, raw := reply.Result.Content, string(reply.Result.StructuredContent)
		switch {
		case wantError:
			if len(items) != 1 || items[0].Text == "" {
				t.Fatal("missing human-readable failure")
			}
		case meta == true && name != "list_devices":
			if items == nil || len(items) != 0 || raw == "" {
				t.Fatalf("%s: client did not get exactly one structured receipt", name)
			}
		default:
			if len(items) != 1 || items[0].Text != raw || raw == "" {
				t.Fatalf("%s: missing or inconsistent text receipt", name)
			}
		}
		return raw, w.Body.Len()
	}
}

func decodeTestReceipt(t *testing.T, raw string) map[string]any {
	t.Helper()
	var result map[string]any
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestMCPReceiptWire(t *testing.T) {
	type doc = map[string]any
	const id = "abcdef0123456789abcdef01"
	const taskCase = int64(9007199254740993)
	task := doc{"id": id, "kind": "team-plan", "state": "failed", "outcome": "unknown"}
	call := receiptProbe(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer example" {
			t.Error("unexpected write or credential")
			return
		}
		q := r.URL.Query()
		enc := json.NewEncoder(w)
		switch r.URL.Path {
		case "/api/devices":
			enc.Encode(doc{"devices": []doc{{"key": "demo", "serial": "s1", "alive": true, "connection_id": "link"}}})
		case "/api/task":
			enc.Encode(doc{"task": task})
		case "/api/tasks":
			enc.Encode(doc{"tasks": []doc{task}})
		case "/api/flash-events":
			enc.Encode(doc{"events": []doc{}, "next_after": 9})
		case "/api/team-test-cases":
			if q.Get("task_id") != id || q.Get("serial") != "s1" || q.Get("view") != "round" {
				t.Error("lost original round selection", q)
			}
			first, _ := strconv.Atoi(q.Get("round"))
			size, _ := strconv.Atoi(q.Get("page_size"))
			rows := []doc{}
			for n := first; n < first+max(1, size) && n <= 500; n++ {
				row := doc{"round": n, "job_id": "sample-job", "task_case_id": taskCase,
					"status": "passed", "status_source": "round_log",
					"started_at": "2026-01-01 11:00:00", "ended_at": "2026-01-01 11:01:00"}
				if n == 99 || n == 100 {
					delete(row, "status_source")
					row["status"] = map[int]string{99: "failed", 100: "uncertain"}[n]
				}
				rows = append(rows, row)
			}
			if size == 0 {
				enc.Encode(doc{"round": rows[0], "logs": []string{strings.Repeat("sample\n", 128)}})
				return
			}
			page := doc{"rounds": rows, "serial": "s1", "task_id": id, "total_rounds": 500}
			if first+size <= 500 {
				page["next_round"] = first + size
			}
			enc.Encode(page)
		default:
			t.Error("unexpected route", r.URL.Path)
		}
	})
	for name, args := range map[string]doc{
		"get_task": {"task_id": id}, "list_tasks": {}, "get_flash_events": {"task_id": id, "after": 9},
	} {
		plain, _ := call(name, args, nil, false)
		only, _ := call(name, args, true, false)
		if plain != only || !strings.Contains(plain, id) && name != "get_flash_events" {
			t.Fatalf("changed %s receipt", name)
		}
	}
	call("list_devices", doc{}, true, false)
	call("get_task", doc{"task_id": id}, "true", false)
	call("get_task", doc{}, true, true)
	const tool = "get_team_test_round"
	args := doc{"device": "demo", "task_id": id}
	single := 0
	for n := 1; n <= 100; n++ {
		args["round_number"] = n
		raw, size := call(tool, args, nil, false)
		if !strings.Contains(raw, "sample\\n") {
			t.Fatal("lost original logs")
		}
		single += size
	}
	args["round_number"], args["page_size"] = 1, 100
	summary, normal := call(tool, args, nil, false)
	if strings.Count(summary, "started_at") != 100 || strings.Count(summary, "task_case_id") != 100 {
		t.Fatal("changed normal summary page")
	}
	delete(args, "page_size")
	args["status_only"] = true
	brief, pair := call(tool, args, nil, false)
	structured, once := call(tool, args, true, false)
	if brief != structured || strings.Count(brief, "started_at") != 2 || strings.Count(brief, "9007199254740993") != 1 ||
		strings.Count(brief, "round_log") != 98 || !strings.Contains(brief, "failed") || !strings.Contains(brief, "uncertain") ||
		!strings.Contains(brief, `"next_round":101`) || !(once < pair && pair < normal && normal < single) {
		t.Fatal("incorrect paged status or size", single, normal, pair, once)
	}
	t.Logf("100 rounds, wire bytes: 100 details %d, normal page %d, status page %d, structured only %d", single, normal, pair, once)
	args["round_number"], args["page_size"] = 499, 10
	end, _ := call(tool, args, false, false)
	if strings.Contains(end, "next_round") || strings.Count(end, "round_log") != 2 {
		t.Fatal("incorrect last page", end)
	}
	args["log_cursor"] = "2"
	call(tool, args, true, true)
}
