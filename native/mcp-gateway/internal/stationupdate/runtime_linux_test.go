package stationupdate

import (
	"os"
	"path/filepath"
	"testing"
)

func TestUpdateRuntimeRejectsWrongProgram(t *testing.T) {
	a := updateSlots(t)
	a.native = true
	m := a.binding()
	m["version"] = "1.2.4"
	path, sha := updateZip(t, m, map[string]string{"index.html": "page", "static/app.js": "app", runtimeName(a.platform): "not a program"})
	if _, e := a.stage(path, sha, "1.2.4"); e == nil {
		t.Fatal("non-executable Web runtime accepted")
	}
	entries, e := os.ReadDir(filepath.Join(a.root, "slots"))
	if e != nil || len(entries) != 0 {
		t.Fatal("retained unverified executable")
	}
}
func TestUpdateRuntimeVerifiedSelection(t *testing.T) {
	fixture := os.Getenv("DECKLAB_TEST_WEB_RUNTIME")
	if fixture == "" {
		t.Skip("requires local native Web fixture")
	}
	b, e := os.ReadFile(fixture)
	if e != nil {
		t.Fatal(e)
	}
	if nativeWeb(fixture, "windows") == nil {
		t.Fatal("accepted wrong target platform")
	}
	a := updateSlots(t)
	a.native = true
	m := a.binding()
	m["version"] = "1.2.4"
	path, sha := updateZip(t, m, map[string]string{"index.html": "page", "static/app.js": "app", runtimeName(a.platform): string(b)})
	static := false
	if _, e = a.stageBound(path, sha, "1.2.4", &static); e == nil {
		t.Fatal("unexpected code in static release")
	}
	target, e := a.stage(path, sha, "1.2.4")
	if e != nil {
		t.Fatal(e)
	}
	s := Service{Platform: a.platform, assets: a, active: target}
	if s.WebRuntime() != digest(b) {
		t.Fatal("runtime digest")
	}
	name, e := s.SelectedRuntime()
	if privileged() {
		if e == nil || name != "" {
			t.Fatal("privileged selection")
		}
		return
	}
	if e != nil || name != filepath.Join(target.path, runtimeName(a.platform)) {
		t.Fatal("unexpected selected path", e)
	}
	if e = os.Chmod(name, 0666); e != nil {
		t.Fatal(e)
	}
	if _, e = a.load(sha, true); e == nil {
		t.Fatal("writable binary accepted")
	}
}

func TestUpdatePackedWebArchive(t *testing.T) {
	root := os.Getenv("DECKLAB_TEST_WEB_COMPONENT")
	if root == "" {
		t.Skip("requires locally packaged native Web fixture")
	}
	required := map[string]bool{}
	for name := range readObject(filepath.Join(root, "required.json"), 1<<20) {
		required[name] = true
	}
	meta := readObject(filepath.Join(root, "component.json"), 4096)
	archive, sha := filepath.Join(root, "component.zip"), get(meta, "sha256")
	if meta["runtime"] != true {
		t.Fatal("expected native runtime")
	}
	installation := filepath.Join(root, "station")
	if meta["component"] == "linux-web-assets" {
		result, e := VerifyWebArchive(installation, archive, sha, required)
		if e != nil || result["runtime"] != true || result["version"] != meta["version"] {
			t.Fatal(result, e)
		}
		return
	}
	identity, e := Compatibility(installation, "windows")
	if e != nil {
		t.Fatal(e)
	}
	a := &slots{root: filepath.Join(t.TempDir(), "DeckLab", "windows"), platform: "windows", installation: installation, identity: identity, required: required, owner: os.Getuid(), native: nativeCapable(installation, identity)}
	lock, e := a.initialize()
	if e != nil {
		t.Fatal(e)
	}
	defer lock.Close()
	target, e := a.stage(archive, sha, get(meta, "version"))
	if e != nil || target.runtimeHash() == nil {
		t.Fatal("Windows cross-staging failed", e)
	}
}
