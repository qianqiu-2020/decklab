package stationapi

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationaccess"
)

func TestCaseMCPPersonalRoundReceipt(t *testing.T) {
	id, digest := strings.Repeat("a", 24), strings.Repeat("b", 64)
	a := Attachment{Serial: "board", Key: "demo", Connection: "live"}
	calls := 0
	server := InProcess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		q := r.URL.Query()
		if r.Method != "GET" || r.URL.Path != "/api/team-test-cases" || q.Get("view") != "round" ||
			q.Get("task_id") != id || q.Get("serial") != a.Serial || q.Get("round") != "1" {
			t.Error("wrong round lookup", r.URL)
		}
		json.NewEncoder(w).Encode(Object{"target": "pc", "script_sha256": digest, "plan_url": "https://example.test/task/taskdetail?id=72",
			"round": Object{"round": 1, "status": "passed"}})
	}))
	args := Object{"device": a.Key, "task_id": id, "round_number": json.Number("1")}
	result, err := server.Session("Bearer sample", "web", "").Case(t.Context(), a, "get_team_test_round", args)
	if err != nil || result["target"] != "pc" || result["script_sha256"] != digest || result["plan_url"] != "https://example.test/task/taskdetail?id=72" {
		t.Fatal("missing execution evidence", result, err)
	}
	if _, err := server.Session("Bearer sample", stationaccess.CaseMCP, "").Case(t.Context(), a, "get_team_test_round", args); err == nil || calls != 1 {
		t.Fatal("authoring grant reached execution receipts")
	}
}

func TestTeamMCPRoundPaging(t *testing.T) {
	a := Attachment{Serial: "board", Key: "demo", Connection: "live"}
	id := strings.Repeat("a", 24)
	for key, value := range (Object{"page_size": json.Number("100"), "log_cursor": "9007199254740993"}) {
		server := InProcess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			if r.Method != "GET" || r.URL.Path != "/api/team-test-cases" || q.Get("view") != "round" ||
				q.Get("serial") != a.Serial || q.Get("task_id") != id || q.Get("round") != "500" || q.Get(key) != fmt.Sprint(value) {
				t.Error("lost page scope", q)
			}
			json.NewEncoder(w).Encode(Object{"next_round": 600, "next_log_cursor": "9007199254740995"})
		}))
		args := Object{"device": a.Key, "task_id": id, "round_number": json.Number("500"), key: value}
		got, err := server.Session("Bearer sample", "web", "").Case(t.Context(), a, "get_team_test_round", args)
		if err != nil || got["next_log_cursor"] != "9007199254740995" || fmt.Sprint(got["next_round"]) != "600" {
			t.Fatal(got, err)
		}
	}
}

func TestCaseMCPSubmit(t *testing.T) {
	for _, mode := range []string{"local", "delegated", "visual", "pc", "other-board", "wrong-kind", "stale"} {
		t.Run(mode, func(t *testing.T) {
			team := mode == "delegated" || mode == "visual" || mode == "pc"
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
					if mode == "pc" && (body["script_sha256"] != strings.Repeat("b", 64) || body["rounds"] != float64(1000)) || mode != "pc" && body["script_sha256"] != nil {
						t.Error("wrong pc script revision")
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
			if mode == "pc" {
				args["script_sha256"] = strings.Repeat("b", 64)
				args["rounds"] = json.Number("1000")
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

func TestCaseMCPPersonalPCGate(t *testing.T) {
	server := InProcess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("invalid or delegated script approval reached Web", r.URL)
		w.WriteHeader(http.StatusForbidden)
	}))
	a := Attachment{Key: "demo", Serial: "board", Connection: "current"}
	for _, mode := range []string{"agent", "leased", "lease arg", "upper", "short", "missing", "mixed", "retry", "local"} {
		t.Run(mode, func(t *testing.T) {
			s := server.Session("Bearer sample", "web", "")
			name := "run_team_test_case"
			args := Object{"device": "demo", "connection_id": "current", "case_id": json.Number("5"), "request_id": "case-attempt",
				"script_sha256": strings.Repeat("a", 64)}
			switch mode {
			case "agent":
				s = server.Session("Bearer sample", "decklab-mcp", "")
			case "leased":
				s.proof = Object{"id": "board-lease"}
			case "lease arg":
				args["execution_lease"] = "board-lease"
			case "upper":
				args["script_sha256"] = strings.Repeat("A", 64)
			case "short":
				args["script_sha256"] = strings.Repeat("a", 63)
			case "missing":
				args["script_sha256"] = nil
			case "mixed":
				args["visual_sha256"] = args["script_sha256"]
			case "retry":
				name = "retry_team_test_case"
			case "local":
				name = "run_local_test_case"
			}
			if _, err := s.Case(t.Context(), a, name, args); err == nil {
				t.Fatal("expected rejection")
			}
		})
	}
}

func TestCaseMCPLocalScript(t *testing.T) {
	const script = "# @case.target pc\ncase-cli exec --channel adb -- 'uname -r'"
	const id = "pc-1234567890abcdef12345678"
	calls := 0
	server := InProcess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var body Object
		if r.Method != "POST" || r.URL.Path != "/api/board-test-cases" || json.NewDecoder(r.Body).Decode(&body) != nil ||
			body["script"] != script || body["target"] != "pc" || body["prerequisite"] != "ADB" || body["commands"] != nil ||
			body["id"] != id || body["revision"] != float64(1) || body["step_pairs"] == nil || body["name"] != "Demo" || body["timeout"] != float64(15) {
			t.Errorf("unexpected mutation: %v %v", r.URL, body)
		}
		io.WriteString(w, `{"case":{"id":"`+id+`","revision":2,"target":"pc"}}`)
	}))
	agent := server.Session("Bearer sample", "decklab-mcp", "")
	args := Object{"name": "Demo", "target": "pc", "case_id": id, "revision": 1, "timeout": 15, "script": script,
		"prerequisite": "ADB", "step_pairs": []Object{{"command": "Read kernel", "expected": "Nonempty"}}}
	if _, e := agent.Case(t.Context(), Attachment{}, "save_local_test_case", args); e != nil || calls != 1 {
		t.Fatal(e, calls)
	}
}

func TestCaseMCPScope(t *testing.T) {
	a := Attachment{Key: "demo", Serial: "board", Connection: "current"}
	calls := 0
	server := InProcess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path == "/api/team-test-cases" && q.Get("view") == "cases" && q.Get("key") == "" {
			// The authenticated Web layer decides if this is a station grant.
			w.WriteHeader(http.StatusForbidden)
			io.WriteString(w, `{"error":"board selector required"}`)
			return
		}
		calls++
		if q.Get("serial") != "board" || q.Get("connection_id") != "current" || q.Get("key") != "demo" {
			t.Error("missing attachment")
		}
		io.WriteString(w, `{"test_cases":["rtc-wake"]}`)
	}))
	agent := server.Session("Bearer sample", "decklab-mcp", "")
	for _, name := range []string{"list_team_test_groups", "list_team_test_group_members", "inspect_team_test_failure", "retry_team_test_case"} {
		if CaseTool(name) {
			t.Fatal("retired lab action", name)
		}
		if _, err := agent.Case(t.Context(), a, name, Object{}); err == nil {
			t.Fatal("accepted retired action", name)
		}
	}
	for _, name := range []string{"save_local_test_case", "delete_local_test_case"} {
		if !CaseTool(name) {
			t.Fatal(name)
		}
		if _, e := agent.Case(t.Context(), a, name, Object{}); e == nil {
			t.Fatalf("station-only action %s accepted a board attachment", name)
		}
	}
	if _, e := agent.Case(t.Context(), Attachment{}, "list_team_test_cases", Object{}); e == nil {
		t.Fatal("unscoped catalogue query")
	}
	if _, e := agent.Case(t.Context(), a, "list_local_test_cases", Object{}); e != nil || calls != 1 {
		t.Fatal("wrong catalogue scope", e)
	}
}

func TestMCPAssignedPlans(t *testing.T) {
	calls := 0
	server := InProcess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		q := r.URL.Query()
		if r.URL.Path != "/api/team-test-cases" || q.Get("view") != "plans" ||
			(calls == 1 && (q.Get("key") != "" || q.Get("status") != "running")) ||
			(calls == 2 && (q.Get("serial") != "board" || q.Get("connection_id") != "live" || q.Get("plan_id") != "7")) {
			t.Error(q)
		}
		io.WriteString(w, `{"configured":true,"plans":[]}`)
	}))
	session := server.Session("Bearer sample", "web", "")
	if _, err := session.Case(t.Context(), Attachment{}, "list_team_test_cases", Object{"view": "plans", "status": "running"}); err != nil {
		t.Fatal(err)
	}
	a := Attachment{Key: "demo", Serial: "board", Connection: "live"}
	for _, conn := range []string{"live", "stale", ""} {
		_, err := session.Case(t.Context(), a, "list_team_test_cases", Object{"view": "plans", "plan_id": "7", "device": "demo", "connection_id": conn})
		if (err == nil) != (conn == "live") {
			t.Fatal(conn, err)
		}
	}
	if _, err := server.Session("Bearer sample", "decklab-mcp", "").Case(t.Context(), a, "list_team_test_cases", Object{"view": "plans", "connection_id": "live"}); err == nil || calls != 2 {
		t.Fatal("unexpected plan scope", calls)
	}
}

func TestCompactRoundPageRequiresOriginalSequence(t *testing.T) {
	n := func(s string) json.Number { return json.Number(s) }
	args := Object{"round_number": n("2"), "page_size": n("2"), "task_id": "original"}
	page := func() Object {
		return Object{"task_id": "original", "serial": "s", "total_rounds": n("4"), "next_round": n("4"), "rounds": []any{
			Object{"round": n("2"), "job_id": "A", "task_case_id": n("123"), "status": "passed", "started_at": "9"},
			Object{"round": n("3"), "job_id": "B", "task_case_id": n("123"), "status": "uncertain", "started_at": "10"},
		}}
	}
	for name, change := range map[string]func(Object){
		"task":            func(p Object) { p["task_id"] = "other" },
		"serial":          func(p Object) { p["serial"] = "other" },
		"missing":         func(p Object) { p["rounds"] = list(p, "rounds")[:1] },
		"duplicate":       func(p Object) { list(p, "rounds")[1].(Object)["round"] = n("2") },
		"gap":             func(p Object) { list(p, "rounds")[1].(Object)["round"] = n("4") },
		"legacy":          func(p Object) { p["round"] = list(p, "rounds")[0]; delete(p, "rounds") },
		"wrong-next":      func(p Object) { p["next_round"] = n("3") },
		"missing-next":    func(p Object) { delete(p, "next_round") },
		"unexpected-next": func(p Object) { p["total_rounds"] = n("3") },
	} {
		p := page()
		change(p)
		if compactRoundPage(p, args, "s") == nil {
			t.Errorf("accepted %s", name)
		}
	}
	p := page()
	if err := compactRoundPage(p, args, "s"); err != nil {
		t.Fatal(err)
	}
	a, b := list(p, "rounds")[0].(Object), list(p, "rounds")[1].(Object)
	if has(p, "job_id") || a["job_id"] != "A" || b["job_id"] != "B" || p["task_case_id"] != n("123") || has(a, "task_case_id") || has(b, "task_case_id") ||
		has(a, "started_at") || b["started_at"] != "10" || b["status"] != "uncertain" {
		t.Fatal(p)
	}
}

func TestCatalogueFilterScope(t *testing.T) {
	calls := 0
	server := InProcess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		q := r.URL.Query()
		if r.Method != "GET" || r.URL.Path != "/api/team-test-cases" || q.Get("view") != "cases" || q.Get("project") != "K3" || q.Get("name") != "demo" {
			t.Error(q)
		}
		// An older collector silently ignoring project must not confirm a filtered result.
		io.WriteString(w, `{"configured":true,"cases":[]}`)
	}))
	session := server.Session("Bearer sample", "web", "")
	for _, args := range []Object{{"project": "K3", "name": "demo"}, {"view": "plans", "project": "K1"}, {"project": "-"}, {"project": ""}, {"project": nil}} {
		if _, err := session.Case(t.Context(), Attachment{}, "list_team_test_cases", args); err == nil {
			t.Error("unexpected success", args)
		}
	}
	if calls != 1 {
		t.Fatal("unexpected requests", calls)
	}
}
