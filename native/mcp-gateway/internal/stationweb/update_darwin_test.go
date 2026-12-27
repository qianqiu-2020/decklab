//go:build decklab_registry_slice && arm64

package stationweb

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func TestMacVersionWithCustomPages(t *testing.T) {
	base, root, pages := t.TempDir(), t.TempDir(), t.TempDir()
	saved, err := json.Marshal(object{"version": 1, "environment": object{"STATIC": pages}})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(base, "web-settings.json"), saved, 0600); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{root, pages} {
		version := "1.2.3"
		if dir == pages {
			version = "0.0.1"
		}
		if err := os.WriteFile(filepath.Join(dir, "installation.json"), []byte(`{"version":"`+version+`"}`), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, load := range []func(string, string) (Config, error){
		ReadConfig, func(base, root string) (Config, error) {
			return ReadMacConfig(base, root, base, filepath.Join(base, "decklab.sock"), nil)
		},
	} {
		cfg, err := load(base, root)
		if err != nil || cfg.StaticRoot != pages || cfg.Version != "1.2.3" || cfg.PackageVersion != "1.2.3" {
			t.Fatal("package identity should belong to the launcher", cfg.StaticRoot, cfg.Version, err)
		}
	}
}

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
