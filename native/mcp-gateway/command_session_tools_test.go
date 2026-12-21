package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestCommandSessionMCPAccess(t *testing.T) {
	var c catalog
	raw, err := os.ReadFile("mcp-catalog.json")
	if err != nil || json.Unmarshal(raw, &c) != nil {
		t.Fatal("bad catalog", err)
	}
	for _, scope := range []string{"owner", "all", "device", "connection", "all:observer", "device:observer", "connection:observer", "connection:operator", "connection:maintainer", "device:operator", "all:operator", "all:maintainer", "device:maintainer"} {
		restricted := strings.HasPrefix(scope, "connection") || strings.HasSuffix(scope, ":observer")
		hidden, ok := c.ToolExclusions[scope]
		if !ok || slices.Contains(hidden, "execute_session_command") != restricted || slices.Contains(hidden, "execute_adb_command") != restricted {
			t.Error("unexpected command access", scope)
		}
	}
}

func TestCommandSessionMCPWire(t *testing.T) {
	const session = "123456abcdef123456abcdef"
	const command = "abcdef123456abcdef123456"
	type doc = map[string]any
	posts := 0
	call := receiptProbe(t, func(w http.ResponseWriter, r *http.Request) {
		enc := json.NewEncoder(w)
		var body doc
		if r.Method == "POST" && json.NewDecoder(r.Body).Decode(&body) != nil {
			t.Error("bad request body")
			return
		}
		switch r.URL.Path {
		case "/api/devices":
			enc.Encode(doc{"devices": []doc{{"key": "demo", "serial": "s1", "connection_id": "original", "alive": true}}})
		case "/api/capabilities":
			enc.Encode(doc{"api_version": 1, "contract": doc{"name": "decklab-execution", "revision": 1},
				"execution_lease": doc{"supported": true, "scope": "collector", "resource": "board",
					"channel_lease": doc{"version": 1, "scope": "channel", "channels": []string{"serial", "adb", "ssh"}, "parallel_channels": []string{"adb", "ssh"}, "session_parameter": "session_name", "bound_to": "connection_id", "commands_only": true}},
				"tasks": doc{
					"request_dedup":   doc{"supported": true, "persistent": true, "parameter": "request_id", "scope": []string{"actor", "request_id"}, "kinds": []string{"serial-command", "ssh-command", "adb-command"}},
					"request_lookup":  doc{"supported": true, "endpoint": "/api/task", "parameter": "request_id"},
					"outcome":         doc{"field": "outcome", "independent_of_state": true, "values": []string{"verified", "unknown", "not-issued", "issued", "observed", "acknowledged"}},
					"command_session": doc{"version": 1, "scope": "execution_lease", "parameter": "command_session", "kinds": []string{"serial-command", "ssh-command", "adb-command"}},
				}})
		case "/api/input-owner":
			result := doc{"ok": true, "input_owner": nil}
			if ch := r.URL.Query().Get("channel"); ch != "" {
				if r.URL.Query().Get("scope") != "channel" {
					t.Error("omitted query scope")
				}
				result["channel"] = ch
			}
			enc.Encode(result)
		case "/api/input-claim", "/api/input-renew":
			proof := doc{"id": "sample", "generation": 1, "token": "private-example"}
			owner := doc{"id": "sample", "generation": 1, "serial": "s1", "scope": "board", "state": "active", "expires": time.Now().Unix() + 300}
			result := doc{"ok": true, "execution_lease": proof, "input_owner": owner}
			if ch := body["channel"]; ch != nil {
				if body["scope"] != "channel" || body["connection_id"] != "original" {
					t.Error("lost channel binding")
				}
				owner["channel"], owner["scope"], owner["connection_id"] = ch, "channel", "original"
				proof["channel"], result["channel"] = ch, ch
				if ch != "serial" {
					if r.URL.Path == "/api/input-claim" && body["session_name"] != "worker" {
						t.Error("missing named claim")
					}
					owner["session_name"] = "worker"
				}
			}
			enc.Encode(result)
		case "/api/input-release":
			if body["execution_lease"] == nil && body["process_stopped_confirmed"] != true {
				t.Error("missing lease")
			}
			result := doc{"ok": true, "input_owner": nil}
			if body["scope"] == "channel" {
				result["channel"] = body["channel"]
			}
			enc.Encode(result)
		case "/api/task-start":
			posts++
			if body["command_session"] != true || body["serial"] != "s1" || body["connection_id"] != "original" || body["execution_lease"] == nil || body["command"] != "true" {
				t.Error("wrong scope")
			}
			task := doc{"id": command, "kind": body["kind"], "state": "running", "outcome": "issued", "request_id": body["request_id"],
				"command_session_id": session, "command_index": posts, "targets": []doc{{"serial": "s1", "connection_id": "original"}}}
			if ch := body["execution_lease"].(doc)["channel"]; ch != nil {
				if body["kind"] != ch.(string)+"-command" {
					t.Error("wrong channel proof")
				}
				task["lease_channel"] = ch
				task["lease_generation"] = body["execution_lease"].(doc)["generation"]
				if body["request_id"] == "sibling-response" {
					task["lease_generation"] = 2
				}
			}
			enc.Encode(doc{"task": task})
		case "/api/task":
			q := r.URL.Query()
			if q.Get("id") != session || q.Get("commands_after") != "1" || q.Get("commands_limit") != "1" {
				t.Error("bad command page", q)
			}
			enc.Encode(doc{"task": doc{"id": session, "kind": "command-session", "state": "failed", "outcome": "unknown",
				"result": doc{"command_count": 3, "successful_commands": 2, "unknown_commands": 1, "lease_released": true}},
				"command_page": doc{"commands": []doc{{"id": command, "index": 2, "request_id": "request-adb", "exit_code": nil, "outcome": "unknown", "cleanup_confirmed": false}}, "next_after": 2, "has_more": true}})
		default:
			t.Error("unexpected operation", r.URL.Path)
		}
	})
	if raw, _ := call("claim_board", doc{"device": "demo"}, nil, false); strings.Contains(raw, "private-example") {
		t.Fatal("lease exposed")
	}
	for i, lane := range []string{"serial", "adb", "ssh"} {
		raw, _ := call("execute_session_command", doc{"device": "demo", "connection_id": "original", "request_id": "request-" + lane, "command": "true", "channel": lane}, nil, false)
		if !strings.Contains(raw, session) || !strings.Contains(raw, fmt.Sprintf(`"command_index":%d`, i+1)) || strings.Contains(raw, "private-example") {
			t.Fatal(raw)
		}
	}
	call("execute_session_command", doc{"device": "demo", "connection_id": "stale", "request_id": "request-wrong", "command": "true", "channel": "serial"}, nil, true)
	if posts != 3 {
		t.Fatal(posts)
	}
	call("release_board", doc{"device": "demo"}, nil, false)
	call("claim_board", doc{"device": "demo", "channel": "invalid"}, nil, true)
	call("claim_board", doc{"device": "demo", "channel": "serial", "session_name": "worker"}, nil, true)
	call("claim_board", doc{"device": "demo", "channel": "adb", "session_name": "bad label"}, nil, true)
	call("claim_board", doc{"device": "demo", "session_name": "worker"}, nil, true)
	for _, ch := range []string{"serial", "ssh", "adb"} {
		for _, op := range []string{"get_input_owner", "claim_board", "renew_board", "execute_session_command", "release_board"} {
			args := doc{"device": "demo", "channel": ch}
			if ch != "serial" {
				args["session_name"] = "worker"
			}
			if op == "execute_session_command" {
				args["connection_id"], args["request_id"], args["command"] = "original", "scoped-"+ch, "true"
				if ch == "adb" {
					call(op, doc{"device": "demo", "connection_id": "original", "command": "true", "request_id": "sibling-response", "channel": ch, "session_name": "worker"}, nil, true)
				}
			}
			raw, _ := call(op, args, nil, false)
			if !strings.Contains(raw, `"`+ch+`"`) || strings.Contains(raw, "private-example") {
				t.Fatalf("%s %s", op, raw)
			}
		}
	}
	if posts != 7 {
		t.Fatal(posts)
	}
	for _, mode := range []string{"full", "compact", "status_only"} {
		args := doc{"task_id": session, "commands_after": 1, "commands_limit": 1}
		if mode != "full" {
			args[mode] = true
		}
		raw, _ := call("get_task", args, nil, false)
		for _, want := range []string{`"command_count":3`, `"unknown_commands":1`, `"lease_released":true`, `"exit_code":null`, `"has_more":true`, `"cleanup_confirmed":false`} {
			if !strings.Contains(raw, want) {
				t.Fatal(mode, raw)
			}
		}
	}
}
