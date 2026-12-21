//go:build decklab_registry_slice

package stationtitanx

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationaccess"
)

func TestPersonalWorkerCredential(t *testing.T) {
	s, _, cfg := personalSetup(t)
	cfg["node_id"] = "pc-1234"
	cfg["username"], cfg["password"] = "example", "quoted: value"
	mqtt, err := connection(cfg)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.GUI, "edge.yaml")
	if PersonalConfig(path) || PersonalConfig(s.GUI) {
		t.Fatal("accepted missing credential or directory")
	}
	db, err := stationaccess.Open(t.Context(), filepath.Join(s.Base, "agent-grants.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	token, _, err := db.Issue(t.Context(), stationaccess.GrantRequest{Scope: "all", Role: "maintainer"})
	if err != nil {
		t.Fatal(err)
	}
	content := string(edgeConfig(cfg, mqtt, object{"1": "ONE", "12": "TWO"}, token, "http://127.0.0.1:12345"))
	writeFixture(t, path, []byte(content))
	if !PersonalConfig(path) {
		t.Fatal("rejected generated personal credential")
	}
	if runtime.GOOS != "windows" {
		link := filepath.Join(s.Base, "link")
		if err := os.Symlink(path, link); err != nil || PersonalConfig(link) {
			t.Fatal("symlink credential", err)
		}
	}
	for i, invalid := range []string{
		"", "backend: decklab-personal\n", "backend: decklab-personal\n[",
		strings.Replace(content, "decklab-personal", "decklab", 1),
		content + "backend: decklab-personal\n",
		content + "---\nbackend: decklab\n",
		content + "  slot_tokens: {}\n",
		strings.Replace(content, "127.0.0.1", "example.test", 1),
		strings.Replace(content, "12: ", "13: ", 1),
		strings.Replace(content, token, "", 1),
		strings.Replace(content, "decklab-ag-", "decklab-fleet-ag-", 1),
	} {
		writeFixture(t, path, []byte(invalid))
		if PersonalConfig(path) {
			t.Fatalf("accepted invalid credential %d", i)
		}
	}
}
