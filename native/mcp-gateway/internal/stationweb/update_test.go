//go:build decklab_registry_slice

package stationweb

import (
	"net/http"
	"os"
	"path/filepath"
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
	for _, route := range []string{"update-check", "update-status", "update-web-rollback", "components/desktop?status=1"} {
		path := "/api/" + route
		call(t, s, request(path, ""), 401)
		call(t, s, bearer(request(path, ""), "test-only-worker"), 403)
	}
	call(t, s, get("/api/local-update-lease"), 404)
	status := output(t, call(t, s, get("/api/update-status"), 200))
	if status["version"] != "1.2.3" || status["package_version"] != "1.2.3" || status["web_component_version"] != nil || status["web_update_status"] == "ready" {
		t.Fatal(status)
	}
	if m := output(t, call(t, s, get("/api/components/desktop?status=1"), 200)); m["needed"] != false {
		t.Fatal("unexpected addon")
	}
	for _, name := range []string{"update-install", "components/desktop/install", "components/titanx/install", "update-web-rollback"} {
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

func TestUpdateWebPackagedRouteSet(t *testing.T) {
	root := os.Getenv("DECKLAB_TEST_WEB_COMPONENT")
	if root == "" {
		t.Skip("requires locally packaged native Web fixture")
	}
	raw, e := os.ReadFile(filepath.Join(root, "required.json"))
	if e != nil {
		t.Fatal(e)
	}
	expected, e := decode(raw)
	if e != nil {
		t.Fatal(e)
	}
	actual := updateAssets(filepath.Join(root, "source"))
	for name := range expected {
		if !actual[name] {
			t.Error("not served", name)
		}
	}
	for name := range actual {
		if expected[name] == nil {
			t.Error("not packaged", name)
		}
	}
}
