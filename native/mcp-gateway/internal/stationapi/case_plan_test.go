package stationapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const recipeShell = "shell-123456789012345678901234"

var recipeBoard = Attachment{Key: "demo", Connection: "link", Serial: "board"}

func recipeDirectory(w http.ResponseWriter, connection string) {
	json.NewEncoder(w).Encode(Object{"devices": []Object{{"key": "demo", "serial": "board", "connection_id": connection, "alive": true}}})
}

func planChild(m Object, n int) Object {
	return Object{"request_id": m["request_id"], "id": fmt.Sprintf("%024x", n), "state": "completed", "kind": m["kind"], "outcome": "observed",
		"targets": []Object{{"serial": "board", "connection_id": "link"}}, "board_targets": []string{"board"}}
}

func runFixturePlan(t *testing.T, s *Session, plan CasePlan, stop int) Object {
	t.Helper()
	return runFixturePlanOn(t, s, recipeBoard, plan, stop)
}

func runFixturePlanOn(t *testing.T, s *Session, board Attachment, plan CasePlan, stop int) Object {
	t.Helper()
	plan, groups, e := s.ExpandPlan(t.Context(), plan)
	if e != nil {
		t.Fatal(e)
	}
	reviewed, e := s.ReviewPlan(t.Context(), board, plan)
	if e != nil {
		t.Fatal(e)
	}
	reviewed.LinkMixed(groups)
	var final Object
	calls := 0
	s.ExecutePlan(board, "dddddddddddddddddddddddd", plan, reviewed, func(data Object) (bool, error) {
		calls++
		b, _ := json.Marshal(data)
		final, _ = Decode(b)
		if strings.Contains(string(b), "fixture-token") || strings.Contains(string(b), "fixture-output") {
			t.Error("private receipt leaked into parent")
		}
		return stop == 0 || calls < stop, nil
	})
	if final == nil {
		t.Fatal("no final checkpoint")
	}
	return final
}

func TestCasePlanTransport(t *testing.T) {
	for _, tc := range []struct {
		mode, want, commands string
	}{
		{"auto", "completed", "adb serial serial"},
		{"mixed", "completed", "adb adb desktop"},
		{"mixed-edited", "failed", "adb adb"},
		{"mixed-unknown", "interrupted", "adb"},
		{"mixed-cancel", "cancelled", ""},
		{"pc", "completed", "serial adb"},
		{"pc-unknown", "interrupted", "serial"},
		{"pc-redacted", "failed", "serial"},
		{"pc-cancel", "cancelled", ""},
		{"pc-assertion", "failed", "serial"},
		{"fixed", "failed", "adb"},
		{"ssh", "completed", "ssh serial serial"},
		{"missing", "interrupted", "adb"},
		{"network", "completed", "adb adb"},
		{"directory-before-intent", "completed", "adb adb"},
		{"directory-after-command", "failed", "adb"},
		{"directory-expired", "failed", ""},
		{"directory-then-lost", "interrupted", "adb"},
		{"stale", "failed", "adb"},
		{"exit", "failed", "adb"},
		{"mismatch", "failed", "adb"},
		{"blocked", "failed", "adb"},
		{"forbidden", "failed", "adb"},
		{"outcome", "interrupted", "adb"},
		{"no-proof", "interrupted", "adb"},
		{"wrong-lease", "interrupted", "adb"},
		{"cancel", "cancelled", ""},
		{"stop-retry", "cancelled", "adb"},
		{"second", "completed", "adb adb serial"},
		{"guard", "completed", "adb adb adb"},
		{"unsupported-os", "failed", "adb"},
		{"release", "interrupted", "adb adb"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			pc := strings.HasPrefix(tc.mode, "pc")
			const pcID = "pc-123456789012345678901234"
			var log []string
			claims, released, lookup, degraded := 0, 0, 0, 0
			connection := "link"
			var original Object
			s := PlanSession(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				answer := func(m Object) { json.NewEncoder(w).Encode(m) }
				var m Object
				if r.Method == "POST" {
					if e := json.NewDecoder(r.Body).Decode(&m); e != nil {
						t.Error(e)
					}
				}
				switch r.URL.Path {
				case "/api/visual-case-catalog":
					answer(Object{"revision": mixedFixture()[1].Catalog, "cases": []Object{{"id": "screen", "session": "desktop", "title": "observe"}}})
				case visualRunPath:
					if r.Method != http.MethodPost || len(log) != 2 || released != 1 || m["case_id"] != "screen" {
						t.Error("desktop ran before command release", log, released)
					}
					log = append(log, "desktop")
					out := pick(m, "stage", "run_id", "case_id", "revision", "camera_test_card")
					out["board"] = Object{"key": "demo", "serial": "board", "connection_id": "link"}
					out["state"], out["lease_released"], out["desktop_cleanup_confirmed"] = "completed", true, true
					out["results"] = []Object{{"id": "screen", "verdict": "PASS"}}
					answer(out)
				case "/api/devices":
					before := tc.mode == "directory-before-intent" || tc.mode == "directory-then-lost" || tc.mode == "directory-expired"
					if claims == 1 && (before && degraded == 0 || tc.mode == "directory-after-command" && len(log) == 1) {
						if tc.mode == "directory-expired" {
							time.Sleep(time.Second)
						}
						degraded++
						answer(Object{"devices": []Object{{"key": "demo", "serial": "board", "connection_id": connection, "alive": true, "registry_degraded": true}}})
						return
					}
					recipeDirectory(w, connection)
				case "/api/capabilities":
					io.WriteString(w, strings.ReplaceAll(strings.TrimSuffix(durable, "}"), `"adb-command"`, `"adb-command","ssh-command","serial-command"`)+`,"execution_lease":{"supported":true,"resource":"board","scope":"collector"}}`)
				case "/api/input-owner":
					answer(Object{"ok": true, "input_owner": nil})
				case "/api/input-claim":
					claims++
					if m["connection_id"] != "link" || m["serial"] != "board" {
						t.Error("wrong claim")
					}
					answer(Object{"ok": true, "input_owner": Object{"scope": "board", "serial": "board", "state": "active", "expires": time.Now().Unix() + 900, "id": "lease", "generation": 4}, "execution_lease": Object{"id": "lease", "generation": 4, "token": "fixture-token"}})
				case "/api/input-release":
					released++
					if obj(m, "execution_lease")["token"] != "fixture-token" || has(m, "process_stopped_confirmed") {
						t.Error("unsafe release")
					}
					if tc.mode == "release" {
						w.WriteHeader(409)
					}
					answer(Object{"ok": true, "input_owner": nil})
				case "/api/board-test-cases":
					if pc {
						answer(Object{"cases": []Object{{"id": pcID, "target": "pc", "name": "offline", "revision": 2, "timeout": 30, "script": `#!/bin/sh
# @case.target pc
value=$(case-cli exec --channel uart --timeout 5s -- 'first')
[ "$value" = fixture-output ] || exit 1
case-cli exec --channel adb -- 'second'
`}}})
						return
					}
					timeout := 12
					if tc.mode == "directory-expired" {
						timeout = 1
					}
					cases := []Object{{"id": recipeShell, "revision": 2, "name": "portable", "timeout": timeout, "commands": []Object{
						{"command": "first", "expected": "fixture-output"}, {"command": "second"}}}}
					if strings.HasPrefix(tc.mode, "mixed") {
						revision := 1
						if tc.mode == "mixed-edited" && released > 0 {
							revision++
						}
						cases = append(cases, Object{"id": recipeMixed, "kind": "mixed", "name": "open and observe", "revision": revision, "steps": mixedFixture()})
					}
					answer(Object{"cases": cases})
				case "/api/task":
					lookup++
					if r.URL.Query().Get("request_id") != original["request_id"] {
						t.Error("lookup did not follow original")
					}
					if tc.mode == "missing" || tc.mode == "directory-then-lost" {
						w.WriteHeader(404)
						return
					}
					answer(Object{"task": original})
				case "/api/task-start":
					if obj(m, "execution_lease")["id"] != "lease" || m["connection_id"] != "link" || m["serial"] != "board" {
						t.Error("unpinned command")
					}
					channel := strings.TrimSuffix(str(m, "kind"), "-command")
					log = append(log, channel)
					n := len(log)
					receipt := Object{"state": "exited", "reservation_id": "lease", "stdout": "fixture-output", "exit_code": 0}
					original = planChild(m, n)
					original["result"] = Object{channel + "_receipt": receipt, "cleanup_confirmed": true}
					if n == 1 {
						switch tc.mode {
						case "fixed", "auto", "stop-retry", "stale":
							if tc.mode == "stale" {
								connection = "new"
							}
							w.WriteHeader(409)
							answer(Object{"code": "transport-unavailable", "outcome": "not-issued"})
							return
						case "ssh":
							original["state"], original["outcome"], receipt["state"] = "failed", "not-issued", "transport-unavailable"
						case "missing", "network", "directory-then-lost":
							w.WriteHeader(503)
							return
						case "exit":
							receipt["exit_code"] = 1
						case "pc-redacted":
							receipt["output_redacted"] = true
						case "pc-assertion", "mismatch":
							receipt["stdout"] = "different"
						case "blocked":
							w.WriteHeader(409)
							answer(Object{"error": "changed"})
							return
						case "forbidden":
							w.WriteHeader(403)
							answer(Object{"code": "transport-unavailable", "outcome": "not-issued"})
							return
						case "pc-unknown", "outcome", "mixed-unknown":
							original["outcome"] = "unknown"
						case "no-proof":
							delete(receipt, "exit_code")
						case "wrong-lease":
							receipt["reservation_id"] = "other"
						case "guard", "unsupported-os":
							receipt["stdout"] = "demo\n"
						}
					}
					if tc.mode == "second" && n == 2 {
						w.WriteHeader(409)
						answer(Object{"code": "transport-unavailable", "outcome": "not-issued"})
						return
					}
					if tc.mode == "second" && n == 3 && m["command"] != "second" {
						t.Error("restarted an issued command")
					}
					answer(Object{"task": original})
				default:
					t.Errorf("unexpected route %s", r.URL.Path)
					w.WriteHeader(400)
				}
			}), false, "test")
			step := CaseStep{Kind: "shell", CaseID: recipeShell, Revision: 2, Channels: []string{"adb", "serial"}}
			if pc {
				step = CaseStep{Kind: "pc", CaseID: pcID, Revision: 2}
			}
			stop := 0
			switch tc.mode {
			case "fixed":
				step.Channels = []string{"adb"}
			case "ssh":
				step.Channels = []string{"ssh", "serial"}
			case "guard":
				step.Systems = []string{"other", "demo"}
			case "unsupported-os":
				step.Systems = []string{"other"}
			case "pc-cancel", "cancel", "mixed-cancel":
				stop = 2
			case "stop-retry":
				step.Channels = []string{"adb"}
				step.Wait = 600
				step.Retries = 2
				stop = 3
			}
			mixed := strings.HasPrefix(tc.mode, "mixed")
			if mixed {
				step = CaseStep{Kind: "mixed", CaseID: recipeMixed, Revision: 1}
			}
			final := runFixturePlan(t, s, CasePlan{Name: "sample", Steps: []CaseStep{step}}, stop)
			if mixed {
				for i, raw := range list(final, "report") {
					row := raw.(Object)
					n, _ := number64(row, "mixed_step")
					if row["mixed_id"] != recipeMixed || n != int64(i+1) || row["case_id"] != mixedFixture()[i].CaseID {
						t.Fatal("missing parent or child reference", row)
					}
				}
			}
			if final["state"] != tc.want || strings.Join(log, " ") != tc.commands || claims == 0 || claims != released {
				t.Fatalf("lanes %v claims %v releases %v result %v", log, claims, released, final)
			}
			if strings.HasPrefix(tc.mode, "directory-") {
				row := list(final, "report")[0].(Object)
				tries, _ := number64(row, "directory_retries")
				attempts := list(row, "attempts")
				if tc.mode == "directory-expired" {
					if len(attempts) != 1 || attempts[0].(Object)["status"] != "not-issued" || final["outcome"] != "not-issued" {
						t.Fatal(final)
					}
				} else if len(attempts) != len(log) {
					t.Fatal(final)
				}
				if degraded != 1 || claims != 1 || obj(final, "progress")["degraded"] != false {
					t.Fatal(final)
				}
				if tc.mode == "directory-after-command" {
					if tries != 0 || row["dispatch_check"] != "directory-unavailable" || final["outcome"] != "observed" {
						t.Fatal(final)
					}
				} else if tries != 1 || row["dispatch_check"] != "directory-recovered" {
					t.Fatal(final)
				}
			}
			if (tc.mode == "network" || tc.mode == "missing" || tc.mode == "directory-then-lost") && lookup != 1 {
				t.Error("lost request not reconciled")
			}
			if tc.mode == "auto" || tc.mode == "second" {
				row := list(final, "report")[0].(Object)
				attempts := list(row, "attempts")
				if obj(final, "progress")["degraded"] != true || attempts[len(attempts)-1].(Object)["status"] != "completed" ||
					!slices.ContainsFunc(attempts, func(v any) bool { return v.(Object)["switched_from"] == "adb" }) {
					t.Fatal("missing switch evidence")
				}
			}
		})
	}
}

func TestPlanValidation(t *testing.T) {
	for _, step := range []Object{
		{"kind": "check"}, {"kind": "check", "systems": []string{"ok"}, "command": "other"},
		{"kind": "shell", "case_id": recipeShell, "case_revision": 1, "channels": []string{"ssh", "ssh"}},
		{"kind": "local", "case_id": "rtc-wake", "channels": []string{"ssh"}},
		{"kind": "local", "case_id": "rtc-wake", "case_code": "OTHER"},
		{"kind": "titanx", "case_id": "123", "case_code": "CODE "},
		{"kind": "titanx", "case_id": "123", "case_code": strings.Repeat("X", 101)},
		{"kind": "flash", "target_storage": "active", "verify": "required", "artifact_id": strings.Repeat("1", 24)},
		{"kind": "flash", "target_storage": "scsi:0", "verify": "required", "artifact_id": strings.Repeat("1", 24), "skip_ec": nil},
		{"kind": "flash", "target_storage": "scsi:0", "verify": "required", "artifact_id": strings.Repeat("1", 24), "skip_ec": "true"},
		{"kind": "check", "systems": []string{"demo"}, "skip_ec": false},
		{"kind": "titanx", "case_id": "123", "rounds": 1001}, {"kind": "check", "systems": []string{"demo"}, "retries": 4},
	} {
		if _, e := ParseCasePlan(Object{"name": "invalid", "steps": []Object{step}}); e == nil {
			t.Errorf("accepted %v", step)
		}
	}
}

func TestMCPPlanSubmissionRecovery(t *testing.T) {
	for _, mode := range []string{"lost", "missing", "mismatch", "forbidden", "no-review", "ok"} {
		t.Run(mode, func(t *testing.T) {
			var submits, queries atomic.Int32
			plan := CasePlan{Name: "version", Steps: []CaseStep{{Kind: "check", Systems: []string{"demo"}}}}
			s := PlanSession(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/case-plans":
					submits.Add(1)
					if mode == "forbidden" {
						w.WriteHeader(403)
						return
					}
					if mode != "ok" {
						w.WriteHeader(503)
						return
					}
					json.NewEncoder(w).Encode(Object{"task_id": strings.Repeat("a", 24), "key": "demo", "serial": "board", "connection_id": "link", "request_id": "plan-unit"})
				case "/api/task":
					queries.Add(1)
					if mode == "missing" {
						w.WriteHeader(404)
						return
					}
					if r.URL.Query().Get("lookup_actor") != "decklab-mcp" || r.URL.Query().Get("request_id") != "plan-unit" {
						t.Error("wrong actor or request")
					}
					task := planChild(Object{"kind": "case-plan", "request_id": "plan-unit"}, 1)
					if mode == "mismatch" {
						plan.Name = "different"
					}
					task["result"] = Object{"case_plan": plan}
					json.NewEncoder(w).Encode(Object{"task": task})
				default:
					t.Error(r.URL.Path)
				}
			}), true, "test")
			args := Object{"plan": plan, "action": "start", "review": "stamp", "request_id": "plan-unit", "connection_id": "link"}
			if mode == "no-review" {
				delete(args, "review")
			}
			result, e := s.Case(context.Background(), recipeBoard, "run_test_plan", args)
			if (e == nil) != (mode == "lost" || mode == "ok") || submits.Load() > 1 || mode == "lost" && (queries.Load() != 1 || result["replayed"] != true) || mode == "no-review" && submits.Load() != 0 {
				t.Fatal(result, e)
			}
		})
	}
}

func TestPlanScriptAndDesktop(t *testing.T) {
	digest := strings.Repeat("c", 64)
	catalog := strings.Repeat("d", 64)
	login := strings.Repeat("e", 64)
	for _, tc := range []struct {
		mode, want, order string
	}{
		{"normal", "completed", "pc desktop board"},
		{"visual-fail", "failed", "pc desktop"},
		{"visual-unknown", "interrupted", "pc desktop"},
		{"visual-lookup", "completed", "pc desktop board"},
		{"cleanup", "interrupted", "pc desktop"},
		{"team-desktop", "completed", "pc desktop board"},
		{"team-fail", "failed", "pc desktop"},
		{"team-setup-closed", "failed", "pc desktop"},
		{"team-setup-uncertain", "interrupted", "pc desktop"},
		{"login", "completed", "pc desktop board"},
		{"changed", "failed", "pc desktop board"},
		{"partial", "failed", "pc"},
		{"missing-round", "failed", "pc"},
		{"wrong-total", "failed", "pc"},
		{"wrong-script", "interrupted", "pc"},
		{"wrong-project", "interrupted", "pc"},
		{"wrong-code", "interrupted", "pc"},
		{"wrong-partial", "interrupted", "pc"},
		{"wrong-site", "interrupted", "pc"},
		{"excess-rounds", "interrupted", "pc"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			var order []string
			n, lookups := 0, 0
			var visual Object
			s := PlanSession(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				answer := func(v Object) { json.NewEncoder(w).Encode(v) }
				body := Object{}
				if r.Method == "POST" {
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
					}
				}
				switch r.URL.Path {
				case "/api/devices":
					recipeDirectory(w, "link")
				case "/api/input-owner":
					answer(Object{"ok": true, "input_owner": nil})
				case "/api/capabilities":
					io.WriteString(w, strings.ReplaceAll(durable, "adb-command", "board-test"))
				case "/api/team-test-cases":
					id := r.URL.Query().Get("id")
					if id == "22" && r.URL.Query().Get("case_code") != "REF-22" {
						t.Error("visual plan lost case code")
					}
					target := map[string]string{"20": "pc", "21": "board", "22": "desktop"}[id]
					item := Object{"id": json.Number(id), "code": "REF-" + id, "name": "case " + id, "personal": true, "runnable": true, "target": target,
						"projects": []Object{{"code": "Example"}}, "project": "Example", "reviewed": true, "execution_mode": "script", "script_sha256": digest}
					if id == "22" {
						item["execution_mode"] = "ai_visual"
						item["visual_sha256"] = digest
						delete(item, "script_sha256")
					}
					answer(Object{"case": item, "mapped": true})
				case "/api/visual-case-catalog":
					answer(Object{"revision": catalog, "cases": []Object{{"id": "screen", "title": "observe", "session": "desktop"}}})
				case visualAccountPath:
					answer(Object{"revision": login})
				case visualRunPath:
					if r.Method == "GET" {
						lookups++
						if r.URL.Query().Get("run_id") != visual["run_id"] {
							t.Error("wrong visual lookup")
						}
						if tc.mode == "visual-unknown" {
							w.WriteHeader(404)
							answer(Object{})
							return
						}
						answer(visual)
						return
					}
					order = append(order, "desktop")
					if tc.mode == "login" && body["login_account_revision"] != login {
						t.Error("missing login revision")
					}
					visual = pick(body, "stage", "run_id", "case_id", "case_code", "revision", "camera_test_card", "visual_sha256")
					visual["state"] = "completed"
					visual["board"] = Object{"key": "demo", "serial": "board", "connection_id": "link"}
					visual["lease_released"] = true
					visual["desktop_cleanup_confirmed"] = tc.mode != "cleanup"
					outcome := Object{"id": body["case_id"], "verdict": "PASS"}
					visual["results"] = []Object{outcome}
					if tc.mode == "login" {
						visual["cases"] = []Object{{"id": "login", "login_action": "sign-in", "session": "login"}, {"id": body["case_id"], "session": "desktop"}}
						visual["results"] = []Object{{"id": "login", "verdict": "PASS"}, outcome}
						visual["login"] = Object{"executor": "GNOME", "boot_id": "test-boot", "desktop_cleanup_confirmed": true,
							"desktop_handoff": Object{"boot_id": "test-boot", "session": "g2"}}
					}
					if strings.HasPrefix(tc.mode, "team-") {
						if body["visual_sha256"] != digest || body["case_id"] != "TX-22" || body["case_code"] != "REF-22" {
							t.Error("missing team definition")
						}
						visual["team_verdict"] = "PASS"
						if strings.HasPrefix(tc.mode, "team-setup-") {
							closed := tc.mode == "team-setup-closed"
							visual["state"], visual["team_verdict"], visual["error"] = "failed", "INCONCLUSIVE", "远程桌面连接失败"
							visual["desktop_cleanup_confirmed"], visual["lease_released"] = closed, closed
							visual["results"] = []Object{}
						} else if tc.mode == "team-fail" {
							visual["team_verdict"] = "INCONCLUSIVE"
						}
					}
					if tc.mode == "visual-fail" {
						outcome["verdict"] = "FAIL"
					}
					if tc.mode == "visual-unknown" || tc.mode == "visual-lookup" {
						w.WriteHeader(503)
						answer(Object{})
						return
					}
					answer(visual)
				case "/api/task-start":
					n++
					target := "pc"
					if n == 2 {
						target = "board"
					}
					order = append(order, target)
					if body["kind"] != "board-test" || body["source"] != "titanx" || body["project"] != "Example" || body["rounds"] != float64(500) ||
						n == 1 && (body["script_sha256"] != digest || body["board_script_sha256"] != nil) ||
						n == 2 && (body["board_script_sha256"] != digest || body["script_sha256"] != nil) {
						t.Error("version or execution site lost", body)
					}
					if tc.mode == "changed" && n == 2 {
						w.WriteHeader(409)
						answer(Object{"error": "changed"})
						return
					}
					child := planChild(body, n)
					child["kind"] = "team-plan"
					result := Object{"personal": true, "project": "Example", "case_id": body["case"], "source": "titanx", "target": target, "platform_task_id": 4 + n, "total_rounds": 500, "completed_rounds": 500, "script_sha256": digest, "cleanup_confirmed": true}
					if body["case_code"] != "REF-"+fmt.Sprint(body["case"]) {
						t.Error("legacy ID-only plan did not pin reviewed case code")
					}
					result["case_code"] = body["case_code"]
					switch tc.mode {
					case "wrong-code":
						result["case_code"] = "OTHER"
					case "wrong-partial":
						child["state"] = "failed"
						result["completed_rounds"], result["case_code"] = 71, "OTHER"
					case "wrong-site":
						result["target"] = "board"
					case "excess-rounds":
						result["completed_rounds"] = 501
					case "partial":
						child["state"] = "failed"
						result["completed_rounds"] = 71
					case "missing-round":
						result["completed_rounds"] = 499
					case "wrong-total":
						result["total_rounds"] = 501
					case "wrong-script":
						result["script_sha256"] = catalog
					case "wrong-project":
						result["project"] = "Other"
					}
					child["result"] = result
					answer(Object{"task": child})
				default:
					t.Errorf("unexpected route %s", r.URL.Path)
					w.WriteHeader(400)
				}
			}), true, "test")
			desktop := CaseStep{Kind: "visual", Stage: "desktop", Catalog: catalog, CaseID: "screen"}
			if strings.HasPrefix(tc.mode, "team-") {
				desktop.CaseID = "TX-22"
				desktop.CaseCode = "REF-22"
				desktop.Stage = "team-desktop"
				desktop.VisualSHA = digest
				if strings.HasPrefix(tc.mode, "team-setup-") {
					desktop.Stage = "team-setup"
				}
			}
			if tc.mode == "login" {
				desktop.Stage = "login-desktop"
			}
			plan := CasePlan{Name: "mixed", Steps: []CaseStep{
				{Kind: "titanx", CaseID: "20", Rounds: 500, ScriptSHA: digest}, desktop, {Kind: "titanx", CaseID: "21", Rounds: 500},
			}}
			final := runFixturePlan(t, s, plan, 0)
			if final["state"] != tc.want || strings.Join(order, " ") != tc.order || lookups > 1 {
				t.Fatal("run", order, final)
			}
			first := list(final, "report")[0].(Object)
			if strings.HasPrefix(tc.mode, "team-setup-") {
				want := "observed"
				if tc.mode == "team-setup-uncertain" {
					want = "unknown"
				}
				entry := list(final, "report")[1].(Object)
				attempt := list(entry, "attempts")[0].(Object)
				if final["outcome"] != want || attempt["run_id"] != visual["run_id"] || first["state"] != "completed" {
					t.Error("lost original attempt or prior step", final)
				}
			}
			if tc.mode == "partial" && (fmt.Sprint(first["completed_rounds"]) != "71" || fmt.Sprint(first["platform_task_id"]) != "5") {
				t.Error("lost confirmed rounds")
			}
			if strings.HasPrefix(tc.mode, "wrong-") && (has(first, "completed_rounds") || has(first, "platform_task_id")) ||
				tc.mode == "excess-rounds" && has(first, "completed_rounds") {
				t.Error("unverified receipt counted", first)
			}
			if steps := list(final, "report"); len(steps) > 1 {
				if gui := steps[1].(Object); gui["target"] != "desktop" || gui["stage"] != desktop.Stage {
					t.Error("missing desktop target or stage", gui)
				}
			}
			if strings.Contains(fmt.Sprint(final), login) {
				t.Error("exposed login revision")
			}
			for _, bad := range []CaseStep{
				{Kind: "titanx", CaseID: "21", CaseCode: "REF-20"},
				{Kind: "titanx", CaseID: "21", ScriptSHA: digest}, {Kind: "titanx", CaseID: "20", BoardSHA: digest},
				{Kind: "titanx", CaseID: "21", BoardSHA: catalog}, {Kind: "titanx", CaseID: "21", Project: "Other"},
			} {
				if _, e := s.ReviewPlan(t.Context(), recipeBoard, CasePlan{Name: "pin", Steps: []CaseStep{bad}}); e == nil {
					t.Error("accepted wrong target, project or pin", bad)
				}
			}
		})
	}
}
