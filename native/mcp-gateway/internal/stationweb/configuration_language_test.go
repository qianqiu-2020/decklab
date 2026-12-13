//go:build decklab_registry_slice

package stationweb

import (
	"os"
	"path/filepath"
	"testing"

	"decklab/mcp-gateway/internal/stationconfig"
)

func TestInstallationLanguageAccess(t *testing.T) {
	t.Setenv("DECKLAB_UI_LANGUAGE", "auto")
	t.Setenv("DECKLAB_BACKEND_URL", "")
	base := t.TempDir()
	write := func(dir, value string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "ui-language.txt"), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want string) {
		t.Helper()
		cfg, err := ReadConfig(base, base, false)
		if err != nil {
			t.Fatal(err)
		}
		s := fixture(t, nil, func(c *Config) { c.Language = cfg.Language })
		r := bearer(request("/api/access", ""), s.admin())
		if got := output(t, call(t, s, r, 200))["default_language"]; got != want {
			t.Fatalf("default_language = %v, want %q", got, want)
		}
	}
	// The Windows installer smoke test starts with this file.
	write(base, "en\r\n")
	check("en")
	if err := os.Remove(filepath.Join(base, "ui-language.txt")); err != nil {
		t.Fatal(err)
	}
	check("")
	write(base, "invalid")
	check("")
	write(base, "en")
	t.Setenv("DECKLAB_UI_LANGUAGE", "zh-CN")
	check("zh-CN")

	// A saved automatic preference overrides the launch environment and
	// follows the effective data directory, not the settings file location.
	active := t.TempDir()
	write(active, "\uFEFFzh-CN\r\n")
	t.Setenv("DECKLAB_UI_LANGUAGE", "en")
	tx, err := stationconfig.Begin(stationconfig.Path(base), "")
	if err != nil {
		t.Fatal(err)
	}
	saved := stationconfig.Clone(tx.Saved)
	env := stationconfig.ObjectAt(saved, "environment")
	env["BASE"], env["UI_LANGUAGE"] = active, "auto"
	err = tx.Commit(saved, nil)
	tx.Close()
	if err != nil {
		t.Fatal(err)
	}
	check("zh-CN")
}
