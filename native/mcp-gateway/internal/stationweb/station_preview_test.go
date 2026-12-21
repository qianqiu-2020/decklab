//go:build decklab_registry_slice

package stationweb

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWiringPreviewAssets(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "static", "wiring"), 0755); err != nil {
		t.Fatal(err)
	}
	var cache assetCache
	cache.init(root)
	for name, filename := range map[string]string{
		"static/station-3d.js":                "",
		"static/wiring/u4-rack.glb":           "",
		"static/wiring/u4f-rack.jpg":          "",
		"static/wiring/u4f-lite-k1.jpg":       "",
		"static/wiring/u4f-assembly.jpg":      "",
		"static/wiring/u4f-lite-assembly.jpg": "",
		"static/wiring/u4f-ports.jpg":         "",
		"static/wiring/u4f-kit.3mf":           "DeckLab-U4F.3mf",
		"static/wiring/u4f-lite.3mf":          "DeckLab-U4F-Lite.3mf",
		"static/wiring/u4f-tray.3mf":          "DeckLab-U4F-Tray.3mf",
		"static/wiring/u4f-left.3mf":          "DeckLab-U4F-Left.3mf",
		"static/wiring/u4f-lite-left.3mf":     "DeckLab-U4F-Lite-Left.3mf",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(name), 0644); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodGet, "/"+name, nil)
		rec := httptest.NewRecorder()
		cache.serve(rec, req, root)
		if rec.Code != http.StatusOK || rec.Body.String() != name {
			t.Fatalf("%s: status %d, body %q", name, rec.Code, rec.Body.String())
		}
		if strings.HasSuffix(name, ".js") && !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/javascript") {
			t.Fatal("preview script must load as an ES module")
		}
		if filename != "" {
			want := `attachment; filename="` + filename + `"`
			if rec.Header().Get("Content-Type") != "model/3mf" || rec.Header().Get("Content-Disposition") != want {
				t.Fatalf("%s: unexpected kit download headers %v", name, rec.Header())
			}
		}
	}
	for _, name := range []string{"original.step", "original.3mf", "unlisted.glb", "u4f-lite-k1.3mf", "u4f-k1-tray.3mf"} {
		if err := os.WriteFile(filepath.Join(root, "static", "wiring", name), []byte("source"), 0600); err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		cache.serve(rec, httptest.NewRequest(http.MethodGet, "/static/wiring/"+name, nil), root)
		if rec.Code != http.StatusNotFound {
			t.Errorf("unapproved asset served: %s", name)
		}
	}
}
