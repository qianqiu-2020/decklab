package stationupdate

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func updateZip(t *testing.T, manifest object, contents map[string]string) (string, string) {
	t.Helper()
	var buf bytes.Buffer
	writer := zip.NewWriter(&buf)
	add := func(name, text string) {
		entry, e := writer.Create(name)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = io.WriteString(entry, text); e != nil {
			t.Fatal(e)
		}
	}
	files := object{}
	for name, data := range contents {
		add(name, data)
		files[name] = digest([]byte(data))
	}
	manifest["files"] = files
	raw, _ := json.Marshal(manifest)
	add(webManifest, string(raw))
	if e := writer.Close(); e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(t.TempDir(), "assets.zip")
	if e := os.WriteFile(path, buf.Bytes(), 0600); e != nil {
		t.Fatal(e)
	}
	return path, digest(buf.Bytes())
}
func updateSlots(t *testing.T) *slots {
	t.Helper()
	a := &slots{root: filepath.Join(t.TempDir(), "web-assets"), platform: "linux", owner: os.Getuid(), required: map[string]bool{"index.html": true, "static/app.js": true}, identity: object{"edition": "community", "station_version": "1.2.3", "collector_build_id": strings.Repeat("a", 64), "agent_build_id": strings.Repeat("b", 64)}}
	lock, e := a.initialize()
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { lock.Close() })
	if other, e := a.initialize(); e == nil {
		other.Close()
		t.Fatal("parallel update lock")
	}
	return a
}
func TestUpdateWebStageRollback(t *testing.T) {
	a := updateSlots(t)
	stage := func(version string) *slot {
		m := a.binding()
		m["version"] = version
		path, sha := updateZip(t, m, map[string]string{"index.html": version, "static/app.js": "example"})
		item, e := a.stage(path, sha, version)
		if e != nil {
			t.Fatal(e)
		}
		return item
	}
	first, next := stage("1.2.4"), stage("1.2.5")
	noop := func(*slot) error { return nil }
	before, e := a.selection()
	if e != nil || a.change(before, first, noop) != nil {
		t.Fatal("first activation", e)
	}
	state, e := a.selection()
	offer := a.offer(state)
	if e != nil || offer["version"] != "1.2.3" || !digestPattern.MatchString(get(offer, "token")) {
		t.Fatal("no base rollback")
	}
	calls := 0
	e = a.change(state, next, func(observed *slot) error {
		calls++
		if observed == next {
			return errReady
		}
		if observed.sha != first.sha {
			t.Fatal("rollback identity changed")
		}
		return nil
	})
	restored, e2 := a.selection()
	if e == nil || e2 != nil || calls != 2 || restored["active"] != first.sha || a.offer(restored)["token"] != offer["token"] {
		t.Fatal("failed activation not restored")
	}
	if e = a.change(restored, next, noop); e != nil {
		t.Fatal(e)
	}
	service := Service{assets: a, active: next}
	rollback := service.Rollback()
	if rollback["version"] != first.version || rollback["token"] == offer["token"] {
		t.Fatal("stale offer")
	}
	service.active = first
	if service.Rollback() != nil {
		t.Fatal("stale process offered rollback")
	}
	if e = os.WriteFile(filepath.Join(next.path, "index.html"), []byte("changed"), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e = a.load(next.sha, true); !errors.Is(e, errArchive) {
		t.Fatal("tamper undetected")
	}
	if os.Chmod(first.path, 0777) != nil {
		t.Fatal("chmod")
	}
	if _, e = a.load(first.sha, true); !errors.Is(e, errSlot) {
		t.Fatal("unsafe slot accepted")
	}
}
func TestUpdateWebRejectsUntrustedArchive(t *testing.T) {
	a := updateSlots(t)
	for _, trial := range []string{"old", "version", "path", "runtime", "missing", "edition", "digest", "name"} {
		m := a.binding()
		m["version"] = "1.2.4"
		contents := map[string]string{"index.html": "a", "static/app.js": "b"}
		switch trial {
		case "old":
			m["version"] = "1.2.2"
		case "version":
			m["version"] = "1.2.5"
		case "path":
			contents["../outside"] = "bad"
		case "name":
			contents["STATIC/app.js"] = "bad"
		case "runtime":
			contents["decklab_core/control_server.py"] = "legacy"
		case "missing":
			delete(contents, "index.html")
		case "edition":
			m["edition"] = "internal"
		}
		path, sha := updateZip(t, m, contents)
		if trial == "digest" {
			sha = strings.Repeat("0", 64)
		}
		if _, e := a.stage(path, sha, "1.2.4"); e == nil || trial == "runtime" && !errors.Is(e, errRuntime) {
			t.Fatal(trial, e)
		}
	}
	entries, e := os.ReadDir(filepath.Join(a.root, "slots"))
	if e != nil || len(entries) > 0 {
		t.Fatal("retained rejected slot")
	}
	if os.Symlink(filepath.Join(a.root, "missing"), filepath.Join(a.root, "selection.json")) != nil {
		t.Fatal("symlink fixture")
	}
	if _, e = a.selection(); e == nil {
		t.Fatal("followed selection symlink")
	}
}
