//go:build decklab_registry_slice

package stationvisual

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationagent"
	"decklab/mcp-gateway/internal/stationapi"
	"decklab/mcp-gateway/internal/stationcases"
)

const sequenceBoot = setupBoot

// Keep the board's login state across independent worker lifetimes. Closing
// the RDP connection must not implicitly lock or destroy a login session.
type testDesktop struct {
	*simulation
	desktop, fault                string
	dialog                        bool
	focusChecks                   int
	action                        byte
	generation                    int
	locks, logouts                int
	readiness                     int
	pendingExit, closing          bool
	closeCalls, checkedAfterClose int
	reject                        bool
}

func (b *testDesktop) acceptLogout() {
	if strings.HasPrefix(b.fault, "initial-close-") {
		b.pendingExit = true
		return
	}
	b.generation++
	b.desktop = ""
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
	if path == "/api/desktop/reserved-close" {
		b.closeCalls++
		if b.pendingExit {
			b.pendingExit, b.closing = false, true
			if b.fault == "initial-close-lost" {
				return nil, problem(503, "close result unknown")
			}
			if b.fault != "initial-close-delayed" && b.fault != "initial-close-replaced" {
				b.desktop = ""
				b.generation++
			}
		}
	}
	out, e := b.simulation.request(ctx, path, data, post)
	if e != nil {
		return nil, e
	}
	if s := obj(out, "session"); s != nil {
		s["connection_id"], s["provider"], s["transport"], s["boot_id"], s["auto_usb"] = "current", "rdp", "usb", sequenceBoot, true
	}
	if path == "/api/desktop/reserved-open" {
		b.dialog = false
		b.inputs = 0
	}
	if path == "/api/desktop/reserved-input" && !b.reject {
		switch {
		case b.inputs == 3, b.action == 'U' && b.inputs == 7:
			b.desktop = "no"
		case b.action == 'U' && b.inputs == 4:
			b.desktop = "yes"
		case b.action == 'O' && b.inputs == 5:
			b.acceptLogout()
		}
	}
	if path == "/api/desktop/reserved-frame" && b.dialog {
		// Reproduce overview animation and a late focus transition. A
		// fresh frame and even a new countdown alone cannot confirm either.
		var buf bytes.Buffer
		image := logoutPicture(b.inputs == 3 || b.focusChecks < 3, b.focusChecks >= 1)
		if b.inputs == 4 {
			for x := 96; x < 115; x++ {
				image.SetGray(x, 54, color.Gray{Y: 200})
			}
		}
		_ = png.Encode(&buf, image)
		out["png_base64"] = base64.StdEncoding.EncodeToString(buf.Bytes())
	}
	if path != "/api/task-start" {
		return out, nil
	}
	cmd := str(data, "command")
	task := obj(out, "task")
	receipt := obj(obj(task, "result"), "adb_receipt")
	switch {
	case strings.Contains(cmd, testImageState):
		receipt["stdout"] = setupBoot + "\nb false\n"
	case strings.Contains(cmd, stationcases.ReadCaseEnvironment):
		receipt["stdout"] = "debian\ngnome\nSpacemit K3\npresent\n"
	case strings.Contains(cmd, "ListCachedUsers"):
		if b.pendingExit {
			// The USB handover is part of this session until the RDP link closes.
			// Fail immediately rather than leaving a broken test polling for 30 s.
			return nil, problem(409, "handover still attached")
		}
		if b.closing {
			b.closing = false
			b.checkedAfterClose++
			if b.fault == "initial-close-read-failed" {
				receipt["exit_code"] = 1
			}
		}
		const greeter = "Id=g1\nClass=greeter\nName=greeter\nUser=120\nType=wayland\nActive=yes\nRemote=yes\nLockedHint=no\n"
		s := sequenceBoot + "\n1001\n" + `{"data":[["/org/freedesktop/Accounts/User1001"]]}` + "\n"
		if b.desktop != "no" {
			s += greeter + "\n"
		}
		if b.desktop != "" {
			s += "Id=g2\nClass=user\nUser=1001\nName=demo\nLockedHint=" + b.desktop + "\nType=wayland\nActive=yes\nRemote=yes\n"
		}
		if b.generation > 0 && b.fault != "reused" {
			s = strings.Replace(s, "Id=g2", fmt.Sprintf("Id=g%d", b.generation+2), 1)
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
		if b.checkedAfterClose > 0 {
			switch b.fault {
			case "initial-close-delayed":
				// Still visible on the first independent poll after closing.
				b.desktop = ""
			case "initial-close-replaced":
				s = strings.ReplaceAll(s, "Remote=yes", "Remote=no")
			}
		}
		if b.secret == TestUser {
			s = strings.ReplaceAll(s, "Name=demo", "Name="+TestUser)
		}
		receipt["stdout"] = s
	case strings.Contains(cmd, "--after-cursor"):
		username := "demo"
		if b.secret == TestUser {
			username = TestUser
		}
		receipt["stdout"] = fmt.Sprintf(`{"__CURSOR":"c2","MESSAGE":"pam_unix(gdm-password:auth): authentication failure user=%s"}`, username)
	case strings.Contains(cmd, "SYSLOG_IDENTIFIER"):
		receipt["stdout"] = `{"__CURSOR":"c1"}`
	case strings.Contains(cmd, "IsInhibited"):
		if !strings.HasPrefix(b.fault, "initial-") || !strings.Contains(cmd, "--auto-start=no") || !strings.Contains(cmd, sequenceBoot) || !strings.Contains(cmd, "EnableAnimations") || b.desktop != "no" {
			return nil, problem(409, "unexpected readiness probe")
		}
		b.readiness++
		switch b.fault {
		case "initial-starting":
			if b.readiness == 1 {
				receipt["stdout"] = ""
			}
		case "initial-inhibited":
			receipt["stdout"] = "inhibited"
		case "initial-malformed":
			receipt["stdout"] = "b true\nb false"
		case "initial-relocked":
			b.desktop = "yes"
		case "initial-probe-error":
			receipt["exit_code"] = 1
		}
	case b.action == 'O' && strings.Contains(cmd, "gnome-session-quit") && !strings.Contains(cmd, "--no-prompt"):
		// The interactive case confirms its own logout with Tab and Return.
		b.dialog = true
	case strings.Contains(cmd, "Atspi") && b.dialog:
		b.focusChecks++
		if b.fault == "initial-focus-error" && b.inputs == 4 {
			receipt["exit_code"] = 1
		} else if b.inputs == 3 {
			receipt["stdout"] = cancelFocused
		} else {
			receipt["stdout"] = logoutFocused
		}
	case strings.Contains(cmd, "loginctl lock-session") || strings.Contains(cmd, "gnome-session-quit"):
		if b.desktop != "no" || !strings.Contains(cmd, sequenceBoot) || !strings.Contains(cmd, fmt.Sprintf("g%d", b.generation+2)) || !strings.Contains(cmd, "1001") ||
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
			b.acceptLogout()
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

const (
	cancelFocused = "1 42 63 60 20\n0 110 63 60 20\n"
	logoutFocused = "0 42 63 60 20\n1 110 63 60 20\n"
)

func logoutPicture(cancel, visible bool) *image.Gray {
	pic := image.NewGray(image.Rect(0, 0, 212, 118))
	for i := range pic.Pix {
		pic.Pix[i] = 66
	}
	if visible {
		left := 110
		if cancel {
			left = 42
		}
		for x := left; x < left+60; x++ {
			for _, y := range []int{63, 64, 81, 82} {
				pic.SetGray(x, y, color.Gray{Y: 174})
			}
		}
	}
	return pic
}

func TestPlanSessionHandoff(t *testing.T) {
	for _, tc := range []struct {
		name, steps, want string
		locks, logouts    int
	}{
		{"initial-login", "L", "completed", 0, 1},
		{"initial-login-suite", "RLUO", "completed", 0, 3},
		{"initial-focus-error", "O", "failed", 0, 0},
		{"initial-close-login", "RLUO", "completed", 0, 3},
		{"initial-close-desktop", "DD", "completed", 1, 1},
		{"initial-close-lost", "L", "interrupted", 0, 1},
		{"initial-close-delayed", "L", "completed", 0, 1},
		{"initial-close-replaced", "L", "interrupted", 0, 1},
		{"initial-close-read-failed", "L", "interrupted", 0, 1},
		{"initial-desktop-suite", strings.Repeat("D", 14), "completed", 13, 1},
		{"initial-auto-desktop", strings.Repeat("D", 14), "completed", 13, 1},
		{"initial-auto-single", "D", "completed", 0, 1},
		{"initial-auto-login", "RLUO", "completed", 0, 3},
		{"initial-auto-fail", "DD", "failed", 0, 1},
		{"initial-auto-inconclusive", "D", "failed", 0, 1},
		{"initial-auto-uncertain-input", "D", "interrupted", 0, 0},
		{"initial-auto-legacy", "D", "blocked", 0, 0},
		{"initial-auto-old-catalogue", "D", "blocked", 0, 0},
		{"initial-auto-unconfirmed", "DD", "interrupted", 1, 1},
		{"initial-starting", "D", "completed", 0, 1},
		{"initial-inhibited", "L", "failed", 0, 0},
		{"initial-malformed", "L", "failed", 0, 0},
		{"initial-relocked", "D", "failed", 0, 0},
		{"initial-probe-error", "D", "failed", 0, 0},
		{"initial-desktop", "DDD", "completed", 2, 1},
		{"initial-locked", "D", "failed", 0, 0},
		{"initial-active", "D", "failed", 0, 0},
		{"initial-old", "D", "blocked", 0, 0},
		{"initial-missing", "D", "blocked", 0, 0},
		{"initial-return", "D", "interrupted", 0, 1},
		{"initial-reply", "D", "completed", 0, 1},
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
			unlock := Object{"id": "GUI-03", "session": "login", "desktop": "interact", "title": "解锁", "steps": "锁屏再解锁", "assertion": "恢复桌面", "login_action": "lock-unlock"}
			relogin := Object{"id": "GUI-04", "session": "login", "desktop": "interact", "title": "重新登录", "steps": "注销再登录", "assertion": "新桌面", "login_action": "logout-login"}
			s := fixture(t, append([]Object{signin, reject, unlock, relogin}, local...)...)
			b := &testDesktop{simulation: simulate(t), fault: tc.name}
			if tc.name == "existing" || tc.name == "initial-locked" {
				b.desktop = "yes"
			}
			if tc.name == "initial-active" {
				b.desktop = "no"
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
					switch kind {
					case 'R':
						profile = reject
					case 'U':
						profile = unlock
					case 'O':
						profile = relogin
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
			var firstID, autoID string
			if strings.HasPrefix(tc.name, "initial-") {
				cat["initial_user_supported"] = tc.name != "initial-old"
				firstID = uid()
				f := simulate(t)
				account = TestAccount("example-board")
				f.secret, b.secret = TestUser, TestUser
				runInitialFixture(t, s, f, Object{"run_id": firstID, "stage": "initial-user",
					"connection_id": "current", "revision": cat["revision"], "login_account_revision": account["revision"],
					"desktop_transport": "usb", "boot_id": setupBoot}, "")
				if strings.HasPrefix(tc.name, "initial-auto-") {
					autoID, firstID = firstID, ""
					if tc.name != "initial-auto-old-catalogue" {
						cat["test_user"] = TestUser
					}
				} else {
					for i := range plan.Steps {
						plan.Steps[i].InitialUserRunID = firstID
					}
				}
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
					out := Object{"revision": account["revision"], "can_start_login": tc.name != "denied"}
					if autoID != "" && tc.name != "initial-auto-legacy" {
						out["source"], out["username"], out["password_saved"] = "titanx", TestUser, true
					}
					if firstID != "" {
						if r.URL.Query().Get("initial_user_run_id") != firstID {
							t.Fatal("missing origin")
						}
						if tc.name != "initial-missing" {
							out["initial_user_run_id"] = firstID
							out["initial_user_boot_id"] = setupBoot
						}
					}
					send(out)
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
					if !ok || link.InitialUserRunID != firstID || link.Step != posts || posts > 1 && link.Previous != runs[posts-2]["run_id"] {
						t.Fatal("missing trusted context")
					}
					b.proof = Object{"id": uid(), "generation": posts + 1, "token": uid()}
					b.action = tc.steps[posts-1]
					b.reject = b.action == 'R'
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
							switch tc.name {
							case "initial-auto-fail":
								return Object{"verdict": "FAIL", "answer": "模拟断言失败"}, nil
							case "initial-auto-inconclusive":
								return Object{"verdict": "INCONCLUSIVE", "answer": "模拟证据不足"}, nil
							case "initial-auto-uncertain-input":
								d.InputUnconfirmed = true
								return Object{"verdict": "INCONCLUSIVE", "answer": "模拟输入回执丢失"}, nil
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
					if (tc.name == "lost-reply" || tc.name == "initial-reply") && posts == 1 {
						w.WriteHeader(503)
						send(Object{})
						return
					}
					if tc.name == "initial-return" {
						obj(run, "released_lease")["generation"] = posts
					}
					if tc.name == "initial-auto-unconfirmed" {
						delete(run, "initial_user_desktop_exit")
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
			if (tc.name == "existing" || tc.name == "initial-active" || tc.name == "initial-locked") && b.opens != 0 || tc.name == "unknown" && b.released || (tc.name == "lost-reply" || tc.name == "initial-reply") && reads != 1 {
				t.Fatal("unsafe lifecycle")
			}
			if tc.name == "initial-focus-error" && (b.inputs != 4 || b.opens != 1 || b.focusChecks != 3) {
				t.Fatal("an unconfirmed dialog must stop before Return", b.inputs, b.focusChecks)
			}
			if tc.name == "initial-login-suite" && b.focusChecks != 4 {
				t.Fatal("used animation or timer as a focus change", b.focusChecks)
			}
			if strings.HasPrefix(tc.name, "initial-close-") {
				expected := tc.logouts
				if tc.name == "initial-close-login" {
					expected++ // Interactive logout before a second login.
				}
				if tc.name == "initial-close-lost" {
					expected = 0
				}
				if b.closeCalls != b.opens || b.checkedAfterClose != expected {
					t.Fatal("unexpected close/verification count", b.opens, b.closeCalls, b.checkedAfterClose)
				}
				if tc.want == "interrupted" && (len(runs) != 1 || runs[0]["lease_released"] == true ||
					runs[0]["desktop_cleanup_confirmed"] != (tc.name != "initial-close-lost") ||
					stationcases.VerifiedInitialExit(obj(runs[0], "initial_user_desktop_exit"))) {
					t.Fatal("an uncertain close or empty check must not permit continuation")
				}
			}
			if tc.name == "initial-starting" && b.readiness != 2 || firstID == "" && autoID == "" && b.readiness != 0 {
				t.Fatal("unexpected number of readiness checks", b.readiness)
			}
			if b.readiness != 0 && b.logouts == 0 {
				if len(runs) != 1 || stationcases.VerifiedInitialExit(obj(runs[0], "initial_user_desktop_exit")) {
					t.Fatal("cannot confirm logout without a safe handoff")
				}
			}
			if tc.name == "initial-auto-fail" || tc.name == "initial-auto-inconclusive" {
				want := strings.ToUpper(strings.TrimPrefix(tc.name, "initial-auto-"))
				if posts != 1 || runs[0]["team_verdict"] != want || runs[0]["session_handoff_confirmed"] == true ||
					!stationcases.VerifiedInitialExit(obj(runs[0], "initial_user_desktop_exit")) || runs[0]["lease_released"] != true {
					t.Fatal("failure must end the disposable session and preserve the original verdict")
				}
			}
			if tc.name == "initial-auto-uncertain-input" && (posts != 1 || runs[0]["lease_released"] == true ||
				stationcases.VerifiedInitialExit(obj(runs[0], "initial_user_desktop_exit"))) {
				t.Fatal("unknown input cannot trigger a logout or release")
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
			generation := 2
			for i, r := range runs {
				saved, err := client.Visual(t.Context(), "get_visual_case_run", Object{"run_id": r["run_id"]})
				if err != nil || saved["run_id"] != r["run_id"] || saved["plan_task_id"] != r["plan_task_id"] ||
					integer(saved["plan_step"]) != i+1 || str(saved, "initial_user_run_id") != firstID ||
					integer(obj(saved, "lease")["generation"]) != i+2 ||
					(firstID != "" || autoID != "") && !stationcases.MatchingVisualRelease("example-board", obj(saved, "lease"), obj(saved, "released_lease")) ||
					str(obj(saved, "test_setup"), "run_id") != autoID ||
					i > 0 && obj(saved, "lease")["id"] == obj(runs[i-1], "lease")["id"] ||
					has(saved, "previous_run_id") != (i > 0) || i > 0 && saved["previous_run_id"] != runs[i-1]["run_id"] ||
					has(saved, "initial_user_desktop_exit") != ((firstID != "" || autoID != "") && i == len(runs)-1) ||
					!maps.Equal(obj(saved, "initial_user_desktop_exit"), obj(r, "initial_user_desktop_exit")) {
					t.Fatal("incomplete archived handoff", i, err)
				}
				h := str(review.Items[i], "session_handoff")
				for _, part := range []Object{r, review.Items[i], report[i]} {
					if str(part, "initial_user_run_id") != firstID || has(part, "initial_user_run_id") != (firstID != "") {
						t.Fatal("incorrect initial user binding")
					}
				}
				wantExit := (firstID != "" || autoID != "") && i == len(runs)-1
				if has(r, "initial_user_desktop_exit") != wantExit || wantExit != stationcases.VerifiedInitialExit(obj(r, "initial_user_desktop_exit")) {
					t.Fatal("wrong terminal cleanup")
				}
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
				if i > 0 && runs[i-1]["session_handoff"] == "logout" {
					generation++
				}
				if tc.steps[i] == 'O' {
					generation++
				}
				wantSession := fmt.Sprintf("g%d", generation)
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
