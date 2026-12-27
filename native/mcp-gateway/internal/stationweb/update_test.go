//go:build decklab_registry_slice

package stationweb

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"decklab/mcp-gateway/internal/stationsettings"
	"decklab/mcp-gateway/internal/stationupdate"
)

func TestUpdateOwnerAndOrigin(t *testing.T) {
	s := fixture(t, nil, func(c *Config) {
		c.Password = "test-only-owner"
		c.ServiceTokens = map[string]string{"worker": "test-only-worker"}
		c.Version = "1.2.3"
		c.PackageVersion = c.Version
		c.Updates = &stationupdate.Service{Root: t.TempDir(), Platform: "linux", Version: c.Version}
	})
	get := func(path string) *http.Request { return bearer(request(path, ""), "test-only-owner") }
	for _, route := range []string{"update-check", "update-check?history=1", "update-check?installed_since=1.2.1", "update-status", "components/desktop?status=1"} {
		path := "/api/" + route
		call(t, s, request(path, ""), 401)
		call(t, s, bearer(request(path, ""), "test-only-worker"), 403)
	}
	m := output(t, call(t, s, get("/api/update-check?installed_since=1.2.1"), 200))
	if m["current"] != "1.2.3" || m["installed_since"] != "1.2.1" || m["history_complete"] != false || m["package"] != nil {
		t.Fatal(m)
	}
	for _, from := range []string{"", "1.2.3", "1.2.4", "not-a-version"} {
		call(t, s, get("/api/update-check?installed_since="+from), 400)
	}
	call(t, s, get("/api/local-update-lease"), 404)
	status := output(t, call(t, s, get("/api/update-status"), 200))
	if status["version"] != "1.2.3" || status["package_version"] != "1.2.3" {
		t.Fatal(status)
	}
	for _, key := range []string{"web_component_version", "web_update_status", "web_rollback_version"} {
		if _, exists := status[key]; exists {
			t.Fatal("retired status", key)
		}
	}
	actions, _ := status["local_web_actions"].(object)
	if len(actions) != 3 || actions["install_package"] != s.cfg.Updates.Available() || actions["install_desktop"] != false || actions["install_titanx"] != false {
		t.Fatal("unexpected actions", actions)
	}
	if s.updateRequest(httptest.NewRecorder(), get("/api/update-web-rollback"), principal{owner: true}, "update-web-rollback", nil) {
		t.Fatal("retired rollback route")
	}
	old := bearer(request("/api/update-install", "{\"version\":\"1.2.4\",\"component\":\"web\"}"), "test-only-owner")
	old.Header.Set("Origin", "http://127.0.0.1:8898")
	call(t, s, old, 400)
	if m := output(t, call(t, s, get("/api/components/desktop?status=1"), 200)); m["needed"] != false {
		t.Fatal("unexpected addon")
	}
	for _, name := range []string{"update-install", "components/desktop/install", "components/titanx/install"} {
		for _, origin := range []string{"", "https://example.test", "http://127.0.0.1:8898"} {
			r := bearer(request("/api/"+name, "{\"version\":\"1.2.4\"}"), "test-only-owner")
			if origin != "" {
				r.Header.Set("Origin", origin)
			}
			if origin == "http://127.0.0.1:8898" {
				r.Header.Set("X-Forwarded-For", "192.0.2.1")
			}
			call(t, s, r, 403)
		}
	}
}

func TestMacForegroundUpdateGuidance(t *testing.T) {
	s := &Server{cfg: Config{Settings: &stationsettings.Service{}}}
	foreground := &stationsettings.MacServicePaths{}
	managed := &stationsettings.MacServicePaths{Managed: true}
	for _, tc := range []struct {
		platform, channel  string
		paths              *stationsettings.MacServicePaths
		available, install bool
		want               string
	}{
		{"darwin", "offline", foreground, false, false, "mac-foreground"},
		{"darwin", "github", foreground, true, false, "mac-foreground"},
		{"darwin", "github", foreground, false, false, ""},
		{"darwin", "github", managed, true, true, ""},
		{"darwin", "github", managed, true, false, "local-browser-required"},
		{"darwin", "offline", managed, false, false, ""},
		{"darwin", "github", nil, true, false, "local-browser-required"},
		{"windows", "github", nil, true, false, "local-browser-required"},
		{"linux", "github", nil, true, false, "local-browser-required"},
	} {
		s.cfg.Settings.MacPaths = tc.paths
		m := object{"platform": tc.platform, "available": tc.available, "channel": tc.channel, "local_install": tc.install}
		s.describeManualUpdate(m, tc.install || tc.paths == foreground)
		if str(m, "install_blocker") != tc.want {
			t.Errorf("%+v: %v", tc, m)
		}
	}
}

// The normal browser can land on its own managed HTTPS origin after setup.
// Use an invalid payload so an admitted request cannot submit anything.
func TestWholePackageFromLocalHTTPSBrowser(t *testing.T) {
	s := fixture(t, nil, func(c *Config) {
		c.HTTPS = object{"state": "active", "port": 8443}
		c.ManagedOrigins = []string{setupName, setupIP}
		c.Updates = &stationupdate.Service{Platform: "linux"}
	})
	session, err := s.cfg.Store.OpenAdmin(t.Context(), s.admin())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		mode   string
		status int
	}{
		{"domain", 400}, {"ip", 400}, {"same-host-on-other-port", 403}, {"unknown-host", 403},
		{"wrong-sni", 403}, {"remote", 403}, {"proxy", 403}, {"real-ip", 403}, {"other-site", 403},
		{"http", 403}, {"wrong-origin", 403}, {"missing-origin", 403}, {"bearer", 403},
		{"component", 403}, {"dedicated", 403},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			origin := setupName
			if tc.mode == "ip" {
				origin = setupIP
			}
			if tc.mode == "unknown-host" {
				origin = "https://other.example.test:8443"
			}
			r := setupRequest(origin, "{}")
			r.URL.Path = "/api/update-install"
			r.RequestURI = r.URL.Path
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Origin", origin)
			r.Header.Set("Sec-Fetch-Site", "same-origin")
			r.AddCookie(&http.Cookie{Name: s.cookieName(r, "admin"), Value: session})
			switch tc.mode {
			case "domain":
				r.TLS.ServerName = "bench.example.test"
			case "wrong-sni":
				r.TLS.ServerName = "other.example.test"
			case "remote":
				r.RemoteAddr = "192.0.2.48:31111"
			case "proxy":
				r.Header.Set("X-Forwarded-For", "192.0.2.48")
			case "real-ip":
				r.Header.Set("X-Real-Ip", "192.0.2.48")
			case "other-site":
				r.Header.Set("Sec-Fetch-Site", "cross-site")
			case "wrong-origin":
				r.Header.Set("Origin", "https://other.example.test")
			case "missing-origin":
				r.Header.Del("Origin")
			case "same-host-on-other-port":
				r = r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.ParseIP("192.0.2.15"), Port: 9443}))
			case "http":
				r.TLS = nil
				r.Header.Set("Origin", "http://"+r.Host)
				r.AddCookie(&http.Cookie{Name: s.cookieName(r, "admin"), Value: session})
			case "bearer":
				r = bearer(r, s.admin())
			case "component":
				r.URL.Path = "/api/components/desktop/install"
				r.RequestURI = r.URL.Path
			case "dedicated":
				r = r.WithContext(context.WithValue(r.Context(), dedicatedTLS{}, true))
			}
			call(t, s, r, tc.status)
		})
	}
}
