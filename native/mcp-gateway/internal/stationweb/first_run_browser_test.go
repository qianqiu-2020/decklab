//go:build decklab_registry_slice

package stationweb

import (
	"encoding/json"
	"flag"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestFirstRunGuidance(t *testing.T) {
	for _, sample := range []struct {
		station, browser string
		english          bool
	}{
		{"", "", false},
		{"", "zh-CN,zh;q=0.9,en;q=0.8", false},
		{"", "en-US,en;q=0.9", true},
		{"zh-CN", "en-US", false},
		{"en", "zh-CN", true},
	} {
		lang, en := sample.browser, sample.english
		t.Run(sample.station+"-"+lang, func(t *testing.T) {
			s := fixture(t, nil, func(cfg *Config) { cfg.Password = ""; cfg.Language = sample.station })
			local := request("/setup", "")
			local.Header.Set("Accept-Language", lang)

			form := call(t, s, local, 200)
			html := form.Body.String()
			if strings.Contains(html, "Set an administrator password") != en ||
				strings.Contains(html, "设置管理员密码") == en || strings.Count(html, `autocomplete="new-password"`) != 2 ||
				!strings.Contains(html, `aria-describedby="match"`) || !strings.Contains(html, `aria-describedby="rules"`) ||
				!strings.Contains(html, `role="status"`) || !strings.Contains(html, `name="fill"`) ||
				strings.Contains(html, "localStorage") || strings.Contains(html, "sessionStorage") || strings.Contains(html, "<script src=") {
				t.Fatal("setup did not explain and validate the two administrator password fields locally")
			}
			remote := request("/setup", "")
			remote.RemoteAddr = "192.0.2.10:50000"
			remote.Header.Set("Accept-Language", lang)
			page := call(t, s, remote, 200)
			body := page.Body.String()
			if !strings.Contains(body, "http://127.0.0.1:8898/") || strings.Contains(body, "<form") ||
				strings.Contains(body, "<script") || strings.Contains(page.Header().Get("Content-Security-Policy"), "script-src") {
				t.Fatal("remote setup should only explain local setup")
			}
		})
	}
}

// Only tools/settings_smoke.js --first-run starts this loopback fixture. The
// station serves the real setup and login pages; no collector or discovery runs.
func TestFirstRunBrowser(t *testing.T) {
	if os.Getenv("DECKLAB_FIRST_RUN_BROWSER") != "1" || flag.Lookup("test.run").Value.String() != "^TestFirstRunBrowser$" {
		t.Skip("requires the first-run browser runner")
	}
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(nil)
	defer server.Close()
	s := fixture(t, nil, func(c *Config) {
		c.Password = ""
		c.StaticRoot = root
		c.LocalPort = server.Listener.Addr().(*net.TCPAddr).Port
		c.SavePassword = func(string) error { return nil }
	})
	server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !direct(r) {
			http.NotFound(w, r)
			return
		}
		path := r.URL.Path
		if (r.Method == http.MethodGet && (one(path, "/", "/index.html", "/setup", "/login") ||
			strings.HasPrefix(path, "/static/") || strings.HasPrefix(path, "/vendor/"))) ||
			r.Method == http.MethodPost && one(path, "/setup", "/login", "/logout") {
			s.ServeHTTP(w, r)
			return
		}
		if !s.resolve(r).session {
			http.NotFound(w, r)
			return
		}
		if path == "/api/control-slots" && browserSettingsRequest(r) {
			reply(w, 200, object{"revision": "example-1", "connections": []string{}, "controllers": []object{}, "boards": []object{},
				"bindings": []object{}, "serial_controllers": []object{}, "serial_bindings": []object{}, "pending_uarts": []object{}})
			return
		}
		if r.Method != http.MethodGet {
			http.NotFound(w, r)
			return
		}
		switch path {
		case "/api/access":
			reply(w, 200, object{"admin_browser_session": true, "board_recovery_authorized": true, "settings_enabled": true, "setup_https_state": "disabled"})
		case "/api/fleet-node":
			reply(w, 200, object{"enrolled": false, "self_enrollment": false})
		case "/api/devices":
			reply(w, 200, object{"devices": []object{}})
		case "/api/session":
			reply(w, 200, object{"key": "fixture", "sid": "serial", "off": 0, "data_b64": ""})
		case "/api/tasks":
			reply(w, 200, object{"tasks": []object{}})
		default:
			http.NotFound(w, r)
		}
	})
	server.Start()
	if err := json.NewEncoder(os.Stdout).Encode(object{"address": server.URL}); err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, os.Stdin)
}
