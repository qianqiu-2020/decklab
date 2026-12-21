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
	for _, name := range []string{"static/station-3d.js", "static/wiring/u4-rack.glb",
		"static/wiring/u4f-rack.jpg", "static/wiring/u4f-assembly.jpg", "static/wiring/u4f-kit.3mf",
		"static/wiring/u4f-lite.3mf", "static/wiring/u4f-lite-assembly.jpg", "static/wiring/u4f-ports.jpg"} {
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
		if strings.HasSuffix(name, ".3mf") {
			want := `attachment; filename="DeckLab-U4F.3mf"`
			if strings.HasSuffix(name, "u4f-lite.3mf") {
				want = `attachment; filename="DeckLab-U4F-Lite.3mf"`
			}
			if rec.Header().Get("Content-Type") != "model/3mf" || rec.Header().Get("Content-Disposition") != want {
				t.Fatalf("%s: unexpected kit download headers %v", name, rec.Header())
			}
		}
	}
}
