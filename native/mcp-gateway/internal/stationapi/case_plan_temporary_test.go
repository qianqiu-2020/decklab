package stationapi

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationcases"
)

func uploadPlan() CasePlan {
	u := &stationcases.TemporaryUpload{RequestID: strings.Repeat("b", 32), BootID: "11223344-0000-4000-8000-000000000001", SHA256: strings.Repeat("c", 64), Size: 2048}
	return CasePlan{Name: "single board tool", Steps: []CaseStep{
		{Kind: "shell", CaseID: recipeShell, Revision: 1, Channels: []string{"adb"}},
		{Kind: "titanx", CaseID: "21", CaseCode: "REF-21", BoardSHA: strings.Repeat("e", 64), Project: "Example", Rounds: 1, Temporary: u},
		{Kind: "shell", CaseID: "shell-222222222222222222222222", Revision: 2, Channels: []string{"adb"}},
		{Kind: "check", Systems: []string{"debian"}, Channels: []string{"adb"}},
	}}
}

func TestPlanTemporaryUploadShape(t *testing.T) {
	if _, err := ParseCasePlan(uploadPlan()); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*CasePlan){
		func(p *CasePlan) { p.Steps = p.Steps[1:] },
		func(p *CasePlan) { p.Steps = p.Steps[:2] },
		func(p *CasePlan) { p.Steps[0].Retries = 1 },
		func(p *CasePlan) { p.Steps[2].Channels = []string{"ssh"} },
		func(p *CasePlan) { p.Steps[1].BoardSHA = "" },
		func(p *CasePlan) { p.Steps[1].Rounds = 2 },
		func(p *CasePlan) { p.Steps[1].Temporary.RequestID = "invalid" },
		func(p *CasePlan) { p.Steps[1].Temporary.BootID = "invalid" },
		func(p *CasePlan) { p.Steps[1].Temporary.SHA256 = "invalid" },
		func(p *CasePlan) { p.Steps[1].Temporary.Size = -1 },
		func(p *CasePlan) { p.Steps[2].Temporary = p.Steps[1].Temporary },
		func(p *CasePlan) { p.Steps = append(p.Steps, p.Steps...) },
	} {
		plan := uploadPlan()
		change(&plan)
		if _, err := ParseCasePlan(plan); err == nil {
			t.Errorf("accepted invalid temporary scope %#v", plan)
		}
	}
	for _, extra := range []any{nil, Object{"path": "/unexpected"}} {
		if _, err := ParseCasePlan(Object{"name": "bad", "steps": []Object{{"kind": "check", "systems": []string{"x"}, "temporary_upload": extra}}}); err == nil {
			t.Fatal("invalid temporary option")
		}
	}
}

func TestPlanTemporaryUpload(t *testing.T) {
	for _, tc := range []struct {
		mode, state string
		writes      string
		done        int
	}{
		{"normal", "completed", "prepare test cleanup next", 4},
		{"failed", "failed", "prepare test cleanup", 2},
		{"cancel", "cancelled", "prepare cleanup", 2},
		{"cancel-running", "cancelled", "prepare test cleanup", 3},
		{"no-marker", "failed", "prepare", 0},
		{"extra-output", "failed", "prepare", 0},
		{"wrong-upload", "failed", "", 0},
		{"overwrite", "failed", "", 0},
		{"wrong-board", "failed", "", 0},
		{"missing-generation", "failed", "", 0},
		{"old-receipt", "interrupted", "prepare", 0},
		{"changed-boot", "failed", "prepare test", 2},
		{"changed-file", "failed", "prepare test", 2},
		{"changed-script", "failed", "prepare test", 2},
		{"before-create", "failed", "prepare test cleanup", 2},
		{"absent-receipt", "interrupted", "prepare test", 1},
		{"conflicting-create", "interrupted", "prepare test", 1},
		{"different-case", "interrupted", "prepare test", 1},
		{"lost-test", "interrupted", "prepare test", 1},
		{"unclean", "interrupted", "prepare test", 1},
		{"lost-cleanup", "interrupted", "prepare test cleanup", 1},
		{"cleanup-failure", "failed", "prepare test cleanup", 1},
		{"release-failure", "interrupted", "prepare test cleanup", 2},
		{"old-release", "interrupted", "prepare", 0},
		{"wrong-release", "interrupted", "prepare", 0},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			plan := uploadPlan()
			u := plan.Steps[1].Temporary
			var writes []string
			var tasks []Object
			claims, releases := 0, 0
			lease := func() string { return fmt.Sprintf("claim-%d", claims) }
			generation := func() int { return 30 + claims }
			up := planChild(Object{"request_id": u.RequestID, "kind": "file-upload"}, 123)
			up["outcome"] = "verified"
			up["result"] = Object{"channel": "adb", "ok": true, "boot_id": u.BootID, "path": "/run/decklab-" + u.RequestID, "size": u.Size, "overwrite": false,
				"reservation_id": "upload", "lease_generation": 13, "artifact_id": strings.Repeat("a", 24), "sha256": u.SHA256}
			actions := map[string]string{"prepare": "DECKLAB_READY_", "cleanup": "DECKLAB_REMOVED_"}
			s := PlanSession(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				answer := func(m Object) { json.NewEncoder(w).Encode(m) }
				var m Object
				if r.Method == "POST" {
					if e := json.NewDecoder(r.Body).Decode(&m); e != nil {
						t.Error(e)
					}
				}
				switch r.URL.Path {
				case "/api/devices":
					recipeDirectory(w, "link")
				case "/api/hardware":
					boot := u.BootID
					if tc.mode == "changed-boot" && len(writes) >= 2 {
						boot = "11223344-0000-4000-8000-000000000002"
					}
					answer(Object{"adb_binding": Object{"serial": "board", "connection_id": "link", "usb_port": "1-2", "boot_id": boot}})
				case "/api/capabilities":
					io.WriteString(w, strings.ReplaceAll(strings.TrimSuffix(durable, "}"), `"adb-command"`, `"adb-command","board-test"`)+`,"execution_lease":{"supported":true,"resource":"board","scope":"collector"}}`)
				case "/api/input-owner":
					answer(Object{"ok": true, "input_owner": nil})
				case "/api/input-claim":
					claims++
					answer(Object{"ok": true, "input_owner": Object{"scope": "board", "serial": "board", "state": "active", "expires": time.Now().Unix() + 900, "id": lease(), "generation": generation()},
						"execution_lease": Object{"id": lease(), "generation": generation(), "token": "fixture-token"}})
				case "/api/input-release":
					releases++
					if obj(m, "execution_lease")["id"] != lease() || has(m, "process_stopped_confirmed") {
						t.Error("released the wrong claim")
					}
					if tc.mode == "release-failure" && releases == 2 {
						w.WriteHeader(409)
						return
					}
					res := Object{"ok": true, "input_owner": nil}
					if tc.mode != "old-release" {
						res["released_lease"] = Object{"id": lease(), "serial": "board", "generation": generation()}
						if tc.mode == "wrong-release" {
							obj(res, "released_lease")["generation"] = generation() - 1
						}
					}
					answer(res)
				case "/api/board-test-cases":
					rows := []Object{}
					for _, i := range []int{0, 2} {
						step := plan.Steps[i]
						role := plan.temporaryStep(i).role
						cmd := fmt.Sprintf("check %s /run/decklab-%s %s %s", role, u.RequestID, u.BootID, u.SHA256)
						if i == 2 && tc.mode == "changed-script" && len(writes) > 1 {
							cmd += " changed"
						}
						rows = append(rows, Object{"id": step.CaseID, "target": "board", "revision": step.Revision, "name": role, "timeout": 30,
							"commands": []Object{{"command": cmd, "expected": actions[role] + u.RequestID}}})
					}
					answer(Object{"cases": rows})
				case "/api/team-test-cases":
					answer(Object{"mapped": true, "case": Object{"id": 21, "code": "REF-21", "name": "example", "execution_mode": "script",
						"target": "board", "personal": true, "runnable": true, "reviewed": true, "script_sha256": plan.Steps[1].BoardSHA, "projects": []Object{{"code": "Example"}}}})
				case "/api/task":
					if r.URL.Query().Get("request_id") != u.RequestID {
						w.WriteHeader(404)
						return
					}
					switch tc.mode {
					case "wrong-upload":
						obj(up, "result")["sha256"] = strings.Repeat("d", 64)
					case "overwrite":
						obj(up, "result")["overwrite"] = true
					case "wrong-board":
						up["targets"] = []Object{{"serial": "other", "connection_id": "link"}}
					case "missing-generation":
						delete(obj(up, "result"), "lease_generation")
					case "changed-file":
						if len(writes) >= 2 {
							up["id"] = strings.Repeat("f", 24)
						}
					}
					answer(Object{"task": up})

				case "/api/task-start":
					child := planChild(m, len(tasks)+1)
					switch m["kind"] {
					case "board-test":
						writes = append(writes, "test")
						child["kind"] = "team-plan"
						result := Object{"case_id": m["case"], "case_code": "REF-21", "source": "titanx", "target": "board", "personal": true, "project": "Example",
							"script_sha256": plan.Steps[1].BoardSHA, "total_rounds": 1, "completed_rounds": 1, "platform_task_id": 35, "cleanup_confirmed": true}
						child["result"] = result
						switch tc.mode {
						case "failed", "lost-cleanup", "cleanup-failure":
							child["state"] = "failed"
							result["completed_rounds"] = 0
						case "before-create", "absent-receipt", "conflicting-create", "different-case":
							child["outcome"], child["state"] = "not-issued", "failed"
							child["result"] = Object{"case_id": m["case"], "platform_created": false, "source": "titanx", "personal": true, "total_rounds": 1, "cleanup_confirmed": true}
							switch tc.mode {
							case "absent-receipt":
								delete(obj(child, "result"), "platform_created")
							case "conflicting-create":
								result["platform_created"] = false
								child["result"] = result
							case "different-case":
								obj(child, "result")["case_id"] = 22
							}
						case "lost-test":
							child["outcome"] = "unknown"
						case "unclean":
							result["cleanup_confirmed"] = false
						}
					case "adb-command":
						command := str(m, "command")
						role, out := "next", "debian"
						for key, prefix := range actions {
							if strings.Contains(command, "check "+key+" ") {
								if !strings.HasPrefix(command, plan.temporaryStep(1).guard()) {
									t.Error("no boot guard")
								}
								role, out = key, prefix+u.RequestID
							}
						}
						writes = append(writes, role)
						if obj(m, "execution_lease")["id"] != lease() {
							t.Error("wrong command lease")
						}
						receipt := Object{"reservation_id": lease(), "lease_generation": generation(), "boot_id": u.BootID, "state": "exited", "exit_code": 0, "stdout": out + "\n"}
						switch tc.mode {
						case "old-receipt":
							delete(receipt, "boot_id")
						case "no-marker":
							receipt["stdout"] = ""
						case "extra-output":
							receipt["stdout"] = out + "\nother"
						case "lost-cleanup":
							if role == "cleanup" {
								w.WriteHeader(502)
								return
							}
						case "cleanup-failure":
							if role == "cleanup" {
								receipt["exit_code"] = 2
							}
						}
						child["result"] = Object{"adb_receipt": receipt, "cleanup_confirmed": true}
					default:
						t.Fatalf("unexpected operation %v", m["kind"])
					}
					tasks = append(tasks, child)
					answer(Object{"task": child})
				default:
					t.Errorf("unexpected route %s", r.URL.Path)
					w.WriteHeader(400)
				}
			}), false, "test")
			review, err := s.ReviewPlan(t.Context(), recipeBoard, plan)
			if err != nil {
				t.Fatal(err)
			}
			if review.Items[2]["temporary_role"] != "cleanup" {
				t.Fatal("missing preview")
			}
			var final Object
			s.ExecutePlan(recipeBoard, "dddddddddddddddddddddddd", plan, review, func(data Object) (bool, error) {
				b, _ := json.Marshal(data)
				final, _ = Decode(b)
				if strings.Contains(string(b), "fixture-token") || strings.Contains(string(b), "check prepare") {
					t.Fatal("private data in parent")
				}
				step, _ := number64(obj(final, "progress"), "step")
				return !(tc.mode == "cancel" && step >= 2 || tc.mode == "cancel-running" && step >= 3), nil
			})
			done, _ := number64(obj(final, "progress"), "done")
			if final["state"] != tc.state || strings.Join(writes, " ") != tc.writes || int(done) != tc.done || claims != releases {
				t.Fatalf("writes=%v claims=%d releases=%d state=%v done=%d message=%v report=%v", writes, claims, releases, final["state"], done, final["message"], list(final, "report"))
			}
			if tc.mode == "failed" || tc.mode == "cancel" || tc.mode == "normal" || tc.mode == "before-create" {
				rows := list(final, "report")
				for i, role := range []string{"prepare", "test", "cleanup"} {
					row := rows[i].(Object)
					if row["temporary_role"] != role || row["upload_task_id"] != up["id"] || !plan.temporaryStep(i).matches(row) {
						t.Fatalf("lost upload binding: %v", row)
					}
					if role == "test" {
						if tc.mode == "before-create" && (row["platform_created"] != false || list(row, "attempts")[0].(Object)["outcome"] != "not-issued") {
							t.Error("lost pre-dispatch evidence")
						}
						if row["temporary_stopped"] != true || tc.mode == "failed" && row["state"] != "failed" {
							t.Error("masked original status")
						}
						continue
					}
					attempts := list(row, "attempts")
					if len(attempts) != 1 || row["lease_released"] != true || attempts[0].(Object)["matched"] != true || attempts[0].(Object)["boot_id"] != u.BootID {
						t.Fatal("missing evidence", row)
					}
				}
			}
		})
	}
}
