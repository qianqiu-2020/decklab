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

func TestUpdateInstalledLegacyWebAfterFullUpgrade(t *testing.T) {
	for _, platform := range []string{"linux", "windows"} {
		t.Run(platform, func(t *testing.T) {
			a := updateSlots(t)
			a.platform = platform
			a.identity["station_version"] = "1.19.186"
			record := filepath.Join(t.TempDir(), "installation.json")
			if err := write(record, object{"web_runtime": "go-v1", "driver_files": []string{strings.Repeat("f", 4096)}}); err != nil {
				t.Fatal(err)
			}
			a.native = nativeCapable(filepath.Dir(record), a.identity)
			if !a.native {
				t.Fatal("new station did not advertise native Web")
			}
			sha := digest([]byte("old archive"))
			dir := filepath.Join(a.root, "slots", sha)
			if err := os.Mkdir(dir, 0755); err != nil {
				t.Fatal(err)
			}
			old := a.binding()
			old["station_version"], old["version"], old["archive_sha256"] = "1.19.185", "1.19.185", sha
			old["files"] = object{"index.html": digest([]byte("old page")), "static/app.js": digest([]byte("old script")), "decklab_core/control_server.py": digest([]byte("old service"))}
			if err := write(filepath.Join(dir, webManifest), old); err != nil {
				t.Fatal(err)
			}
			state := object{"active": sha, "previous": nil}
			if err := write(filepath.Join(a.root, "selection.json"), state); err != nil {
				t.Fatal(err)
			}
			if _, err := a.load(sha, true); !errors.Is(err, errVersion) {
				t.Fatal("old binding not rejected", err)
			}
			stock := func() {
				s := &Service{Platform: platform}
				s.selectWeb(a)
				if !s.WebSupported() || s.WebRuntime() != nil || s.WebComponent() != nil || s.StaticRoot() != "" || s.Rollback() != nil || s.EnsureWebRuntime() != nil {
					t.Fatal("expected installed page and installed Web server")
				}
			}
			stock()
			next := a.binding()
			next["version"] = "1.19.187"
			path, hash := updateZip(t, next, map[string]string{"index.html": "new page", "static/app.js": "new script"})
			target, err := a.stage(path, hash, "1.19.187")
			if err != nil {
				t.Fatal(err)
			}
			restored := false
			if err = a.change(state, target, func(item *slot) error {
				if item == target {
					return errReady
				}
				restored = item == nil
				stock()
				return nil
			}); err == nil || !restored {
				t.Fatal("failed switch did not restore installed Web")
			}
			if err = a.change(state, target, func(*slot) error { return nil }); err != nil {
				t.Fatal(err)
			}
			s := &Service{Platform: platform}
			s.selectWeb(a)
			current, err := a.selection()
			if err != nil || current["previous"] != nil || s.WebVersion() != "1.19.187" || s.Rollback()["version"] != "1.19.186" {
				t.Fatal("old service selected as rollback candidate", err)
			}
			if err = a.change(current, nil, func(*slot) error { stock(); return nil }); err != nil {
				t.Fatal(err)
			}
		})
	}
}
