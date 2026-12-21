package stationapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func usbPlanStep(stage string) CaseStep {
	return CaseStep{Kind: "visual", Stage: stage, CaseID: "TX-22", CaseCode: "REF-22", VisualSHA: strings.Repeat("a", 64), Catalog: strings.Repeat("b", 64), DesktopTransport: "usb"}
}

func TestPlanDesktopTransport(t *testing.T) {
	for _, stage := range []string{"team-setup", "team-login", "team-login-desktop", "team-desktop", "setup", "login-desktop"} {
		p := CasePlan{Name: "Desktop", Steps: []CaseStep{usbPlanStep(stage)}}
		parsed, err := ParseCasePlan(p)
		if stage == "team-desktop" || !strings.HasPrefix(stage, "team-") {
			if err == nil {
				t.Fatal("accepted", stage)
			}
			continue
		}
		if err != nil || parsed.Steps[0].DesktopTransport != "usb" {
			t.Fatal(stage, err)
		}
		p.Steps[0].DesktopTransport = ""
		prev, err := ParseCasePlan(p)
		if err != nil || parsed.Review(recipeBoard) == prev.Review(recipeBoard) {
			t.Fatal("USB choice not bound to review", err)
		}
	}
	raw, _ := json.Marshal(usbPlanStep("team-setup"))
	for _, v := range []any{"network", "", nil, true, []string{"usb"}, "USB"} {
		row, _ := Decode(raw)
		row["desktop_transport"] = v
		if _, e := ParseCasePlan(Object{"name": "test", "steps": []Object{row}}); e == nil {
			t.Fatalf("accepted invalid transport %v", v)
		}
	}
	if _, e := ParseCasePlan(CasePlan{Name: "test", Steps: []CaseStep{{Kind: "check", Systems: []string{"sample"}, DesktopTransport: "usb"}}}); e == nil {
		t.Fatal("accepted non-visual USB")
	}
}

func TestPlanUSBReceipts(t *testing.T) {
	const boot = "00000000-0000-0000-0000-000000000000"
	for _, test := range []struct{ mode, stage, want string }{
		{"setup", "team-setup", "completed"}, {"login", "team-login", "completed"}, {"handoff", "team-login-desktop", "completed"},
		{"failed-open", "team-setup", "failed"}, {"failed-login", "team-login", "failed"}, {"lost-start", "team-setup", "completed"},
		{"request-missing", "team-login", "interrupted"}, {"missing", "team-setup", "interrupted"}, {"network", "team-login", "interrupted"},
		{"boot", "team-login", "interrupted"}, {"wrong-frame", "team-setup", "interrupted"}, {"cleanup", "team-login", "interrupted"},
		{"denied", "team-setup", "blocked"}, {"old-worker", "team-setup", "blocked"}, {"old-collector", "team-setup", "blocked"},
		{"no-login", "team-login", "blocked"},
	} {
		t.Run(test.mode, func(t *testing.T) {
			step := usbPlanStep(test.stage)
			plan := CasePlan{Name: "Desktop", Steps: []CaseStep{step}}
			login := strings.Repeat("c", 64)
			var receipt Object
			posts, reads := 0, 0
			client := PlanSession(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				send := func(v Object) {
					if err := json.NewEncoder(w).Encode(v); err != nil {
						t.Error(err)
					}
				}
				switch r.URL.Path {
				case "/api/devices":
					recipeDirectory(w, "link")
				case "/api/input-owner":
					send(Object{"ok": true, "input_owner": nil})
				case "/api/capabilities":
					w.Write([]byte(durable))
				case "/api/visual-case-catalog":
					send(Object{"revision": step.Catalog, "desktop_usb_supported": test.mode != "old-worker"})
				case visualAccountPath:
					send(Object{"revision": login, "can_start_login": test.mode != "no-login"})
				case "/api/team-test-cases":
					item := Object{"id": 22, "name": "Desktop", "code": step.CaseCode, "personal": true, "target": "desktop", "execution_mode": "ai_visual", "visual_sha256": step.VisualSHA, "runnable": true, "reviewed": true, "review_status": 2, "desktop_access": "allowed", "desktop_usb_available": true}
					if test.mode == "denied" {
						item["desktop_access"] = "disabled"
					}
					if test.mode == "old-collector" {
						delete(item, "desktop_usb_available")
					}
					send(Object{"case": item, "mapped": true, "configured": true})
				case visualRunPath:
					if r.Method == "GET" {
						reads++
						if r.URL.Query().Get("run_id") != receipt["run_id"] {
							t.Error("different run")
						}
						send(receipt)
						return
					}
					posts++
					body := Object{}
					if e := json.NewDecoder(r.Body).Decode(&body); e != nil {
						t.Error(e)
					}
					if body["desktop_transport"] != "usb" || body["case_code"] != step.CaseCode || step.loginRequired() != (body["login_account_revision"] == login) {
						t.Error("lost request binding")
					}
					receipt = pick(body, "stage", "run_id", "case_id", "case_code", "revision", "camera_test_card", "visual_sha256", "desktop_transport")
					receipt["board"] = Object{"key": "demo", "serial": "board", "connection_id": "link"}
					receipt["lease_released"], receipt["desktop_cleanup_confirmed"] = true, true
					receipt["state"], receipt["team_verdict"] = "completed", "PASS"
					receipt["desktop_connection"] = Object{"transport": "usb", "provider": "rdp", "boot_id": boot, "debug": "fixture-token"}
					if step.loginRequired() {
						receipt["login"] = Object{"executor": "GNOME", "boot_id": boot}
					}
					item := Object{"id": "TX-22-1", "verdict": "PASS"}
					receipt["results"] = []Object{item}
					switch test.mode {
					case "request-missing":
						delete(receipt, "desktop_transport")
					case "missing":
						delete(receipt, "desktop_connection")
					case "network":
						obj(receipt, "desktop_connection")["transport"] = "network"
					case "boot":
						obj(receipt, "login")["boot_id"] = "different"
					case "wrong-frame":
						item["desktop_connection"] = Object{"provider": "rdp", "transport": "network"}
					case "cleanup":
						receipt["lease_released"] = false
					case "failed-open", "failed-login":
						delete(receipt, "desktop_connection")
						receipt["state"], receipt["team_verdict"], receipt["error"] = "failed", "INCONCLUSIVE", "连接失败"
					case "lost-start":
						w.WriteHeader(503)
						send(Object{})
						return
					}
					send(receipt)
				default:
					t.Error("unexpected call", r.URL.Path)
					w.WriteHeader(404)
				}
			}), true, "test")
			review, e := client.ReviewPlan(t.Context(), recipeBoard, plan)
			if test.want == "blocked" {
				if e == nil || posts != 0 {
					t.Fatal("unsafe preview")
				}
				return
			}
			if e != nil || review.Items[0]["desktop_transport"] != "usb" || posts != 0 {
				t.Fatal("invalid preview", e)
			}
			final := runFixturePlan(t, client, plan, 0)
			report := list(final, "report")[0].(Object)
			if posts != 1 || reads > 1 || test.mode == "lost-start" && reads != 1 || final["state"] != test.want || report["desktop_transport"] != "usb" {
				t.Fatal("wrong status or repeated", final["state"], final["message"], posts, reads)
			}
			if test.want == "failed" && (report["desktop_connection"] != nil || final["outcome"] != "observed") {
				t.Fatal("invented successful connection")
			}
			if test.want == "interrupted" && final["outcome"] != "unknown" {
				t.Fatal("unknown outcome lost")
			}
			compact := taskView(Object{"task": Object{"kind": "case-plan", "state": final["state"], "result": Object{"case_plan": plan, "report": final["report"]}}}, true)
			row := obj(compact, "result")["case_results"].([]Object)[0]
			if row["run_id"] != receipt["run_id"] || row["desktop_transport"] != "usb" || test.want == "completed" && obj(row, "desktop_connection")["boot_id"] != boot {
				t.Fatal("compact receipt lost binding")
			}
		})
	}
}

func TestPlanMediaReview(t *testing.T) {
	for _, team := range []bool{false, true} {
		for _, availability := range []any{false, true, nil} {
			profile := Object{"id": "GUI-20", "session": "desktop", "fixture": "release-document.pdf", "fixture_available": availability}
			step := usbPlanStep("team-desktop")
			step.DesktopTransport = ""
			if !team {
				step.Stage, step.CaseID, step.CaseCode, step.VisualSHA = "desktop", "GUI-20", "", ""
			}
			client := PlanSession(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/visual-case-catalog":
					json.NewEncoder(w).Encode(Object{"revision": step.Catalog, "cases": []Object{profile}})
				case "/api/team-test-cases":
					json.NewEncoder(w).Encode(Object{"case": Object{"id": 22, "code": step.CaseCode, "visual_sha256": step.VisualSHA,
						"prerequisite": "DeckLab GUI-20 · 文档", "fixture_available": true}})
				default:
					t.Errorf("unexpected %s", r.URL.Path)
				}
			}), true, "test")
			review, e := client.ReviewPlan(t.Context(), recipeBoard, CasePlan{Name: "media", Steps: []CaseStep{step}})
			if availability == false {
				if e == nil || !strings.Contains(e.Error(), "第 1 步") || !strings.Contains(e.Error(), "release-document.pdf") {
					t.Fatal(team, review, e)
				}
			} else if e != nil || (review.Items[0]["fixture"] == profile["fixture"]) != (availability == true) {
				t.Fatal(team, review, e)
			}
		}
	}
}
