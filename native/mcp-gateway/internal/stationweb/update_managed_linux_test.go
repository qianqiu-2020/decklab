//go:build decklab_registry_slice

package stationweb

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"decklab/mcp-gateway/internal/stationdb"
)

func TestManagedHTTPSUpdateIndex(t *testing.T) {
	t.Setenv("DECKLAB_FLEET_CENTER_URL", "")
	t.Setenv("DECKLAB_FLEET_CENTER_CA", "")
	dir := t.TempDir()
	// Use the persisted self-enrollment marker and a local test origin.
	// No center, certificate fetch or remote dispatch is configured.
	db, err := stationdb.OpenFleet(t.Context(), filepath.Join(dir, "fleet-node.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec("INSERT INTO settings VALUES(1,?)", `{"self_enrolled":true}`)
	db.Close()
	if err != nil {
		t.Fatal(err)
	}
	const origin = "https://station.example.test"
	s := fixture(t, nil, func(c *Config) {
		c.StaticRoot = dir
		c.ManagedOrigins = []string{origin}
		c.HTTPS = object{"state": "active", "port": 443}
		c.Fleet, err = OpenFleet(t.Context(), dir, dir, *c)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Fleet.Close() })
	})

	for _, path := range []string{"/", "/index.html", "/login"} {
		r := bearer(request(path, ""), s.admin())
		if w := call(t, s, r, http.StatusSeeOther); w.Header().Get("Location") != origin+path {
			t.Fatal("managed HTTPS redirect changed")
		}
	}
	for _, page := range []string{"original", "candidate", "original"} {
		if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(page), 0600); err != nil {
			t.Fatal(err)
		}
		r := request("/index.html", "")
		r.Method = http.MethodHead
		r.Header.Set("Accept-Encoding", "identity")
		call(t, s, r, http.StatusUnauthorized)
		w := call(t, s, bearer(r, s.admin()), http.StatusOK)
		expected := fmt.Sprintf(`W/"%x-identity"`, sha256.Sum256([]byte(page)))
		if w.Body.Len() != 0 || w.Header().Get("ETag") != expected || w.Header().Get("Content-Length") != fmt.Sprint(len(page)) {
			t.Fatal("authenticated index metadata does not match the selected page")
		}
	}
}
