package stationcases

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCaseCredentials(t *testing.T) {
	for _, origin := range []string{"http://example.test", "https://user@example.test", "https://example.test/path", "https://example.test:65536", "https://example.test?x=1", "https://example.test#fragment"} {
		if _, e := NewPersonal(origin, "sample"); e == nil {
			t.Fatal("invalid origin")
		}
	}
	for _, token := range []string{"", "x\n", "x\r\nexample", "Ω", strings.Repeat("a", 4097)} {
		if _, e := NewPersonal("https://example.test", token); e == nil {
			t.Fatal("invalid credential accepted")
		}
	}

	p, e := NewPersonal("https://example.test", "sample")
	alias, err := NewPersonal("https://EXAMPLE.test:443/", "replacement")
	if e != nil || err != nil || alias.Fingerprint() != p.Fingerprint() {
		t.Fatal("rotating a token changed the platform identity")
	}
}

func TestNoLegacyStationFallback(t *testing.T) {
	base := t.TempDir()
	paths := LocalPaths(base)
	if err := os.Mkdir(paths.GUI, 0700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{
		"titanx.json":        `{"node_id":"old","lab_id":2,"api_url":"https://example.test","api_token":"old"}`,
		"titanx-boards.json": `{"boards":{"1":{"serial":"OTHER"}}}`,
		"token":              "old",
	} {
		if err := os.WriteFile(filepath.Join(paths.GUI, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("DECKLAB_TEST_PLATFORM_TOKEN_FILE", filepath.Join(paths.GUI, "token"))
	t.Setenv("DECKLAB_TEST_PLATFORM_URL", "https://example.test")
	if p, err := paths.Configured(); p != nil || err != nil {
		t.Fatal("legacy profile activated", err)
	}
	var e error
	personal := []byte(`{"mode":"personal","node_id":"pc-test","slots":{"1":"ONE"},"api_url":"https://example.test","broker":"ssl://example.test:8883","mcp_token":"example-mcp","agent_key":"example-node"}`)
	if e = os.WriteFile(paths.PersonalPath(), personal, 0600); e != nil {
		t.Fatal(e)
	}
	if p, e := paths.Configured(); e != nil || p == nil || p.token != "example-mcp" {
		t.Fatal("personal profile did not take precedence", e)
	}
	if e = os.WriteFile(paths.PersonalPath(), []byte("{}"), 0600); e != nil {
		t.Fatal(e)
	}
	if p, e := paths.Configured(); e == nil || p != nil {
		t.Fatal("malformed personal profile fell back to laboratory credentials")
	}
	if e = os.Remove(paths.PersonalPath()); e != nil {
		t.Fatal(e)
	}
	if p, e := paths.Configured(); e != nil || p != nil {
		t.Fatal("laboratory credentials restored on disconnect", e)
	}
}
func TestBrowseRejectsRetiredViews(t *testing.T) {
	p, err := NewPersonal("https://example.test", "sample")
	if err != nil {
		t.Fatal(err)
	}
	for _, view := range []string{"groups", "members", "retry"} {
		if _, err := p.Browse(t.Context(), map[string][]string{"view": {view}}); err == nil {
			t.Fatal(view)
		}
	}
}
