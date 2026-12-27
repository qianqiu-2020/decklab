//go:build decklab_registry_slice && (linux || darwin)

package main

import (
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationagent"
	"decklab/mcp-gateway/internal/stationweb"
)

const caseTaskCapabilities = `{"api_version":1,"contract":{"name":"decklab-execution","revision":1},
"tasks":{"request_dedup":{"supported":true,"persistent":true,"parameter":"request_id","scope":["actor","request_id"],"kinds":["board-test"]},
"request_lookup":{"supported":true,"endpoint":"/api/task","parameter":"request_id"},
"outcome":{"field":"outcome","independent_of_state":true,"values":["verified","unknown","not-issued","issued","observed","acknowledged"]}}}`

// Exercise the real MCP schemas and in-process Web adapter. The collector
// fixture checks each delegated request and its station-assigned identity.
func TestCaseDebugNativeMCP(t *testing.T) {
	type object = map[string]any
	base := t.TempDir()
	store, err := stationaccess.Open(t.Context(), filepath.Join(base, "access"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ttl := int64(stationaccess.CaseTTL)
	digest := strings.Repeat("d", 64)
	token, g, err := store.Issue(t.Context(), stationaccess.GrantRequest{Scope: stationaccess.CaseScope, Role: stationaccess.CaseDebugRole, Serial: "board", CaseCode: "DEMO_0001", PCScriptSHA256: digest, TTL: &ttl})
	if err != nil {
		t.Fatal(err)
	}
	owner := stationagent.NewID()
	id, revision, task := strings.Repeat("a", 32), strings.Repeat("e", 64), strings.Repeat("c", 24)
	const verify = "aa000000-0000-4000-8000-000000000001"
	var edits, sends, runs atomic.Int32
	link, stop := stationweb.DemoLink(t.Context(), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-DeckLab-Owner") == "1" || r.Header.Get("X-DeckLab-Case-Author") != "" || r.Header.Get("X-DeckLab-Actor") != g.Actor || r.Header.Get("X-DeckLab-Grant-Generation") == "" || r.Header.Get("Authorization") != "" {
			t.Error("wrong grant identity", r.URL.Path)
			w.WriteHeader(403)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		q := r.URL.Query()
		var body object
		if r.Method == "POST" && (json.NewDecoder(r.Body).Decode(&body) != nil || body["actor"] != g.Actor) {
			t.Error("wrong actor")
		}
		if r.URL.Path == "/api/team-test-cases" || r.URL.Path == "/api/task-start" {
			var d stationaccess.CaseDebug
			if json.Unmarshal([]byte(r.Header.Get("X-DeckLab-Case-Debug")), &d) != nil || d != *g.DebugBinding() || !d.Allows(strings.TrimPrefix(r.URL.Path, "/api/"), q, body) {
				t.Error("missing or invalid debug binding", r.URL)
				w.WriteHeader(403)
				return
			}
		}
		out := object{"ok": true}
		switch r.URL.Path {
		case "/api/devices":
			out["devices"] = []object{{"key": "port", "serial": "board", "label": "sample", "connection_id": "link", "alive": true}, {"key": "other", "serial": "foreign", "connection_id": "other", "alive": true}}
		case "/api/capabilities":
			io.WriteString(w, caseTaskCapabilities)
			return
		case "/api/team-test-cases":
			if body != nil {
				out = object{"case_code": "DEMO_0001", "request_id": body["request_id"], "action": body["action"], "state": "accepted", "case_id": 42}
				switch body["action"] {
				case "update":
					edits.Add(1)
					if body["revision"] != revision || body["name"] != "Revised" {
						t.Error("lost update args")
					}
				case "submit_script":
					sends.Add(1)
					out["verify_id"] = verify
					if body["board_sn"] != "board" || body["target"] != "pc" {
						t.Error("wrong target")
					}
				default:
					t.Error("unexpected mutation")
				}
			} else if q.Get("action") == "verification" {
				if q.Get("request_id") != id || q.Get("verify_id") != verify {
					t.Error("lost submission identity")
				}
				out["status"] = "passed"
			}
		case "/api/task-start", "/api/task":
			if body != nil {
				if body["script_sha256"] != digest || body["case"] != float64(42) || body["rounds"] != float64(500) {
					t.Error("lost approval or case id")
				}
				runs.Add(1)
			} else {
				if q.Get("serial") != g.Serial || q.Has("lookup_actor") {
					t.Error("unbound receipt", q)
				}
				w.Header().Set("X-DeckLab-Task-Scope", "2")
			}
			out["task"] = object{"kind": "team-plan", "state": "completed", "id": task, "request_id": "case-run-1", "board_targets": []string{"board"}}
		default:
			t.Error("unexpected path", r.URL.Path)
			w.WriteHeader(403)
			return
		}
		json.NewEncoder(w).Encode(out)
	}))
	defer stop()
	cat, err := nativeCatalog("mcp-catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	web, err := nativeWeb(stationweb.Config{Store: store, Password: owner, RequireLogin: true, Backend: link, StaticRoot: base, PublicOrigin: "https://example.test"}, cat)
	if err != nil {
		t.Fatal(err)
	}
	defer web.CloseAgent()
	call := checkedMCP(t, web, owner, stationagent.NewID())
	var list struct {
		Result struct{ Tools []struct{ Name string } }
	}
	if json.Unmarshal([]byte(call(token, "", nil, true)), &list) != nil || len(list.Result.Tools) != 10 {
		t.Fatal("unexpected tools", list)
	}
	for _, tool := range list.Result.Tools {
		if !stationaccess.CaseDebugTool(tool.Name) {
			t.Fatal(tool.Name)
		}
	}
	if strings.Contains(call(token, "list_devices", object{}, true), "foreign") {
		t.Fatal("another board leaked")
	}
	for _, name := range []string{"submit_team_test_case_review", "self_review_team_test_case", "run_local_test_case", "start_flash", "exec", "create_agent_grant"} {
		call(token, name, object{}, false)
	}
	const read = "get_team_test_case_authoring"
	call(token, "list_team_test_cases", object{"name": "fixture"}, true)
	call(token, read, object{"view": "devices", "source": "personal"}, true)
	if result := call(token, read, object{"view": "guide", "case_code": "DEMO_0001"}, false); !strings.Contains(result, "Use only view=guide") {
		t.Fatal("expected a view-specific guide hint")
	}
	call(token, read, object{"view": "guide"}, true)
	call(token, read, object{"view": "reviewers"}, false)
	call(token, read, object{"view": "devices", "source": "room"}, false)
	call(token, "update_team_test_case", object{"case_code": "DEMO_0001", "revision": revision, "request_id": strings.Repeat("b", 32), "name": "Revised"}, true)
	call(token, "update_team_test_case", object{"case_code": "DEMO_0001", "revision": revision, "request_id": id}, false)
	call(token, "submit_team_test_case_script", object{"case_code": "DEMO_0001", "request_id": id, "target": "pc", "guide_commit": strings.Repeat("b", 40), "script": strings.Repeat("<", 60*1024), "device_code": "pc-example:1", "board_sn": "board"}, true)
	call(token, read, object{"view": "verification", "case_code": "DEMO_0001", "verify_id": verify, "request_id": id}, true)
	call(token, read, object{"view": "verification", "case_code": "DEMO_0001", "verify_id": verify}, false)
	call(token, "get_team_test_case", object{"device": "port", "case_id": 42, "connection_id": "link"}, true)
	run := object{"device": "port", "case_id": 42, "connection_id": "link", "request_id": "case-run-1", "script_sha256": digest}
	call(token, "run_team_test_case", object{"case_id": 42, "targets": []object{{
		"device": "port", "connection_id": "link", "request_id": "case-debug-batch",
	}}}, false)
	run["rounds"] = 1001
	call(token, "run_team_test_case", run, false)
	run["rounds"] = 500
	call(token, "run_team_test_case", run, true)
	call(token, "get_task", object{"request_id": "case-run-1"}, true)
	call(token, "get_team_test_round", object{"device": "port", "task_id": task, "round_number": 1}, true)
	call(token, "get_team_test_round", object{"device": "port", "task_id": task, "round_number": 500, "page_size": 100}, true)
	call(token, "get_team_test_round", object{"device": "port", "task_id": task, "round_number": 500, "log_cursor": "9007199254740993"}, true)
	call(token, "get_team_test_round", object{"device": "port", "task_id": task, "round_number": 500, "page_size": 101}, false)
	run["script_sha256"] = revision
	if result := call(token, "run_team_test_case", run, false); !strings.Contains(result, "board") || !strings.Contains(result, "script_sha256") || !strings.Contains(result, "pc") {
		t.Fatal("expected separate guidance for board and pc scripts")
	}
	run["script_sha256"], run["device"] = digest, "other"
	call(token, "run_team_test_case", run, false)
	if edits.Load() != 1 || sends.Load() != 1 || runs.Load() != 1 {
		t.Fatal(edits.Load(), sends.Load(), runs.Load())
	}
}
