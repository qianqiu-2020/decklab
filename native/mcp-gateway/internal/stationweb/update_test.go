//go:build decklab_registry_slice

package stationweb

import (
	"net/http"
	"net/http/httptest"
	"testing"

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
	for _, route := range []string{"update-check", "update-status", "components/desktop?status=1"} {
		path := "/api/" + route
		call(t, s, request(path, ""), 401)
		call(t, s, bearer(request(path, ""), "test-only-worker"), 403)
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
