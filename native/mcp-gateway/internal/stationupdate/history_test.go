package stationupdate

import (
	"os"
	"path/filepath"
	"testing"

	"decklab/mcp-gateway/internal/stationrelease"
)

func TestInstalledHistoryOffline(t *testing.T) {
	for _, platform := range []string{"windows", "linux"} {
		root := t.TempDir()
		s := &Service{Platform: platform, Root: root, Version: "1.2.5"}
		doc := filepath.Join(root, "CHANGELOG.md")
		if platform == "linux" {
			s.Root = filepath.Join(root, "lib", "decklab")
			s.localBase = s.Version
			s.Version += "+local.g12345678"
			doc = filepath.Join(root, "share", "doc", "decklab", "CHANGELOG.md")
		}
		if err := os.MkdirAll(filepath.Dir(doc), 0755); err != nil {
			t.Fatal(err)
		}
		raw := []byte("## [1.2.5] - 2026-03-01\n- five\n## [1.2.4] - 2026-02-01\n- four\n## [1.2.3] - 2026-01-10\n- three")
		if err := os.WriteFile(doc, raw, 0644); err != nil {
			t.Fatal(err)
		}
		m, err := s.InstalledHistory("1.2.3")
		if err != nil || m["current"] != "1.2.5" || m["history_complete"] != true || len(m["history"].([]stationrelease.Note)) != 2 || m["package"] != nil {
			t.Fatal(m, err)
		}
		for _, v := range []string{"", "1.2.5", "1.2.6", "../file"} {
			if _, err := s.InstalledHistory(v); err == nil {
				t.Fatal(v)
			}
		}
		if err := os.Remove(doc); err != nil {
			t.Fatal(err)
		}
		if m, err = s.InstalledHistory("1.2.3"); err != nil || m["history_complete"] != false {
			t.Fatal(m, err)
		}
	}
}
