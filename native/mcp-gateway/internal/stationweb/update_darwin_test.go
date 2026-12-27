//go:build decklab_registry_slice && arm64

package stationweb

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func TestMacOfflineUpdateAccess(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "installation.json"), []byte(`{"version":"1.2.3","platform":"darwin-arm64","profile":"macos-complete"}`), 0600); err != nil {
		t.Fatal(err)
	}
	s := fixture(t, nil, func(c *Config) {
		c.Version = "1.2.3"
		c.Password = "test-only-owner"
		c.ServiceTokens = map[string]string{"worker": "test-only-worker"}
		ConfigureUpdates(c, root, t.TempDir())
	})
	get := func(route string) *http.Request { return bearer(request("/api/"+route, ""), s.admin()) }
	for _, n := range []string{"update-check", "update-status", "components/desktop"} {
		call(t, s, bearer(request("/api/"+n, ""), "test-only-worker"), 403)
	}
	m := output(t, call(t, s, get("update-check"), 200))
	if m["platform"] != "darwin" || m["channel"] != "offline" || m["local_install"] != false || m["package"] != nil {
		t.Fatal(m)
	}
	status := output(t, call(t, s, get("update-status"), 200))
	for k, action := range status["local_web_actions"].(object) {
		if action != false {
			t.Fatal("offline action", k)
		}
	}
	for _, route := range []string{"components/desktop", "components/desktop?status=1"} {
		result := output(t, call(t, s, get(route), 200))
		if result["needed"] != true || result["platform"] != "darwin" || result["local_install"] != false || result["package"] != nil {
			t.Fatal(result)
		}
	}
	for _, payload := range []string{`{"version":"1.2.4"}`, `{"prepare_version":"1.2.4"}`} {
		r := bearer(request("/api/update-install", payload), s.admin())
		r.Header.Set("Origin", "http://127.0.0.1:8898")
		call(t, s, r, 403)
	}
	call(t, s, get("local-update-lease"), 404)
}
