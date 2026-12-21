//go:build decklab_registry_slice

package stationvisual

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"testing"

	"decklab/mcp-gateway/internal/stationagent"
	"decklab/mcp-gateway/internal/stationcases"
)

func TestTeamUSBDesktop(t *testing.T) {
	const boot = "00000000-0000-0000-0000-000000000000"
	for _, tc := range []struct {
		stage, failure string
	}{
		{"team-setup", ""}, {"team-login", ""}, {"team-login-desktop", ""},
		{"team-setup", "closed"}, {"team-login", "closed"}, {"team-setup", "lost"},
		{"team-login", "network"}, {"team-login", "boot"}, {"team-setup", "stale-frame"},
		{"team-login", "denied"}, {"team-setup", "unavailable"},
	} {
		t.Run(tc.stage+"/"+tc.failure, func(t *testing.T) {
			s := fixture(t,
				Object{"id": "GUI-01", "session": "setup", "desktop": "observe", "title": "首次设置", "steps": "查看屏幕", "assertion": "欢迎页可见"},
				Object{"id": "GUI-02", "session": "login", "desktop": "interact", "title": "登录", "steps": "登录", "assertion": "桌面就绪", "login_action": "sign-in"})
			f := simulate(t)
			req, detail := visualTeamFixture(t, s)
			item := obj(detail, "case")
			req["stage"], req["desktop_transport"], req["case_code"] = tc.stage, "usb", item["code"]
			item["desktop_usb_available"] = tc.failure != "unavailable"
			login := tc.stage != "team-setup"
			if login {
				account, err := s.Account("example-board", true, Object{"action": "save", "username": "demo", "password": f.secret, "allow_mcp": tc.failure != "denied"})
				if err != nil {
					t.Fatal(err)
				}
				req["login_account_revision"] = account["revision"]
			}
			switch tc.stage {
			case "team-setup":
				item["prerequisite"] = "DeckLab GUI-01 · 首次设置"
				item["steps"] = []Object{{"command": "查看屏幕", "expected": "欢迎页可见"}}
			case "team-login":
				item["prerequisite"] = "DeckLab GUI-02 · 登录"
				item["steps"] = []Object{{"command": "登录", "expected": "桌面就绪"}}
			}
			hash := stationcases.VisualDigest("DOC", str(item, "name"), str(item, "prerequisite"), rows(item["steps"]))
			item["visual_sha256"], req["visual_sha256"] = hash, hash
			load := func(int64) (Object, error) { return detail, nil }
			bind := func(ctx context.Context) (*Backend, error) {
				b, _ := f.bind(ctx)
				b.Request = func(ctx context.Context, path string, data Object, post bool) (Object, error) {
					out, err := f.request(ctx, path, data, post)
					if err != nil {
						return nil, err
					}
					session := obj(out, "session")
					if session == nil {
						return out, nil
					}
					session["connection_id"], session["provider"], session["transport"], session["boot_id"], session["auto_usb"] = "current", "rdp", "usb", boot, true
					if path == "/api/desktop/reserved-open" {
						if data["auto_usb"] != true || (data["initial_setup"] == true) == login || (data["system_login"] == true) != login {
							t.Error("incorrect USB session request")
						}
						if !login {
							session["login_stage"] = "initial"
						}
						switch tc.failure {
						case "closed":
							return Object{"closed_sid": data["sid"]}, problem(502, "远程桌面连接失败")
						case "lost":
							return nil, problem(503, "未收到回执")
						case "network":
							session["transport"] = "network"
						case "boot":
							session["boot_id"] = "10000000-0000-0000-0000-000000000000"
						}
					} else if tc.failure == "stale-frame" {
						session["connection_id"] = "changed"
					}
					return out, nil
				}
				return b, nil
			}
			model := func(context.Context) (*Model, error) {
				return &Model{Name: "test", Run: func(ctx context.Context, _, _ string, d *stationagent.DesktopTurn, _ *stationagent.Chats, _ string) (Object, error) {
					if _, e := d.Capture(ctx); e != nil {
						return nil, e
					}
					return Object{"verdict": "PASS", "answer": "已核实画面"}, nil
				}}, nil
			}
			start := func(in Object) (Object, error) {
				return s.StartWithTeam(in, Caller{Principal: f.actor, CaseMaintainer: true}, testBoard(), bind, model, load)
			}
			first, err := start(req)
			switch tc.failure {
			case "denied":
				wantStatus(t, err, 403)
				if f.claimed {
					t.Fatal("claimed without login permission")
				}
				return
			case "unavailable":
				wantStatus(t, err, 409)
				if f.claimed {
					t.Fatal("claimed despite unavailable transport")
				}
				return
			}
			if err != nil || first["desktop_transport"] != "usb" || first["desktop_connection"] != nil {
				t.Fatal("wrong initial receipt", err)
			}
			run := completion(t, s, str(req, "run_id"))
			if raw, _ := json.Marshal(run); bytes.Contains(raw, []byte(f.secret)) || bytes.Contains(raw, []byte(str(f.proof, "token"))) {
				t.Fatal("leaked secret")
			}
			again, err := start(req)
			if err != nil || again["run_id"] != req["run_id"] || run["desktop_transport"] != "usb" || f.opens != 1 || !f.closed {
				t.Fatal("missing or repeated run", err, run["error"], f.opens)
			}
			other := maps.Clone(req)
			delete(other, "desktop_transport")
			_, err = start(other)
			wantStatus(t, err, 409)
			connected := obj(run, "desktop_connection")
			if tc.failure != "" {
				if (connected != nil) != (tc.failure == "stale-frame") || run["team_verdict"] != "INCONCLUSIVE" || f.inputs != 0 || f.secrets != 0 || f.released != (tc.failure == "closed") || run["lease_released"] != f.released {
					t.Fatal("unsafe refusal", connected, run["error"], f.inputs, f.released, run["lease_released"])
				}
				if tc.failure == "closed" && (run["desktop_cleanup_confirmed"] != true || run["error"] != "远程桌面连接失败") {
					t.Fatal("lost confirmed failure")
				}
				return
			}
			if run["team_verdict"] != "PASS" || run["state"] != "completed" || !f.released || run["desktop_cleanup_confirmed"] != true ||
				connected["transport"] != "usb" || connected["provider"] != "rdp" || connected["boot_id"] != boot {
				t.Fatal("missing verified desktop", run["state"], run["error"], connected)
			}
			if login && (obj(run, "login")["boot_id"] != boot || f.secrets != 1) {
				t.Fatal("missing protected login evidence")
			}
			for _, step := range rows(run["results"]) {
				if !maps.Equal(connected, obj(step, "desktop_connection")) {
					t.Fatal("missing or changed route", step["id"])
				}
			}
			history, err := s.History("example-board", "")
			if err != nil || len(rows(history["runs"])) != 1 || !maps.Equal(connected, obj(rows(history["runs"])[0], "desktop_connection")) {
				t.Fatal("history lost route", err)
			}
		})
	}
}
