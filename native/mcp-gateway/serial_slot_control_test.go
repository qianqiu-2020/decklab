package main

import (
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationapi"
)

func TestReplaceSerialControllerMCP(t *testing.T) {
	const name = "replace_serial_controller"
	var c catalog
	raw, err := os.ReadFile("mcp-catalog.json")
	if err != nil || json.Unmarshal(raw, &c) != nil || !slices.Contains(c.OwnerTools, name) {
		t.Fatal("missing owner restriction", err)
	}
	for scope, hidden := range c.ToolExclusions {
		if slices.Contains(hidden, name) != slices.Contains(hidden, "bind_serial_control_slot") {
			t.Error("unexpected controller access", scope)
		}
	}
	type doc = map[string]any
	var posts int
	server := stationapi.InProcess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		posts++
		var body doc
		if r.Method != "POST" || r.URL.Path != "/api/control-slots" || json.NewDecoder(r.Body).Decode(&body) != nil ||
			body["actor"] != "web" || body["action"] != "replace-serial" || body["controller_key"] != "usb" ||
			body["connection_id"] != "replacement" || body["revision"] != "r1" || body["allow_agent"] != nil {
			t.Fatal("unexpected wiring change", body)
		}
		if slots, _ := body["replacement_slots"].(doc); len(slots) != 2 || slots["0"] != "BOARD-1" || slots["3"] != "BOARD-2" {
			t.Fatal("wrong slot assignments", body)
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(doc{"ok": true, "revision": "r2"})
	}))
	h := http.Header{}
	h.Set("X-DeckLab-MCP-Caller", "mcpc-123456789abcdef0")
	h.Set("Authorization", "Bearer fixture")
	args := doc{"controller_key": "usb", "controller_connection_id": "replacement", "revision": "r1",
		"replacement_slots": doc{"0": "BOARD-1", "3": "BOARD-2"}}
	call := func(success bool) {
		t.Helper()
		data, _ := json.Marshal(args)
		if result := stationTool(t.Context(), server, h, name, data); result == nil || result.IsError == success {
			t.Fatal(result)
		}
	}
	call(false)
	h.Set("X-DeckLab-MCP-Owner", "1")
	args["allow_agent"] = true
	call(false)
	delete(args, "allow_agent")
	call(true)
	if posts != 1 {
		t.Fatal("expected one owner save", posts)
	}
}

func TestSerialSlotMCP(t *testing.T) {
	const tool = "control_serial_slot"
	var c catalog
	raw, err := os.ReadFile("mcp-catalog.json")
	if err != nil || json.Unmarshal(raw, &c) != nil || !slices.Contains(c.OwnerTools, tool) {
		t.Fatal("missing owner restriction", err)
	}
	for scope, hidden := range c.ToolExclusions {
		if slices.Contains(hidden, tool) != slices.Contains(hidden, "identify_board_at_control_slot") {
			t.Error("unexpected control access", scope)
		}
	}
	for _, mode := range []string{"empty", "bound", "unknown", "bad-receipt", "conflict", "non-owner", "extra", "missing", "wrong-slot", "invalid-command", "reidentify"} {
		t.Run(mode, func(t *testing.T) {
			type doc = map[string]any
			const caller = "mcpc-123456789abcdef0"
			const conn = "fff000000000000000000000"
			const uart = "ddd000000000000000000000"
			const request = "test-slot-request"
			name, command, expected := tool, "reset", "BOARD-1"
			if mode == "empty" || mode == "reidentify" {
				command = "enter-download"
			}
			if mode == "empty" {
				expected = ""
			}
			args := doc{"revision": "v1", "request_id": request, "controller_key": "buttons", "controller_connection_id": conn,
				"slot": 0, "expected_serial": expected, "command": command}
			switch mode {
			case "reidentify":
				name = "identify_board_at_control_slot"
				delete(args, "command")
				args["key"], args["connection_id"] = "pending", uart
			case "extra":
				args["resolve_flash_target"] = true
			case "missing":
				delete(args, "expected_serial")
			case "wrong-slot":
				args["slot"] = "0"
			case "invalid-command":
				args["command"] = "power-on"
			}
			posts, reads := 0, 0
			server := stationapi.InProcess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.Method == "POST" {
					posts++
					var body doc
					if r.URL.Path != "/api/control-slots" || json.NewDecoder(r.Body).Decode(&body) != nil ||
						body["actor"] != "web" || body["expected_serial"] != expected || body["controller_connection_id"] != conn ||
						body["slot"] != float64(0) || body["request_id"] != request || r.Header.Get("X-DeckLab-Client-Id") != caller {
						t.Error("invalid wiring request", body)
					}
					if mode == "reidentify" {
						if body["action"] != "identify-serial-slot" || body["connection_id"] != uart {
							t.Error(body)
						}
					} else if body["action"] != "control-serial-slot" || body["command"] != command || body["key"] != nil || body["connection_id"] != nil {
						t.Error(body)
					}
					if mode != "empty" && mode != "reidentify" {
						code := 503
						if mode == "conflict" {
							code = 423
						}
						w.WriteHeader(code)
						json.NewEncoder(w).Encode(doc{"error": "unavailable"})
						return
					}
				} else {
					reads++
					if r.URL.Path != "/api/task" || r.URL.Query().Get("request_id") != request || r.URL.Query().Get("lookup_actor") != "web" {
						t.Error("wrong lookup", r.URL)
					}
				}
				target := doc{"serial": expected, "connection_id": uart}
				control := doc{"provider": "esphome-board", "transport": "serial", "observation": "not-checked", "slot": 0, "acknowledged": true}
				task := doc{"request_id": request, "id": "1234567890abcdef12345678", "actor": "web", "client_id": caller,
					"kind": "hardware-" + command, "state": "completed", "outcome": "acknowledged",
					"targets": []doc{target}, "board_targets": []string{expected},
					"result": doc{"action": command, "control_result": "acknowledged", "control": control}}
				switch mode {
				case "empty":
					task["board_targets"], target["connection_id"] = []string{}, conn
				case "unknown":
					task["state"], task["outcome"], control["acknowledged"] = "failed", "unknown", false
				case "bad-receipt":
					control["slot"] = 1
				case "reidentify":
					task["state"], task["outcome"] = "running", "issued"
				}
				json.NewEncoder(w).Encode(doc{"task": task})
			}))
			h := http.Header{}
			h.Set("X-DeckLab-MCP-Caller", caller)
			h.Set("Authorization", "Bearer fixture")
			if mode != "non-owner" {
				h.Set("X-DeckLab-MCP-Owner", "1")
			}
			raw, _ := json.Marshal(args)
			result := stationTool(t.Context(), server, h, name, raw)
			local := slices.Contains([]string{"non-owner", "extra", "missing", "wrong-slot", "invalid-command"}, mode)
			if result == nil || result.IsError != (local || mode == "conflict" || mode == "bad-receipt") ||
				local && posts+reads != 0 || !local && posts != 1 || (mode == "bound" || mode == "unknown" || mode == "bad-receipt") != (reads == 1) || reads > 1 {
				t.Fatal(result, posts, reads)
			}
			if mode == "unknown" {
				b, _ := json.Marshal(result)
				if !strings.Contains(string(b), "unknown") {
					t.Fatal("lost uncertain outcome")
				}
			}
		})
	}
}
