//go:build decklab_registry_slice

package stationvisual

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationagent"
	"decklab/mcp-gateway/internal/stationapi"
	"decklab/mcp-gateway/internal/stationcases"
)

const sequenceBoot = "00000000-0000-0000-0000-000000000000"

// Keep the board's login state across independent worker lifetimes. Closing
// the RDP connection must not implicitly lock or destroy a login session.
type testDesktop struct {
	*simulation
	desktop, fault string
	locks, logouts int
	reject         bool
}

func (b *testDesktop) bind(ctx context.Context) (*Backend, error) {
	f, _ := b.simulation.bind(ctx)
	f.Request = b.request
	return f, nil
}

func (b *testDesktop) request(ctx context.Context, path string, data Object, post bool) (Object, error) {
	if path == "/api/desktop/reserved-input" && data["action"] == "secret" && b.reject {
		if data["text"] == b.secret {
			return nil, problem(409, "expected wrong password")
		}
		data = maps.Clone(data)
		data["text"] = b.secret
	}
	out, e := b.simulation.request(ctx, path, data, post)
	if e != nil {
		return nil, e
	}
	if s := obj(out, "session"); s != nil {
		s["connection_id"], s["provider"], s["transport"], s["boot_id"], s["auto_usb"] = "current", "rdp", "usb", sequenceBoot, true
	}
	if path == "/api/desktop/reserved-open" {
		b.inputs = 0
	}
	if path == "/api/desktop/reserved-input" && b.inputs == 3 && !b.reject {
		b.desktop = "no"
	}
	if path != "/api/task-start" {
		return out, nil
	}
	cmd := str(data, "command")
	task := obj(out, "task")
	receipt := obj(obj(task, "result"), "adb_receipt")
	switch {
	case strings.Contains(cmd, stationcases.ReadCaseEnvironment):
		receipt["stdout"] = "debian\ngnome\nSpacemit K3\npresent\n"
	case strings.Contains(cmd, "ListCachedUsers"):
		const greeter = "Id=g1\nClass=greeter\nName=greeter\nUser=120\nType=wayland\nActive=yes\nRemote=yes\nLockedHint=no\n"
		s := sequenceBoot + "\n1001\n" + `{"data":[["/org/freedesktop/Accounts/User1001"]]}` + "\n"
		if b.desktop != "no" {
			s += greeter + "\n"
		}
		if b.desktop != "" {
			s += "Id=g2\nClass=user\nUser=1001\nName=demo\nLockedHint=" + b.desktop + "\nType=wayland\nActive=yes\nRemote=yes\n"
		}
		if b.logouts > 0 && b.fault != "reused" {
			s = strings.Replace(s, "Id=g2", "Id=g3", 1)
		}
		if b.locks > 0 {
			switch b.fault {
			case "changed-boot":
				s = "1" + s[1:]
			case "changed-id":
				s = strings.Replace(s, "Id=g2", "Id=g3", 1)
			case "changed-uid":
				s = strings.ReplaceAll(s, "1001", "1002")
			case "local":
				s = strings.ReplaceAll(s, "Remote=yes", "Remote=no")
			case "missing":
				s = strings.ReplaceAll(s, "Type=wayland\n", "")
			}
		}
		receipt["stdout"] = s
	case strings.Contains(cmd, "--after-cursor"):
		receipt["stdout"] = `{"__CURSOR":"c2","MESSAGE":"pam_unix(gdm-password:auth): authentication failure user=demo"}`
	case strings.Contains(cmd, "SYSLOG_IDENTIFIER"):
		receipt["stdout"] = `{"__CURSOR":"c1"}`
	case strings.Contains(cmd, "loginctl lock-session") || strings.Contains(cmd, "gnome-session-quit"):
		if b.desktop != "no" || !strings.Contains(cmd, sequenceBoot) || !strings.Contains(cmd, "g2") || !strings.Contains(cmd, "1001") ||
			!strings.Contains(cmd, "-p Remote") || strings.Contains(cmd, "--force") {
			return nil, problem(409, "identity not pinned")
		}
		if strings.Contains(cmd, "loginctl lock-session") {
			b.locks++
			b.desktop = "yes"
			if b.fault == "unknown" {
				task["outcome"] = "unknown"
			}
		} else {
			if !strings.Contains(cmd, "--no-prompt") || !strings.Contains(cmd, "runuser") {
				return nil, problem(409, "unsafe logout")
			}
			b.logouts++
			b.desktop = ""
		}
	}
	return out, nil
}

func captureLocalCheck(ctx context.Context, d *stationagent.DesktopTurn, chats *stationagent.Chats, turn string, typeText bool) error {
	capture := func() (Object, error) {
		m, e := d.Capture(ctx)
		if e != nil {
			return nil, e
		}
		frame := obj(m, "frame")
		if ok, e := chats.SaveFrame(ctx, turn, frame, str(m, "image")); !ok || e != nil {
			return nil, fmt.Errorf("frame not saved: %v", e)
		}
		return frame, chats.Event(ctx, turn, Object{"tool": "capture_desktop", "phase": "tool-end", "step": frame["id"], "replay_frame": frame["id"], "frame": frame, "ok": true})
	}
	frame, e := capture()
	if e != nil || !typeText {
		return e
	}
	input, e := d.Input(ctx, "type_desktop_text", Object{"frame_id": frame["id"], "text": "Example"})
	if e != nil {
		return e
	}
	input["tool"], input["phase"], input["step"], input["ok"] = "type_desktop_text", "tool-end", input["request_id"], true
	d.Events = []Object{input}
	if e = chats.Event(ctx, turn, input); e != nil {
		return e
	}
	_, e = capture()
	return e
}

func TestPlanSessionHandoff(t *testing.T) {
	for _, tc := range []struct {
		name, steps, want string
		locks, logouts    int
	}{
		{"sign-in-desktop", "LDDD", "completed", 3, 0},
		{"local-desktop", "ABC", "completed", 2, 0},
		{"team-local-team", "DAD", "completed", 2, 0},
		{"old-local", "AB", "blocked", 0, 0},
		{"missing-input", "ACB", "failed", 1, 0},
		{"reject-login", "RL", "completed", 0, 0},
		{"fresh-login", "DL", "completed", 0, 1},
		{"reused", "DL", "failed", 0, 1},
		{"existing", "DD", "failed", 0, 0},
		{"denied", "DD", "blocked", 0, 0},
		{"old-worker", "DD", "blocked", 0, 0},
		{"changed-boot", "DD", "interrupted", 1, 0},
		{"changed-id", "DD", "interrupted", 1, 0},
		{"changed-uid", "DD", "interrupted", 1, 0},
		{"local", "DD", "interrupted", 1, 0},
		{"missing", "DD", "interrupted", 1, 0},
		{"unknown", "DD", "interrupted", 1, 0},
		{"lost-reply", "DD", "completed", 1, 0},
		{"disagree", "DD", "interrupted", 1, 0},
		{"cancel", "DD", "cancelled", 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			signin := Object{"id": "GUI-01", "session": "login", "desktop": "interact", "title": "登录", "steps": "登录", "assertion": "桌面就绪", "login_action": "sign-in"}
			reject := Object{"id": "GUI-02", "session": "login", "desktop": "interact", "title": "拒绝", "steps": "校验拒绝", "assertion": "未登录", "login_action": "reject-password"}
			local := []Object{
				{"id": "DESK-A", "title": "检查桌面", "session": "desktop", "desktop": "observe", "steps": "查看桌面", "assertion": "桌面可见"},
				{"id": "DESK-B", "title": "打开编辑器", "session": "desktop", "desktop": "interact", "steps": "查看编辑器", "assertion": "编辑器可见"},
				{"id": "DESK-C", "title": "输入样例", "session": "desktop", "desktop": "interact", "steps": "输入公开样例", "assertion": "可以看到样例", "required_inputs": []any{"type_desktop_text"}},
			}
			s := fixture(t, append([]Object{signin, reject}, local...)...)
			b := &testDesktop{simulation: simulate(t), fault: tc.name}
			if tc.name == "existing" {
				b.desktop = "yes"
			}
			account, err := s.Account("example-board", true, Object{"action": "save", "username": "demo", "password": b.secret, "allow_mcp": true})
			if err != nil {
				t.Fatal(err)
			}
			cat, err := s.Catalogue()
			if err != nil {
				t.Fatal(err)
			}
			cat["session_handoff_supported"], cat["desktop_usb_supported"] = tc.name != "old-worker", true
			cat["local_login_sequence_supported"] = tc.name != "old-local"
			plan := stationapi.CasePlan{Name: "桌面自测"}
			cases := map[string]Object{}
			for i, kind := range tc.steps {
				if kind >= 'A' && kind <= 'C' {
					plan.Steps = append(plan.Steps, stationapi.CaseStep{Kind: "visual", CaseID: str(local[kind-'A'], "id"), Stage: "login-desktop", Catalog: str(cat, "revision"), DesktopTransport: "usb"})
					continue
				}
				id := i + 1
				code := fmt.Sprintf("DEMO_%d", id)
				pre, cmd, expect, stage := "已登录", "观察桌面", "桌面可见", "team-login-desktop"
				if kind != 'D' {
					profile := signin
					if kind == 'R' {
						profile = reject
					}
					pre, cmd, expect, stage = "DeckLab "+str(profile, "id")+" · 登录", str(profile, "steps"), str(profile, "assertion"), "team-login"
				}
				steps := []Object{{"command": cmd, "expected": expect}}
				hash := stationcases.VisualDigest(code, cmd, pre, steps)
				cases[strconv.Itoa(id)] = Object{"ok": true, "configured": true, "mapped": true, "case": Object{"id": id, "code": code, "name": cmd, "prerequisite": pre, "steps": steps,
					"execution_mode": "ai_visual", "personal": true, "target": "desktop", "review_status": 2, "reviewed": true, "automated": true,
					"runnable": true, "desktop_access": "allowed", "desktop_usb_available": true, "visual_sha256": hash}}
				plan.Steps = append(plan.Steps, stationapi.CaseStep{Kind: "visual", CaseID: fmt.Sprintf("TX-%d", id), CaseCode: code, Stage: stage, VisualSHA: hash, Catalog: str(cat, "revision"), DesktopTransport: "usb"})
			}
			board := stationapi.Attachment{Key: "demo", Serial: "example-board", Connection: "current"}
			var runs []Object
			reads, posts := 0, 0
			client := stationapi.PlanSession(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				send := func(v Object) {
					if e := json.NewEncoder(w).Encode(v); e != nil {
						t.Error(e)
					}
				}
				switch r.URL.Path {
				case "/api/devices":
					d := testBoard()
					d["alive"] = true
					send(Object{"devices": []Object{d}})
				case "/api/input-owner":
					send(Object{"ok": true, "input_owner": nil})
				case "/api/visual-case-catalog":
					send(cat)
				case "/api/visual-login-account":
					send(Object{"revision": account["revision"], "can_start_login": tc.name != "denied"})
				case "/api/team-test-cases":
					send(cases[r.URL.Query().Get("id")])
				case "/api/visual-case-run":
					if r.Method == "GET" {
						reads++
						run, e := s.Status(r.URL.Query().Get("run_id"), b.actor, "example-board")
						if e != nil {
							t.Fatal(e)
						}
						send(run)
						return
					}
					posts++
					link, ok := stationcases.PlanLogin(r.Context())
					if !ok || link.Step != posts || posts > 1 && link.Previous != runs[posts-2]["run_id"] {
						t.Fatal("missing trusted context")
					}
					b.reject = tc.steps[posts-1] == 'R'
					var req Object
					if e := json.NewDecoder(r.Body).Decode(&req); e != nil || has(req, "session_handoff") {
						t.Fatal("invalid public request")
					}
					caller := Caller{Principal: b.actor, CaseMaintainer: true, Sequence: &link}
					load := func(id int64) (Object, error) { return cases[fmt.Sprint(id)], nil }
					model := func(context.Context) (*Model, error) {
						return &Model{Name: "test", Run: func(ctx context.Context, _, _ string, d *stationagent.DesktopTurn, chats *stationagent.Chats, turn string) (Object, error) {
							if e := captureLocalCheck(ctx, d, chats, turn, req["case_id"] == local[2]["id"] && tc.name != "missing-input"); e != nil {
								return nil, e
							}
							return Object{"verdict": "PASS", "answer": "已核实桌面"}, nil
						}}, nil
					}
					if _, e := s.StartWithTeam(req, caller, testBoard(), b.bind, model, load); e != nil {
						t.Fatal(e)
					}
					run := completion(t, s, str(req, "run_id"))
					runs = append(runs, run)
					if again, e := s.StartWithTeam(req, caller, testBoard(), nil, nil, load); e != nil || again["state"] != run["state"] {
						t.Fatal("duplicate dispatched")
					}
					if _, e := s.StartWithTeam(req, Caller{Principal: b.actor, CaseMaintainer: true}, testBoard(), nil, nil, load); e == nil {
						t.Fatal("unlinked duplicate accepted")
					}
					if tc.name == "lost-reply" && posts == 1 {
						w.WriteHeader(503)
						send(Object{})
						return
					}
					if tc.name == "disagree" {
						run["session_handoff_confirmed"] = false
					}
					send(run)
				default:
					t.Errorf("unexpected %s", r.URL.Path)
					w.WriteHeader(404)
				}
			}), true, "test")
			review, e := client.ReviewPlan(t.Context(), board, plan)
			if tc.want == "blocked" {
				if e == nil || posts != 0 {
					t.Fatal("unsafe preview")
				}
				return
			}
			if e != nil {
				t.Fatal(e)
			}
			var final Object
			client.ExecutePlan(board, strings.Repeat("a", 24), plan, review, func(v Object) (bool, error) {
				final = v
				return tc.name != "cancel" || posts == 0, nil
			})
			if final["state"] != tc.want || b.locks != tc.locks || b.logouts != tc.logouts || posts != len(runs) {
				t.Errorf("state %v %v posts %d locks %d logout %d", final["state"], final["message"], posts, b.locks, b.logouts)
				for _, r := range runs {
					t.Log(r["error"], r["team_verdict"], r["session_handoff"], r["session_handoff_confirmed"])
				}
				t.FailNow()
			}
			if tc.name == "existing" && b.opens != 0 || tc.name == "unknown" && b.released || tc.name == "lost-reply" && reads != 1 {
				t.Fatal("unsafe lifecycle")
			}
			if tc.name == "missing-input" {
				if posts != 2 || len(runs) != 2 || rows(runs[1]["results"])[1]["verdict"] != "INCONCLUSIVE" || runs[1]["session_handoff_confirmed"] != false || runs[1]["desktop_cleanup_confirmed"] != true || runs[1]["lease_released"] != true {
					t.Fatal("unverified input must stop the plan without handoff")
				}
			}
			if tc.want != "completed" {
				return
			}
			if len(runs) != len(tc.steps) {
				t.Fatal("missing run")
			}
			report := rows(final["report"])
			for i, r := range runs {
				h := str(review.Items[i], "session_handoff")
				if r["stage"] == "login-desktop" {
					if !passedLoginStep(r) || review.Items[i]["case_id"] != r["case_id"] || report[i]["case_id"] != r["case_id"] ||
						obj(r, "desktop_connection")["transport"] != "usb" || report[i]["login_session"] != "g2" {
						t.Fatal("missing local evidence", i)
					}
					if r["case_id"] == local[2]["id"] {
						store, e := stationagent.OpenChats(t.Context(), s.base)
						if e != nil {
							t.Fatal(e)
						}
						defer store.Close()
						replay, _, e := s.Replay(t.Context(), store, "example-board", Object{"run_id": r["run_id"], "case_id": r["case_id"]})
						events := rows(replay["steps"])
						if e != nil || len(events) != 3 || events[1]["tool"] != "type_desktop_text" || events[1]["outcome"] != "acknowledged" || events[1]["ok"] != true || events[1]["text"] != nil || str(events[1], "id") == "" {
							t.Fatal("missing archived input receipt", e)
						}
					}
				}
				if !passedLoginStep(r) || has(r, "handoff_uid") || r["desktop_cleanup_confirmed"] != true || r["lease_released"] != true || integer(r["plan_step"]) != i+1 ||
					str(r, "session_handoff") != h || h != "" && (r["session_handoff_confirmed"] != true || report[i]["session_handoff_confirmed"] != true) {
					t.Fatal("inconsistent handoff", i)
				}
				login := obj(r, "login")
				wantSession := "g2"
				if i > 0 && runs[i-1]["session_handoff"] == "logout" {
					wantSession = "g3"
				}
				if tc.steps[i] == 'R' {
					if h != "verify-empty" || has(login, "desktop_handoff") {
						t.Fatal("wrong password created a session")
					}
				} else if obj(login, "desktop_handoff")["session"] != wantSession || (login["resumed"] == true) != (i > 0 && (tc.steps[i] == 'D' || r["stage"] == "login-desktop") && tc.steps[i-1] != 'R') {
					t.Fatal("wrong session", i)
				}
			}
		})
	}
}

func TestPlanSessionHandoffScope(t *testing.T) {
	s := fixture(t)
	for _, k := range []string{"session_handoff", "session_handoff_confirmed", "previous_run_id", "plan_step", "plan_task_id", "handoff_uid"} {
		if _, _, e := s.beginWithTeam(Object{k: "forged"}, Caller{Principal: "web"}, testBoard(), nil); e == nil || !strings.Contains(e.Error(), "计划执行器") {
			t.Fatal("public link field", k, e)
		}
	}
	run := uid()
	board := identity(testBoard())
	link := stationcases.LoginSequence{Plan: strings.Repeat("a", 24), Previous: run, Step: 2}
	caller := Caller{Principal: "web", Sequence: &link}
	prev := Object{"run_id": run, "board": board, "principal": "web", "stage": "team-login",
		"plan_task_id": link.Plan, "plan_step": 1, "account_binding": digest([]byte(run + "rev")), "team_verdict": "PASS",
		"session_handoff": "lock", "session_handoff_confirmed": true, "desktop_cleanup_confirmed": true, "lease_released": true,
		"state": "completed", "handoff_uid": "1001", "login": Object{"executor": "GNOME", "desktop_cleanup_confirmed": true, "boot_id": sequenceBoot,
			"desktop_handoff": Object{"boot_id": sequenceBoot, "session": "g2"}}}
	if e := s.write(prev); e != nil {
		t.Fatal(e)
	}
	if o, e := s.loginOrigin(caller, board, "team-login-desktop", "rev", "sign-in"); e != nil || o.session != "g2" {
		t.Fatal("valid receipt", e)
	}
	if _, e := s.loginOrigin(caller, board, "team-login-desktop", "new", "sign-in"); e == nil {
		t.Fatal("account change")
	}
	for key, bad := range (Object{"principal": "other", "plan_task_id": strings.Repeat("b", 24), "plan_step": 2, "board": Object{"connection_id": "new"},
		"lease_released": false, "desktop_cleanup_confirmed": false, "session_handoff_confirmed": false, "team_verdict": "FAIL", "state": "interrupted", "session_handoff": "logout"}) {
		c := maps.Clone(prev)
		c[key] = bad
		if e := s.write(c); e != nil {
			t.Fatal(e)
		}
		if _, e := s.loginOrigin(caller, board, "team-login-desktop", "rev", "sign-in"); e == nil {
			t.Fatal("accepted unrelated receipt", key)
		}
	}
}

func TestVolumeDefinitionScope(t *testing.T) {
	profile := Object{"id": "GUI-16", "session": "desktop", "desktop": "interact", "steps": "drag twice", "assertion": "exact", "required_inputs": []any{"drag_desktop", "drag_desktop"}}
	d := Object{"prerequisite": "DeckLab GUI-16 · Desktop", "steps": []Object{{"command": "drag twice", "expected": "exact"}},
		"visual_sha256": "1c2ce0f8624a637bd1d3a07479f40ab5d17ce5b97f7ffcfbd496385559fcba7b"}
	for _, mode := range []string{"exact", "other", "desktop", "custom", "altered", "once"} {
		c, p, stage := maps.Clone(d), maps.Clone(profile), "team-login-desktop"
		switch mode {
		case "other":
			c["visual_sha256"] = strings.Repeat("a", 64)
		case "desktop":
			stage = "team-desktop"
		case "custom":
			p["custom"] = true
		case "altered":
			p["steps"] = "other"
		case "once":
			p["required_inputs"] = []any{"drag_desktop"}
		}
		step := Object{}
		err := bindTeamEnvironment(stage, c, []Object{step}, []Object{p}, false)
		if (err != nil) != (mode == "custom" || mode == "altered" || mode == "once") || (step["volume_comparison"] == true) != (mode == "exact") {
			t.Fatal(mode, err)
		}
	}
}
