package stationapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationcases"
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
		{"no-login", "team-login", "blocked"}, {"missing-desktop", "team-setup", "blocked"},
		{"Debian-K1", "team-setup", "completed"}, {"Debian-K3", "team-login", "completed"},
		{"Debian-slot", "team-login", "interrupted"}, {"Debian-chip", "team-setup", "interrupted"},
		{"Debian-no-slot", "team-setup", "blocked"}, {"Debian-lost", "team-setup", "completed"},
	} {
		t.Run(test.mode, func(t *testing.T) {
			step := usbPlanStep(test.stage)
			board, chip := recipeBoard, ""
			if strings.HasPrefix(test.mode, "Debian-") {
				chip = "K1"
				if test.mode == "Debian-K3" {
					chip = "K3"
				}
				board = releaseBoardFixture(chip)
			}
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
					if chip != "" {
						send(Object{"devices": []Object{board.Row}})
						return
					}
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
					if chip != "" {
						item["project"], item["projects_explicit"] = "Debian", true
						item["projects"] = []Object{{"code": "Debian", "board_models": []string{"K1-MUSE-Pi-Pro", "K3-Pico-ITX"}}}
						if test.mode != "Debian-no-slot" {
							item["device_code"] = "slot3"
						}
					}
					if test.mode == "denied" {
						item["desktop_access"] = "disabled"
					}
					if test.mode == "old-collector" {
						delete(item, "desktop_usb_available")
					}
					if test.mode == "missing-desktop" {
						item["desktop_available"] = false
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
					if body["desktop_transport"] != "usb" || body["case_code"] != step.CaseCode || step.LoginRequired() != (body["login_account_revision"] == login) {
						t.Error("lost request binding")
					}
					receipt = pick(body, "stage", "run_id", "case_id", "case_code", "revision", "camera_test_card", "visual_sha256", "desktop_transport")
					receipt["board"] = Object{"key": "demo", "serial": "board", "connection_id": "link"}
					receipt["lease_released"], receipt["desktop_cleanup_confirmed"] = true, true
					if chip != "" {
						receipt["chip"], receipt["project"], receipt["device_code"] = chip, "Debian", "slot3"
					}
					receipt["state"], receipt["team_verdict"] = "completed", "PASS"
					receipt["desktop_connection"] = Object{"transport": "usb", "provider": "rdp", "boot_id": boot, "debug": "fixture-token"}
					if step.LoginRequired() {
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
					case "Debian-slot":
						receipt["device_code"] = "other"
					case "Debian-chip":
						receipt["chip"] = "K3"
					case "lost-start", "Debian-lost":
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
			review, e := client.ReviewPlan(t.Context(), board, plan)
			if test.want == "blocked" {
				if e == nil || posts != 0 {
					t.Fatal("unsafe preview")
				}
				return
			}
			if e != nil || review.Items[0]["desktop_transport"] != "usb" || posts != 0 {
				t.Fatal("invalid preview", e)
			}
			final := runFixturePlanOn(t, client, board, plan, 0)
			report := list(final, "report")[0].(Object)
			if chip != "" {
				for _, item := range []Object{review.Items[0], report} {
					if item["chip"] != chip || item["project"] != "Debian" || item["device_code"] != "slot3" || has(item, "release_check") {
						t.Error("lost reviewed Debian board or used cross-project exception")
					}
				}
				if test.mode == "Debian-lost" && reads != 1 {
					t.Error("missing recovery by original ID")
				}
			}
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

func TestPlanSessionHandoffCompact(t *testing.T) {
	for _, confirmed := range []bool{true, false} {
		step := Object{"step": 1, "kind": "visual", "session_handoff": "lock", "session_handoff_confirmed": confirmed, "pinyin_input_confirmed": confirmed,
			"login_boot_id": "current", "login_session": "s2", "desktop_cleanup_confirmed": true, "lease_released": confirmed,
			"attempts": []any{Object{"run_id": "run"}}, "handoff_uid": "hidden", "account_binding": "hidden"}
		task := Object{"kind": "case-plan", "state": "completed", "progress": step, "result": Object{"case_plan": Object{}, "report": []any{step}}}
		v := taskView(Object{"task": task}, true)
		results, _ := obj(v, "result")["case_results"].([]Object)
		if len(results) != 1 {
			t.Fatal("missing visual result")
		}
		r := results[0]
		for _, got := range []Object{r, obj(v, "progress")} {
			for _, k := range []string{"session_handoff", "session_handoff_confirmed", "pinyin_input_confirmed", "login_session", "login_boot_id", "desktop_cleanup_confirmed", "lease_released"} {
				if got[k] != step[k] {
					t.Fatal("lost handoff field", k)
				}
			}
			if has(got, "handoff_uid") || has(got, "account_binding") {
				t.Fatal("private login details in summary")
			}
		}
		if r["run_id"] != "run" {
			t.Fatal("lost run id")
		}
	}
}

func TestPlanSessionHandoffMCP(t *testing.T) {
	for _, tc := range []struct {
		stage, next, action string
		valid               bool
	}{
		{"team-login", "team-login-desktop", "lock", true},
		{"team-login", "team-login", "verify-empty", true},
		{"team-login-desktop", "team-login", "logout", true},
		{"team-login-desktop", "team-login", "verify-empty", false},
		{"team-login", "team-login-desktop", "logout", false},
		{"team-login-desktop", "team-login-desktop", "", false},
		{"team-setup", "team-login", "lock", false},
	} {
		plan := CasePlan{Name: "chain", Steps: []CaseStep{usbPlanStep(tc.stage), usbPlanStep(tc.next)}}
		s := PlanSession(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/case-plans" {
				t.Fatal(r.URL.Path)
			}
			first := Object{"code": "REF-22", "desktop_transport": "usb"}
			if tc.action != "" {
				first["session_handoff"] = tc.action
			}
			json.NewEncoder(w).Encode(Object{"key": "demo", "serial": "board", "connection_id": "link", "review": "review",
				"writes_disk": false, "steps": []Object{first, {"code": "REF-22", "desktop_transport": "usb"}}})
		}), true, "test")
		_, e := s.Case(t.Context(), recipeBoard, "run_test_plan", Object{"action": "preview", "plan": plan, "connection_id": "link"})
		if (e == nil) != tc.valid {
			t.Fatal(tc, e)
		}
	}
}

func TestPlanPinyinUsesReviewedCode(t *testing.T) {
	board := recipeBoard
	board.Row = Object{"info": Object{"model": "SpacemiT K3 Pico-ITX"}}
	step := usbPlanStep("team-login-desktop")
	step.CaseID, step.CaseCode, step.VisualSHA = "TX-4931", "", "500a22725e84bbc306efb20a2e4af30edf2c65e11af6df799550a66c47509a7a"
	plan := CasePlan{Name: "Desktop", Steps: []CaseStep{step}}
	for _, supported := range []any{nil, false, "true", true} {
		client := PlanSession(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var reply Object
			switch r.URL.Path {
			case "/api/devices":
				recipeDirectory(w, "link")
				return
			case "/api/input-owner":
				reply = Object{"ok": true, "input_owner": nil}
			case "/api/capabilities":
				w.Write([]byte(durable))
				return
			case "/api/visual-case-catalog":
				reply = Object{"revision": step.Catalog, "desktop_usb_supported": true}
				if supported != nil {
					reply["pinyin_input_supported"] = supported
				}
			case visualAccountPath:
				reply = Object{"revision": strings.Repeat("c", 64), "can_start_login": true}
			case "/api/team-test-cases":
				reply = Object{"configured": true, "mapped": true, "case": Object{"id": 4931, "projects_explicit": true, "projects": []Object{{"code": "K3"}}, "project": "K3", "name": "Keyboard", "code": "OS_DEBIAN_FCITX_0001", "personal": true, "target": "desktop", "execution_mode": "ai_visual", "visual_sha256": step.VisualSHA, "runnable": true, "desktop_access": "allowed", "desktop_usb_available": true}}
			default:
				t.Fatalf("unexpected %s", r.URL.Path)
			}
			json.NewEncoder(w).Encode(reply)
		}), true, "test")
		review, err := client.ReviewPlan(t.Context(), board, plan)
		if supported == true {
			if err != nil || review.Items[0]["code"] != "OS_DEBIAN_FCITX_0001" {
				t.Fatalf("preflight: %v", err)
			}
		} else if err == nil || !strings.Contains(err.Error(), "逐键") {
			t.Fatalf("capability %v: %v", supported, err)
		}
	}
}

func TestPlanLogoutRequiresNewSession(t *testing.T) {
	for _, session := range []string{"", "previous", "next"} {
		report := []Object{{"session_handoff": "logout", "login_session": "previous", "login_boot_id": "boot"}, {"stage": "team-login"}}
		login := Object{"executor": "GNOME", "boot_id": "boot", "desktop_cleanup_confirmed": true}
		if session != "" {
			login["desktop_handoff"] = Object{"boot_id": "boot", "session": session}
		}
		if verifiedPlanLogin(login, stationcases.LoginSequence{Step: 2, Previous: "first"}, report) != (session == "next") {
			t.Fatal("invalid logout transition", session)
		}
	}
}

// Case plans must stop at read-only review, before entering download mode.
func TestFlashReviewCompanion(t *testing.T) {
	for _, tc := range []struct{ name, format, problem string }{
		{"duplicate", "mtd", "同一份文件"}, {"second-os", "gpt", "系统盘分区表"},
		{"separate", "mtd", ""}, {"legacy", "", ""}, {"system-only", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			step := CaseStep{Artifact: strings.Repeat("a", 24), Firmware: strings.Repeat("b", 24), Storage: "nvme:0"}
			if tc.name == "system-only" {
				step.Firmware = ""
			}
			file := func(id, format string) Object {
				sha := strings.Repeat(id[:1], 64)
				if tc.name == "duplicate" {
					sha = strings.Repeat("a", 64)
				}
				job := Object{"state": "completed"}
				if format != "" {
					job["result"] = Object{"preparation": Object{"catalogue": []any{Object{"name": "layout.json", "format": format, "selected": true}}}}
				}
				return Object{"state": "ready", "id": id, "serial": recipeBoard.Serial, "name": "fixture.zip", "size": 32, "sha256": sha, "preparation_task": job}
			}
			client := PlanSession(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Errorf("non-review request %s", r.Method)
				}
				switch r.URL.Path {
				case "/api/hardware":
					json.NewEncoder(w).Encode(Object{"controlled_download_supported": true, "wiring": Object{"revision": strings.Repeat("a", 64)}})
				case "/api/image-library":
					files := []Object{file(step.Artifact, "gpt")}
					if step.Firmware != "" {
						files = append(files, file(step.Firmware, tc.format))
					}
					json.NewEncoder(w).Encode(Object{"artifacts": files})
				default:
					t.Errorf("unexpected review path %s", r.URL.Path)
				}
			}), true, "test")
			row, err := client.reviewFlash(t.Context(), recipeBoard, step, &PlanReview{})
			if tc.problem != "" {
				if err == nil || !strings.Contains(err.Error(), tc.problem) || row != nil {
					t.Fatalf("missing rejection: %v %v", row, err)
				}
			} else if err != nil || row["target_storage"] != step.Storage || str(obj(row, "firmware"), "id") != step.Firmware {
				t.Fatalf("inconsistent preview: %v %v", row, err)
			}
		})
	}
}
