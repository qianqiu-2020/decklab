//go:build decklab_registry_slice

package stationvisual

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationagent"
	"decklab/mcp-gateway/internal/stationcases"
)

func TestDebianTeamVisualReceipt(t *testing.T) {
	for _, tc := range []struct{ chip, model, modelName string }{
		{"K1", "spacemit k1-x MUSE-Pi-Pro board", "K1-MUSE-Pi-Pro"},
		{"K3", "SpacemiT K3 Pico-ITX", "K3-Pico-ITX"},
	} {
		t.Run(tc.chip, func(t *testing.T) {
			s := fixture(t, Object{"id": "GUI-01", "session": "setup", "desktop": "observe", "title": "首次设置", "steps": "查看屏幕", "assertion": "欢迎页可见"})
			req, detail := visualTeamFixture(t, s)
			board, item := testBoard(), obj(detail, "case")
			board["model"] = tc.model
			item["project"], item["projects_explicit"] = "Debian", true
			item["projects"] = []Object{{"code": "Debian", "board_models": []string{tc.modelName}}}
			item["prerequisite"] = "DeckLab GUI-01 · 首次设置"
			hash := stationcases.VisualDigest(str(item, "code"), str(item, "name"), str(item, "prerequisite"), rows(item["steps"]))
			item["visual_sha256"], req["stage"], req["visual_sha256"] = hash, "team-setup", hash
			caller := Caller{Principal: "web"}
			if err := checkVisualLink(caller, board, req, item, nil); err == nil {
				t.Fatal("missing personal device accepted")
			}
			item["device_code"] = "slot3"
			bind := func(context.Context) (*Backend, error) { return nil, problem(503, "校验离线回执") }
			load := func(context.Context) (*Model, error) { return &Model{Name: "test"}, nil }
			team := func(int64) (Object, error) { return detail, nil }
			if _, e := s.StartWithTeam(req, caller, board, bind, load, team); e != nil {
				t.Fatal(e)
			}
			run := completion(t, s, str(req, "run_id"))
			if run["state"] != "failed" || run["project"] != "Debian" || run["chip"] != tc.chip || run["device_code"] != "slot3" || run["visual_sha256"] != hash || has(run, "release_check") {
				t.Error("lost physical device or used a cross-project exception")
			}
		})
	}
}

func TestTeamSetupFailedOpen(t *testing.T) {
	for _, tc := range []struct {
		name             string
		closed, released bool
	}{
		{"closed", true, true},
		{"old-collector", false, false},
		{"other-session", false, false},
		{"open-lost", false, false},
		{"close-lost", false, false},
		{"release-lost", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := fixture(t, Object{"id": "GUI-01", "session": "setup", "desktop": "observe", "title": "首次设置", "steps": "查看屏幕", "assertion": "欢迎页可见"})
			req, detail := visualTeamFixture(t, s)
			item := obj(detail, "case")
			pre := "DeckLab GUI-01 · 首次设置"
			hash := stationcases.VisualDigest("DOC", str(item, "name"), pre, rows(item["steps"]))
			item["prerequisite"], item["visual_sha256"] = pre, hash
			req["stage"], req["visual_sha256"] = "team-setup", hash
			f := simulate(t)
			want := "远程桌面连接失败"
			if tc.name == "open-lost" {
				want = "工位请求结果未确认"
			}
			calls := map[string]int{}
			bind := func(ctx context.Context) (*Backend, error) {
				b, _ := f.bind(ctx)
				b.Request = func(ctx context.Context, path string, data Object, post bool) (Object, error) {
					calls[path]++
					out, e := f.request(ctx, path, data, post)
					if e != nil {
						return nil, e
					}
					switch path {
					case "/api/desktop/reserved-open":
						if data["initial_setup"] != true || f.session == "" {
							t.Error("missing reserved initial session")
						}
						switch tc.name {
						case "old-collector":
							return nil, problem(502, want)
						case "other-session":
							return Object{"closed_sid": "desktop-reserved-" + uid()}, problem(502, want)
						case "open-lost":
							return nil, problem(503, want)
						}
						return Object{"closed_sid": f.session}, problem(502, want)
					case "/api/desktop/reserved-close":
						if tc.name == "close-lost" {
							return nil, problem(503, "unknown")
						}
					case "/api/input-release":
						if tc.name == "release-lost" {
							return nil, problem(503, "unknown")
						}
					}
					return out, nil
				}
				return b, nil
			}
			load := func(context.Context) (*Model, error) { return &Model{Name: "test"}, nil }
			team := func(int64) (Object, error) { return detail, nil }
			if _, e := s.StartWithTeam(req, Caller{Principal: "web"}, testBoard(), bind, load, team); e != nil {
				t.Fatal(e)
			}
			run := completion(t, s, str(req, "run_id"))
			if run["state"] != "failed" || run["team_verdict"] != "INCONCLUSIVE" || run["error"] != want || len(rows(run["results"])) != 0 || run["team_stopped_at"] != "TX-8-1" {
				t.Fatal("lost original open failure", run["state"], run["error"], run["team_verdict"], run["team_stopped_at"])
			}
			if f.opens != 1 || f.frames != 0 || f.inputs != 0 || calls["/api/desktop/reserved-close"] != 1 || !f.closed ||
				run["desktop_cleanup_confirmed"] != tc.closed || f.released != tc.closed || calls["/api/input-release"] > 1 ||
				run["lease_released"] != tc.released || f.revoked != tc.released {
				t.Fatal("unexpected cleanup", calls, run["desktop_cleanup_confirmed"], run["lease_released"])
			}
		})
	}
}

func TestVisualNativeTeamSequence(t *testing.T) {
	for _, test := range []struct {
		name, verdict, stopped string
		steps                  int
	}{
		{"completed", "PASS", "", 3},
		{"resume-login", "PASS", "", 3},
		{"login-frame-unavailable", "INCONCLUSIVE", "LOGIN", 0},
		{"preflight", "INCONCLUSIVE", "", 0},
		{"failed-assertion", "FAIL", "TX-7-2", 2},
		{"missing-evidence", "INCONCLUSIVE", "TX-7-2", 2},
		{"unknown-input", "INCONCLUSIVE", "TX-7-2", 2},
		{"renew-denied", "INCONCLUSIVE", "TX-7-2", 1},
		{"close-unconfirmed", "INCONCLUSIVE", "", 3},
		{"release-unconfirmed", "INCONCLUSIVE", "", 3},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := fixture(t, Object{"id": "LOGIN", "title": "登录", "session": "login", "login_action": "sign-in", "desktop": "interact", "steps": "登录", "assertion": "桌面就绪"})
			f := simulate(t)
			catalogue, err := s.Catalogue()
			if err != nil {
				t.Fatal(err)
			}
			steps := []Object{
				{"command": "点击左侧标签", "expected": "左侧标签可见"},
				{"command": "点击中间标签", "expected": "中间标签可见"},
				{"command": "点击右侧标签", "expected": "右侧标签可见"},
			}
			hash := stationcases.VisualDigest("UI_TABS", "切换标签", "应用已打开", steps)
			team := func(id int64) (Object, error) {
				if id != 7 {
					return nil, errors.New("wrong team case")
				}
				return Object{"key": "demo", "configured": true, "mapped": true, "ok": true, "case": Object{
					"id": 7, "code": "UI_TABS", "name": "切换标签", "prerequisite": "应用已打开", "steps": steps,
					"execution_mode": "ai_visual", "personal": true, "target": "desktop", "review_status": 2,
					"reviewed": true, "automated": true, "runnable": true, "desktop_access": "allowed", "visual_sha256": hash,
				}}, nil
			}
			id := uid()
			req := Object{"stage": "team-desktop", "run_id": id, "case_id": "TX-7", "visual_sha256": hash, "revision": catalogue["revision"]}
			if test.name == "resume-login" {
				req["preferred_app"] = "Document Viewer"
			}
			loginCount := 0
			if test.name == "resume-login" || test.name == "login-frame-unavailable" {
				f.lockedSession = true
				account, e := s.Account("example-board", true, Object{"action": "save", "username": "demo", "password": f.secret})
				if e != nil {
					t.Fatal(e)
				}
				req["stage"], req["login_account_revision"] = "team-login-desktop", account["revision"]
				loginCount = 1
			}
			visits := map[string]int{}
			bind := func(ctx context.Context) (*Backend, error) {
				b, _ := f.bind(ctx)
				b.Request = func(ctx context.Context, path string, data Object, post bool) (Object, error) {
					visits[path]++
					switch path {
					case "/api/input-renew":
						if test.name == "renew-denied" && visits[path] == 2 {
							return nil, problem(409, "expired")
						}
					case "/api/desktop/reserved-close":
						if test.name == "close-unconfirmed" {
							return nil, problem(503, "unknown")
						}
					case "/api/desktop/reserved-frame":
						if test.name == "login-frame-unavailable" {
							return nil, problem(409, "no login frame")
						}
					case "/api/input-release":
						if test.name == "release-unconfirmed" {
							return nil, problem(503, "unknown")
						}
					case "/api/task-start":
						// The login fixture uses the first three inputs to unlock the session.
						if f.inputs > 3 {
							defer func(n int) { f.inputs = n }(f.inputs)
							f.inputs = 3
						}
					}
					out, e := f.request(ctx, path, data, post)
					if e == nil && test.name == "unknown-input" && path == "/api/desktop/reserved-input" && visits[path] == 2 {
						obj(out, "task")["outcome"] = "unknown"
					}
					return out, e
				}
				return b, nil
			}
			var priorFrame string
			var calls int
			model := &Model{Name: "test", Run: func(ctx context.Context, message, assertion string, d *stationagent.DesktopTurn, chats *stationagent.Chats, turn string) (Object, error) {
				calls++
				if strings.Contains(message, "Document Viewer") != (req["preferred_app"] != nil) {
					return nil, errors.New("run-specific application was lost or leaked")
				}
				if calls > len(steps) || !strings.Contains(message, str(steps[calls-1], "command")) || !strings.Contains(assertion, str(steps[calls-1], "expected")) ||
					d.SessionID == "" || d.SessionID != f.session || d.Mode != "interact" || f.opens != 1 || f.closed || f.released ||
					d.Screenshot != nil || !d.CompareFirstInput || len(d.IntermediateScreenshots) != 0 {
					return nil, errors.New("wrong step, session or initial frame")
				}
				if priorFrame != "" {
					if _, e := d.Input(ctx, "click_desktop", Object{"frame_id": priorFrame, "x": 1, "y": 1}); e == nil {
						return nil, errors.New("previous frame accepted")
					}
				}
				pic, e := d.Capture(ctx)
				if e != nil {
					return nil, e
				}
				receipt, e := d.Input(ctx, "click_desktop", Object{"frame_id": obj(pic, "frame")["id"], "x": 1, "y": 1})
				if e != nil {
					return nil, e
				}
				receipt["tool"], receipt["ok"], receipt["step"], receipt["phase"] = "click_desktop", receipt["outcome"] == "acknowledged", receipt["request_id"], "tool-end"
				d.Events = []Object{receipt}
				if e = chats.Event(ctx, turn, receipt); e != nil {
					return nil, e
				}
				q := Object{"run_id": id, "case_id": fmt.Sprintf("TX-7-%d", calls)}
				live, _, e := s.Replay(ctx, chats, "example-board", q)
				if e != nil || live["run_state"] != "running" || len(rows(live["steps"])) != 1 {
					return nil, errors.New("live receipt missing")
				}
				verdict := "PASS"
				if calls == 2 && test.name == "failed-assertion" {
					verdict = "FAIL"
				}
				if calls != 2 || test.name != "missing-evidence" {
					pic, e = d.Capture(ctx)
					if e != nil {
						return nil, e
					}
					priorFrame = str(obj(pic, "frame"), "id")
				}
				return Object{"verdict": verdict, "answer": "测试结果"}, nil
			}}
			load := func(context.Context) (*Model, error) {
				if test.name == "preflight" {
					return nil, problem(503, "model not ready")
				}
				return model, nil
			}
			if _, e := s.StartWithTeam(req, Caller{Principal: "web"}, testBoard(), bind, load, team); e != nil {
				t.Fatal(e)
			}
			run := completion(t, s, id)
			results := rows(run["results"])
			if calls != test.steps || len(results) != test.steps+loginCount || str(run, "team_verdict") != test.verdict || str(run, "team_stopped_at") != test.stopped {
				t.Fatalf("calls=%d results=%d verdict=%v stopped=%v error=%v", calls, len(results), run["team_verdict"], run["team_stopped_at"], run["error"])
			}
			history, err := s.History("example-board", "")
			runs := rows(history["runs"])
			if err != nil || len(runs) != 1 || runs[0]["run_id"] != id || runs[0]["team_verdict"] != test.verdict || runs[0]["team_total"] != len(steps) || runs[0]["team_completed"] != calls {
				t.Fatal("missing history or login counted as business step", err, runs)
			}
			if run["preferred_app"] != req["preferred_app"] || runs[0]["preferred_app"] != req["preferred_app"] {
				t.Fatal("target application lost or leaked into another run")
			}
			if calls == 0 {
				if run["state"] != "failed" || f.inputs != 0 || test.name == "preflight" && f.claimed || loginCount == 1 && (!f.closed || !f.released || !f.revoked) {
					t.Fatal("preparation failure leaked access or sent input", visits)
				}
				return
			}
			closed := test.name != "close-unconfirmed"
			released := closed && test.name != "unknown-input" && test.name != "release-unconfirmed"
			if f.opens != 1 || visits["/api/desktop/reserved-close"] != 1 || visits["/api/input-claim"] != 1 || visits["/api/input-renew"] < calls ||
				f.inputs != calls+3*loginCount || run["desktop_cleanup_confirmed"] != closed || f.closed != closed || f.released != released || f.revoked != released || run["lease_released"] != released {
				t.Fatal("unexpected lease, session or inputs", visits, run["error"])
			}
			if loginCount > 0 && (obj(run, "login")["resumed"] != true || results[0]["verdict"] != "PASS" || f.secrets != 1) {
				t.Fatal("authenticated desktop not reused")
			}
			if test.steps == 3 && results[len(results)-1]["verdict"] != "PASS" {
				t.Fatal("cleanup changed step outcome")
			}
			raw, _ := json.Marshal(run)
			if bytes.Contains(raw, []byte(f.secret)) || bytes.Contains(raw, []byte(str(f.proof, "token"))) {
				t.Fatal("credential in run")
			}
			if test.name == "completed" {
				seen := map[string]bool{}
				for i, res := range results {
					turn := str(res, "turn_id")
					if turn == "" || seen[turn] {
						t.Fatal("step missing a unique turn")
					}
					seen[turn] = true
					q := Object{"run_id": id, "case_id": res["id"], "recorded": "1", "format": "png"}
					_, pic, e := s.Replay(t.Context(), nil, "example-board", q)
					if e != nil || !bytes.Equal(pic, syntheticPNG(byte((i+1)*88))) {
						t.Fatal("wrong archived frame", i, e)
					}
				}
			}
		})
	}
}
