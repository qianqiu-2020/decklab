package stationapi

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestCaseMCPSubmit(t *testing.T) {
	for _, mode := range []string{"local", "delegated", "visual", "other-board", "wrong-kind", "stale"} {
		t.Run(mode, func(t *testing.T) {
			team := mode == "delegated" || mode == "visual"
			a := Attachment{Serial: "board", Key: "demo", Connection: "live"}
			calls, lookups := 0, 0
			server := InProcess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/capabilities":
					io.WriteString(w, strings.ReplaceAll(durable, "adb-command", "board-test"))
				case "/api/task-start":
					calls++
					var body Object
					if json.NewDecoder(r.Body).Decode(&body) != nil || body["actor"] != "web" || body["kind"] != "board-test" || body["serial"] != a.Serial || body["connection_id"] != a.Connection || body["request_id"] != "case-attempt" {
						t.Error("wrong board request")
					}
					if team && body["source"] != "titanx" {
						t.Error("not a team case")
					}
					if mode == "visual" && body["project"] != "DEMO" || mode != "visual" && body["project"] != nil {
						t.Error("wrong plan project")
					}
					if mode == "visual" && body["visual_sha256"] != strings.Repeat("a", 64) || mode != "visual" && body["visual_sha256"] != nil {
						t.Error("wrong visual revision")
					}
					w.WriteHeader(503)
				case "/api/task":
					lookups++
					if r.URL.Query().Get("request_id") != "case-attempt" || r.URL.Query().Get("lookup_actor") != "web" {
						t.Error("wrong original request")
					}
					board, kind := "board", "board-test"
					if team || mode == "wrong-kind" {
						kind = "team-plan"
					}
					if mode == "other-board" {
						board = "other"
					}
					json.NewEncoder(w).Encode(Object{"task": Object{"kind": kind, "state": "running", "id": strings.Repeat("a", 24), "request_id": "case-attempt", "board_targets": []string{board}}})
				default:
					t.Error("unexpected route")
				}
			}))
			session := server.Session("Bearer sample", "web", "")
			name := "run_local_test_case"
			args := Object{"device": "demo", "connection_id": "live", "request_id": "case-attempt", "case_id": "rtc-wake", "rounds": json.Number("1")}
			if team {
				name = "run_team_test_case"
				args["case_id"] = json.Number("5")
			}
			if mode == "visual" {
				args["visual_sha256"] = strings.Repeat("a", 64)
				args["project"] = "DEMO"
			}
			if mode == "stale" {
				args["connection_id"] = "old"
			}
			_, e := session.Case(t.Context(), a, name, args)
			if (e == nil) != (mode == "local" || team) {
				t.Fatalf("unexpected %v", e)
			}
			if mode == "stale" {
				if calls+lookups != 0 {
					t.Fatal("stale dispatch")
				}
			} else if calls != 1 || lookups != 1 {
				t.Fatal(calls, lookups)
			}
		})
	}
}
func TestCaseMCPScope(t *testing.T) {
	a := Attachment{Key: "demo", Serial: "board", Connection: "current"}
	calls := 0
	server := InProcess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		q := r.URL.Query()
		if q.Get("serial") != "board" || q.Get("connection_id") != "current" || q.Get("key") != "demo" {
			t.Error("missing attachment")
		}
		io.WriteString(w, `{"test_cases":["rtc-wake"]}`)
	}))
	agent := server.Session("Bearer sample", "decklab-mcp", "")
	for _, name := range []string{"list_team_test_groups", "list_team_test_group_members", "inspect_team_test_failure", "save_local_test_case", "delete_local_test_case", "retry_team_test_case"} {
		if !CaseTool(name) {
			t.Fatal(name)
		}
		if _, e := agent.Case(t.Context(), a, name, Object{}); e == nil {
			t.Fatal("owner check missing")
		}
	}
	if _, e := agent.Case(t.Context(), Attachment{}, "list_team_test_cases", Object{}); e == nil {
		t.Fatal("unscoped catalogue query")
	}
	if _, e := agent.Case(t.Context(), a, "list_local_test_cases", Object{}); e != nil || calls != 1 {
		t.Fatal("wrong catalogue scope", e)
	}
}
