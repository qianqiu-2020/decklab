//go:build decklab_registry_slice

package stationweb

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationagent"
	"decklab/mcp-gateway/internal/stationcases"
)

func TestDesktopOpenWaitsForWorker(t *testing.T) {
	board := object{"key": "desk", "serial": "TEST", "connection_id": "attached", "alive": true}
	devices := object{"devices": []any{board}}
	var limit time.Duration
	var start time.Time
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/devices" {
			reply(w, 200, devices)
			return
		}
		deadline, ok := r.Context().Deadline()
		if !ok || deadline.Before(start.Add(limit)) || deadline.After(time.Now().Add(limit)) {
			t.Errorf("unexpected time left for %s: %s, wanted budget %s", r.URL.Path, time.Until(deadline), limit)
		}
		reply(w, 200, object{"ok": true})
	}, nil)
	r := bearer(request("/api/visual-case-run", "{}"), s.admin())
	b, err := s.visualBind(r, s.resolve(r), board)(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	d := assistantDesktop{server: s, board: &stationagent.Board{
		Key: "desk", Serial: "TEST", ConnectionID: "attached",
		Check:   func(context.Context) error { return nil },
		Request: func(context.Context, string, object, bool) (object, error) { return devices, nil },
	}}
	for _, tc := range []struct {
		name string
		want time.Duration
	}{{"open", 40 * time.Second}, {"close", 15 * time.Second}} {
		limit = tc.want
		start = time.Now()
		if _, err := d.request(t.Context(), "/api/desktop/"+tc.name, object{}, true); err != nil {
			t.Fatal(err)
		}
		start = time.Now()
		if _, err := b.Request(t.Context(), "/api/desktop/reserved-"+tc.name, object{}, true); err != nil {
			t.Fatal(err)
		}
	}
}

func TestVisualFailedOpenReceipt(t *testing.T) {
	board := object{"key": "desk", "serial": "TEST", "connection_id": "attached", "alive": true}
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/devices" {
			reply(w, 200, object{"devices": []object{board}})
			return
		}
		if r.URL.Path != "/api/desktop/reserved-open" || r.Header.Get("X-DeckLab-Connection") != board["connection_id"] {
			t.Error("unexpected desktop request", r.URL.Path)
		}
		var data object
		if err := json.NewDecoder(r.Body).Decode(&data); err != nil || (data["auto_usb"] == true) != (r.Header.Get("X-DeckLab-Desktop-Maintainer") == "1") {
			t.Error("wrong maintainer assertion", err)
		}
		reply(w, 502, object{"ok": false, "error": "远程桌面连接超时", "closed_sid": "original", "details": object{"endpoint": "private"}})
	}, nil)
	r := bearer(request("/api/visual-case-run", "{}"), s.admin())
	r.Header.Set("X-DeckLab-Desktop-Maintainer", "1")
	b, err := s.visualBind(r, s.resolve(r), board)(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, sid := range []string{"original", "different"} {
		out, err := b.Request(t.Context(), "/api/desktop/reserved-open", object{"sid": sid, "auto_usb": sid == "original"}, true)
		if err == nil || err.Error() != "远程桌面连接超时" {
			t.Fatal("lost desktop error", err)
		}
		if sid == "original" && (len(out) != 1 || out["closed_sid"] != sid) || sid != "original" && out != nil {
			t.Fatal("unexpected cleanup receipt", out)
		}
	}
}

func TestVisualTeamWebLaunch(t *testing.T) {
	for _, role := range []string{"owner", "device-maintainer"} {
		t.Run(role, func(t *testing.T) {
			testVisualTeamLaunch(t, role == "owner")
		})
	}
}

func testVisualTeamLaunch(t *testing.T, asOwner bool) {
	board := object{"key": "desk", "serial": "TEST", "connection_id": "attached", "alive": true}
	steps := []object{{"command": "打开菜单", "expected": "菜单展开"}}
	hash := stationcases.VisualDigest("MENU", "菜单", "已登录", steps)
	lookups := 0
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Errorf("unexpected write to collector: %s", r.URL.Path)
		}
		switch r.URL.Path {
		case "/api/devices":
			reply(w, 200, object{"devices": []object{board}})
		case "/api/team-test-cases":
			lookups++
			if (r.Header.Get("X-DeckLab-Owner") == "1") != asOwner ||
				(r.Header.Get("X-DeckLab-Case-Maintainer") != "") == asOwner || r.URL.Query().Get("serial") != "TEST" {
				t.Error("catalogue lookup must preserve the authenticated principal")
				reply(w, 403, object{"error": "owner required"})
				return
			}
			q := r.URL.Query()
			if q.Get("view") != "detail" || q.Get("id") != "42" || q.Get("key") != "desk" || q.Get("connection_id") != "attached" {
				t.Error("missing selection", q)
			}
			reply(w, 200, object{"configured": true, "mapped": true, "key": "desk", "case": object{
				"id": 42, "code": "MENU", "name": "菜单", "execution_mode": "ai_visual", "desktop_access": "allowed",
				"runnable": true, "target": "desktop", "personal": true, "reviewed": true, "review_status": 2,
				"prerequisite": "已登录", "steps": steps, "visual_sha256": hash,
			}})
		default:
			t.Errorf("unexpected collector query: %s", r.URL.Path)
		}
	}, func(c *Config) {
		if e := ConfigureAgent(c, AgentOptions{Base: c.StaticRoot, Root: c.StaticRoot}); e != nil {
			t.Fatal(e)
		}
	})
	defer s.CloseAgent()
	if err := os.WriteFile(filepath.Join(s.cfg.Agent.Base, "visual-cases.json"), []byte(`{"gui_checks":[{"id":"OTHER","title":"Other","steps":"Observe","assertion":"Visible","session":"desktop","desktop":"observe"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	owner := s.admin()
	user, _, e := s.cfg.Store.Issue(t.Context(), stationaccess.GrantRequest{Scope: "device", Serial: "TEST", Role: "maintainer"})
	if e != nil {
		t.Fatal(e)
	}
	if asOwner {
		user = owner
	}
	req := object{"key": "desk", "connection_id": "attached", "stage": "team-desktop", "case_id": "TX-42", "run_id": stationagent.NewID()}
	catalogue := output(t, call(t, s, bearer(request("/api/visual-case-catalog", ""), owner), 200))
	req["revision"] = catalogue["revision"]
	submit := func(auth string, want int) object {
		b, _ := json.Marshal(req)
		return output(t, call(t, s, bearer(request("/api/visual-case-run", string(b)), auth), want))
	}
	req["visual_sha256"] = hash
	req["serial"] = "FOREIGN"
	submit(user, 409)
	delete(req, "serial")
	if lookups != 0 {
		t.Fatal("lookup for mismatched serial")
	}
	req["visual_sha256"] = strings.Repeat("0", 64)
	submit(user, 409)
	req["visual_sha256"] = hash
	started := submit(user, 202)
	if started["visual_sha256"] != hash || started["case_id"] != "TX-42" || started["run_id"] != req["run_id"] {
		t.Fatal("team receipt", started)
	}
	// This isolated fixture has no visual model. Preflight must finish before
	// any board action. Reopening the request should return that very run.
	deadline := time.Now().Add(4 * time.Second)
	for !s.visualService().Idle() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond * 10)
	}
	again := submit(user, 202)
	if again["state"] != "failed" || again["team_verdict"] != "INCONCLUSIVE" || lookups != 2 {
		t.Fatalf("replay changed run: %#v (%d reads)", again, lookups)
	}
}
