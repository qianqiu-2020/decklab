package stationapi

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// Simulate a cold station with no list endpoint. Two remote plans run
// between proof-bound checks and commands in the same plan session.
func TestPlanMixedLeasesAndReceipts(t *testing.T) {
	for _, partial := range []bool{false, true} {
		t.Run(fmt.Sprintf("partial=%v", partial), func(t *testing.T) {
			claims, released, remote := 0, 0, 0
			held, retriedDirectory := false, false
			tasks := map[string]Object{}
			var order []string
			digest := strings.Repeat("a", 64)
			s := PlanSession(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				answer := func(m Object) { json.NewEncoder(w).Encode(m) }
				m := Object{}
				if r.Method == "POST" {
					if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
						t.Error(err)
					}
				}
				switch r.URL.Path {
				case "/api/devices":
					if !held && len(order) == 2 && !retriedDirectory {
						// Transient failure at the first team step, after two confirmed commands.
						retriedDirectory = true
						answer(Object{"registry_degraded": true, "devices": []Object{{"key": "demo", "serial": "board", "connection_id": "link", "alive": true}}})
						return
					}
					recipeDirectory(w, "link")
				case "/api/capabilities":
					io.WriteString(w, strings.ReplaceAll(strings.TrimSuffix(durable, "}"), "\"adb-command\"", "\"adb-command\",\"board-test\"")+",\"execution_lease\":{\"supported\":true,\"resource\":\"board\",\"scope\":\"collector\"}}")
				case "/api/input-owner":
					answer(Object{"ok": true, "input_owner": nil})
				case "/api/board-test-cases":
					answer(Object{"cases": []Object{{"id": recipeShell, "revision": 2, "timeout": 10, "commands": []Object{{"command": "echo demo", "expected": "demo"}}}}})
				case "/api/input-claim":
					if held {
						t.Error("overlapping claims")
					}
					held = true
					claims++
					answer(Object{"ok": true, "input_owner": Object{"scope": "board", "serial": "board", "state": "active", "expires": time.Now().Unix() + 900, "id": "lease", "generation": claims}, "execution_lease": Object{"id": "lease", "generation": claims, "token": "fixture-token"}})
				case "/api/input-release":
					if !held || obj(m, "execution_lease")["generation"] != float64(claims) || has(m, "process_stopped_confirmed") {
						t.Error("released wrong claim")
					}
					held = false
					released++
					answer(Object{"ok": true, "input_owner": nil})
				case "/api/team-test-cases":
					q := r.URL.Query()
					id := q.Get("id")
					if q.Get("view") != "detail" || q.Get("case_code") != "CASE_"+id {
						w.WriteHeader(409)
						answer(Object{"error": "no hint"})
						return
					}
					answer(Object{"mapped": true, "case": Object{"id": json.Number(id), "code": "CASE_" + id, "name": "case", "personal": true, "reviewed": true, "runnable": true, "target": "pc", "projects": []Object{{"code": "Example"}}, "project": "Example", "execution_mode": "script", "script_sha256": digest}})
				case "/api/task-start":
					task := planChild(m, len(tasks)+1)
					switch m["kind"] {
					case "adb-command":
						if !held || obj(m, "execution_lease")["generation"] != float64(claims) {
							t.Error("missing current lease")
						}
						if m["command"] == "echo demo" {
							order = append(order, "shell")
						} else {
							order = append(order, "check")
						}
						task["result"] = Object{"adb_receipt": Object{"state": "exited", "reservation_id": "lease", "stdout": "demo\n", "exit_code": 0}, "cleanup_confirmed": true}
					case "board-test":
						remote++
						code := fmt.Sprintf("CASE_%d", remote)
						if held || has(m, "execution_lease") || m["case_code"] != code || m["case"] != float64(remote) || m["script_sha256"] != digest || m["rounds"] != float64(500) {
							t.Error("unreleased lease or wrong case", remote)
						}
						order = append(order, code)
						task["kind"] = "team-plan"
						result := Object{"source": "titanx", "personal": true, "case_id": m["case"], "case_code": code, "target": "pc", "project": "Example", "platform_task_id": 80 + remote, "script_sha256": digest, "completed_rounds": 500, "total_rounds": 500, "recent_rounds": []Object{{"round": 1, "state": "passed"}}}
						if partial && remote == 2 {
							result["completed_rounds"] = 71
							task["state"] = "failed"
						}
						task["result"] = result
					default:
						t.Error("wrong task kind")
					}
					tasks[str(task, "id")] = task
					answer(Object{"task": task})
				case "/api/task":
					task := tasks[r.URL.Query().Get("id")]
					if task == nil {
						t.Error("missing original task", r.URL.Query().Encode())
					}
					answer(Object{"task": task})
				default:
					t.Error("unexpected route", r.URL.Path)
					w.WriteHeader(400)
				}
			}), true, "test")
			if got, e := s.Case(t.Context(), recipeBoard, "get_team_test_case", Object{"case_id": json.Number("1"), "case_code": "CASE_1", "connection_id": "link"}); e != nil || obj(got, "case")["code"] != "CASE_1" {
				t.Fatal("case lookup", got, e)
			}
			check := CaseStep{Kind: "check", Systems: []string{"demo"}, Channels: []string{"adb"}}
			shell := CaseStep{Kind: "shell", CaseID: recipeShell, Revision: 2, Channels: []string{"adb"}}
			team := func(id string) CaseStep {
				return CaseStep{Kind: "titanx", CaseID: id, CaseCode: "CASE_" + id, Rounds: 500, ScriptSHA: digest}
			}
			plan := CasePlan{Name: "mixed", Steps: []CaseStep{check, shell, team("1"), check, shell, team("2"), check}}
			final := runFixturePlan(t, s, plan, 0)
			expected, state, passed := "check shell CASE_1 check shell CASE_2 check", "completed", "500"
			if partial {
				expected, state, passed = "check shell CASE_1 check shell CASE_2", "failed", "71"
			}
			if held || released != claims || claims != len(order)-2 || strings.Join(order, " ") != expected || final["state"] != state {
				t.Fatalf("sequence %v claims %d releases %d result %v", order, claims, released, final)
			}
			parent := planChild(Object{"request_id": "run-mixed-plan", "kind": "case-plan"}, 99)
			parent["state"], parent["result"], parent["progress"] = state, Object{"report": final["report"]}, final["progress"]
			tasks[str(parent, "id")] = parent
			read := func(id string, compact bool) Object {
				row, e := s.GetTask(t.Context(), recipeBoard, Object{"task_id": id, "compact": compact})
				if e != nil {
					t.Fatal(e)
				}
				raw, _ := json.Marshal(row)
				v, _ := Decode(raw)
				return v
			}
			summary := read(str(parent, "id"), true)
			rows := list(obj(summary, "result"), "case_results")
			if len(rows) != 2 || strings.Contains(fmt.Sprint(summary), "attempts") ||
				!retriedDirectory || rows[0].(Object)["dispatch_check"] != "directory-recovered" ||
				rows[0].(Object)["directory_retries"] != json.Number("1") || has(rows[1].(Object), "dispatch_check") {
				t.Fatal("compact parent", summary)
			}
			for i, v := range rows {
				row := v.(Object)
				id := str(row, "task_id")
				sub := read(id, true)
				full := obj(read(id, false), "task")
				got := obj(sub, "result")
				want := "500"
				if i == 1 {
					want = passed
				}
				if fmt.Sprint(row["completed_rounds"]) != want || fmt.Sprint(got["completed_rounds"]) != want || got["total_rounds"] != json.Number("500") || got["platform_task_id"] != row["platform_task_id"] || row["case_code"] != got["case_code"] ||
					sub["request_id"] != row["request_id"] || full["id"] != id || has(got, "recent_rounds") || len(list(obj(full, "result"), "recent_rounds")) != 1 {
					t.Fatal("mismatched receipt", row, sub, full)
				}
			}
		})
	}
}
