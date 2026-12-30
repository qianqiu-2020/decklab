//go:build decklab_registry_slice

package stationweb

import (
	"crypto/tls"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationflash"
)

func TestSupportConsolePairingFailures(t *testing.T) {
	for _, tc := range []struct{ kind, message, code string }{
		{"flash-inspect", stationflash.ConsoleMismatch, "usb-console-mismatch"},
		{"flash-inspect", stationflash.ConsoleAmbiguous, "usb-console-ambiguous"},
		{"flash-inspect", stationflash.ConsoleUnverified, "usb-console-unverified"},
		{"flash-inspect", stationflash.ConsoleMismatch + " private", ""},
		{"serial-command", stationflash.ConsoleMismatch, ""},
	} {
		row := object{"state": "failed", "kind": tc.kind, "id": strings.Repeat("a", 24), "error": tc.message}
		got := recentFailures(object{"tasks": []any{row}})
		if len(got) != 1 || str(got[0], "code") != tc.code || got[0]["error"] != nil {
			t.Fatalf("unexpected diagnostic: %v", got)
		}
	}
}

func supportFixture(t *testing.T) (*Server, func(string) *http.Request, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if serveAccessFeatures(w, r) {
			return
		}
		calls.Add(1)
		if r.Method != "GET" || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" || r.Header.Get("X-DeckLab-Owner") != "" {
			t.Error("forwarded caller credentials or write")
		}
		switch r.URL.RequestURI() {
		case "/api/health":
			if r.Header.Get("X-DeckLab-Support-Holds") != "1" {
				t.Error("missing hold diagnostic request")
			}
			reply(w, 200, object{"devices": 3, "online": 2, "disk_free": 4242, "log_errors": []any{"SENSITIVE"}, "uptime": "SENSITIVE", "registry": object{"state": "ok", "path": "SENSITIVE"},
				"holds": []object{
					{"id": "333333333333333333333333", "kind": "identify", "state": "recovery", "resource": "SENSITIVE"},
					{"id": "444444444444444444444444", "kind": "SENSITIVE", "state": "active"},
					{"id": "SENSITIVE", "state": "active"},
					{"id": "555555555555555555555555", "state": "SENSITIVE"},
				},
				"input_audit_issue": "directory-permissions", "input_audit_path": "SENSITIVE"})
		case "/api/tasks?limit=20":
			if r.Header.Get("X-DeckLab-Support-Holds") != "" {
				t.Error("unexpected hold diagnostic request")
			}
			if r.Header.Get("X-DeckLab-Actor") != "web" {
				t.Error("wrong scope")
			}
			reply(w, 200, object{"tasks": []object{
				{"id": "1234567890abcdef12345678", "kind": "flash-preview", "state": "failed", "updated": 123, "error": "SENSITIVE（诊断 012345abcdef）", "flash": object{"error_code": "nor-storage-unavailable", "path": "SENSITIVE"}},
				{"id": "101010101010101010101010", "kind": "SENSITIVE", "state": "failed", "error": "SENSITIVE", "flash": object{"error_code": "SENSITIVE"}},
				{"id": "222222222222222222222222", "state": "completed"}, {"id": "SENSITIVE", "state": "failed"},
			}})
		default:
			t.Errorf("unexpected path %q", r.URL.Path)
		}
	}, func(c *Config) {
		c.LocalPort = 8898
		c.HTTPS = object{"state": "active", "port": 8443, "certificate": "center-issued", "certificate_status": "SENSITIVE", "certificate_expires": int64(12345)}
		c.ManagedOrigins = []string{setupIP, setupName}
	})
	token, err := s.cfg.Store.OpenAdmin(t.Context(), s.admin())
	if err != nil {
		t.Fatal(err)
	}
	return s, func(body string) *http.Request {
		r := request("/api/support", body)
		r.AddCookie(&http.Cookie{Name: "decklab_admin", Value: token})
		r.Header.Set("Origin", setupLocal)
		return r
	}, &calls
}
func supportRemote(secret string) *http.Request {
	r := request("/api/support", "")
	r.Host = strings.TrimPrefix(setupName, "https://")
	r.RemoteAddr = "192.0.2.88:40000"
	r.TLS = &tls.ConnectionState{}
	if secret != "" {
		r.Header.Set("Authorization", "DeckLab-Support "+secret)
	}
	return r
}

const startSupport = `{"action":"share"}`

func TestSupportReadOnly(t *testing.T) {
	s, owner, calls := supportFixture(t)
	for _, mutate := range []func(*http.Request){
		func(r *http.Request) { r.Header.Del("Cookie") },
		func(r *http.Request) { r.Header.Del("Origin") },
		func(r *http.Request) { r.Header.Set("Origin", setupName) },
		func(r *http.Request) { r.Header.Set("X-Forwarded-For", "192.0.2.1") },
		func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+s.admin()) },
		func(r *http.Request) { r.URL.RawQuery = "action=share" },
	} {
		r := owner(startSupport)
		mutate(r)
		call(t, s, r, 403)
	}
	call(t, s, owner(`{"action":"share","ttl":3600}`), 400)
	r := owner("")
	r.URL.Path = "/api/access"
	state := output(t, call(t, s, r, 200))["support"].(object)
	if state["available"] != true || state["id"] != nil {
		t.Fatal("initial state")
	}
	first := output(t, call(t, s, owner(startSupport), 200))
	u, err := url.Parse(str(first, "link"))
	if err != nil || u.Fragment == "" || u.Scheme+"://"+u.Host+u.Path != setupName+"/support" || u.RawQuery != "" {
		t.Fatal("bad link")
	}
	if again := output(t, call(t, s, owner(startSupport), 200)); again["link"] != first["link"] || again["expires"] != first["expires"] {
		t.Fatal("retry extended or rotated link")
	}
	if strings.Contains(call(t, s, r, 200).Body.String(), u.Fragment) {
		t.Fatal("link leaked to access poll")
	}
	landing := supportRemote("")
	landing.URL.Path = "/support"
	page := call(t, s, landing, 200)
	if page.Header().Get("Referrer-Policy") != "no-referrer" || !strings.Contains(page.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") || strings.Contains(page.Body.String(), u.Fragment) || !strings.Contains(page.Body.String(), "history.replaceState") {
		t.Fatal("landing leaked its token")
	}
	for _, mutate := range []func(*http.Request){
		func(r *http.Request) { r.Header.Del("Authorization") },
		func(r *http.Request) { r.Header.Add("Authorization", "other") },
		func(r *http.Request) { r.Header.Set("Authorization", "DeckLab-Support "+strings.Repeat("x", 43)) },
		func(r *http.Request) { r.Header.Set("Cookie", "owner=1") },
		func(r *http.Request) { r.Header.Set("X-Real-IP", "192.0.2.1") },
		func(r *http.Request) { r.TLS = nil }, func(r *http.Request) { r.Host = "other.example.test:8443" },
		func(r *http.Request) { r.URL.RawQuery = "id=1" }, func(r *http.Request) { r.Method = "POST" },
	} {
		r := supportRemote(u.Fragment)
		mutate(r)
		call(t, s, r, 403)
	}
	for _, path := range []string{"/api/access", "/api/task", "/api/task-start", "/api/diagnostics", "/api/settings", "/mcp"} {
		r := supportRemote(u.Fragment)
		r.URL.Path = path
		if s.resolve(r).valid() {
			t.Fatalf("link became a principal on %s", path)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("collector queried before an authorized read")
	}
	remote := call(t, s, supportRemote(u.Fragment), 200)
	for _, body := range []string{remote.Body.String(), call(t, s, owner(""), 200).Body.String()} {
		if !strings.Contains(body, `"input_audit_issue":"directory-permissions"`) {
			t.Fatal("missing input audit diagnostic")
		}
		if !strings.Contains(body, `"holds":[{"id":"333333333333333333333333","kind":"identify","state":"recovery"},{"id":"444444444444444444444444","state":"active"}]`) {
			t.Fatal("missing or unfiltered operation holds")
		}
		if strings.Contains(body, "SENSITIVE") || strings.Contains(body, u.Fragment) || strings.Contains(body, "222222222222222222222222") || !strings.Contains(body, "012345abcdef") || !strings.Contains(body, "nor-storage-unavailable") || !strings.Contains(body, "4242") {
			t.Fatal("unsafe or incomplete projection")
		}
	}
	call(t, s, supportRemote(u.Fragment), 429)
	call(t, s, owner(`{"action":"stop","id":"stale"}`), 409)
	stop := `{"action":"stop","id":"` + str(first, "id") + `"}`
	call(t, s, owner(stop), 200)
	call(t, s, owner(stop), 200)
	call(t, s, supportRemote(u.Fragment), 403)
	if calls.Load() != 4 {
		t.Fatal("unexpected collector reads")
	}
}
func TestSupportLifetime(t *testing.T) {
	for _, mode := range []string{"expiry", "logout", "domain", "disconnected", "revoked-during-read"} {
		t.Run(mode, func(t *testing.T) {
			s, owner, _ := supportFixture(t)
			first := output(t, call(t, s, owner(startSupport), 200))
			u, _ := url.Parse(str(first, "link"))
			if left := time.Until(s.support.active.until); left < 29*time.Minute || left > 30*time.Minute {
				t.Fatal("incorrect lifetime")
			}
			switch mode {
			case "expiry":
				s.support.active.until = time.Now()
			case "logout":
				r := owner("{}")
				r.URL.Path = "/logout"
				call(t, s, r, 303)
			case "domain":
				s.cfg.ManagedOrigins = []string{setupIP}
			case "disconnected":
				s.cfg.ManagedOrigins = nil
				call(t, s, owner(startSupport), 409)
				s.cfg.Backend.transport = backendFn(func(*http.Request) (*http.Response, error) { return nil, unavailable })
				if !strings.Contains(call(t, s, owner(""), 200).Body.String(), `"reachable":false`) {
					t.Fatal("missing fallback report")
				}
			case "revoked-during-read":
				s.cfg.Backend.transport = backendFn(func(r *http.Request) (*http.Response, error) {
					_, _ = s.supportState(setupName, "stop", str(first, "id"), "")
					return nil, unavailable
				})
			}
			call(t, s, supportRemote(u.Fragment), 403)
		})
	}
}
