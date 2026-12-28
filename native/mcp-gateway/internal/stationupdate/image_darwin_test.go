//go:build arm64

package stationupdate

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// Deliberately omit the installer binary. An update must only read its
// property list and the checked ZIP, even with no desktop session available.
func macTestImage(t *testing.T, root string, change func(string, object)) []byte {
	t.Helper()
	stage := t.TempDir()
	contents := filepath.Join(stage, "Install DeckLab.app", "Contents")
	b, err := macDirectory(root, "")
	if err != nil {
		t.Fatal(err)
	}
	zip := macZip(t, root)
	macFile(t, contents, "Resources/DeckLab.zip", zip, 0600)
	info := object{
		"CFBundleIdentifier": "io.decklab.installer", "CFBundleExecutable": "DeckLabInstaller", "CFBundlePackageType": "APPL",
		"CFBundleShortVersionString": b.version, "CFBundleVersion": b.version, "DeckLabManifestSHA256": b.hash,
		"DeckLabEdition": line(filepath.Join(root, "release-edition.txt")), "DeckLabArchiveSHA256": digest(zip),
	}
	if change != nil {
		change(contents, info)
	}
	raw, err := json.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	macFile(t, contents, "Info.plist", raw, 0600)
	path := filepath.Join(t.TempDir(), "test.dmg")
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, "/usr/bin/hdiutil", "create", "-srcfolder", stage, "-fs", "HFS+", "-layout", "NONE", "-volname", "DeckLab", "-nospotlight", "-format", "UDZO", "-o", path)
	if out, err := command.CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestMacImageValidation(t *testing.T) {
	h := newMacHarness(t)
	if err := h.prepare(); err != nil {
		t.Fatal(err)
	}
	first := macFixture(t, "1.0.0", func(root string) { macFile(t, root, "release-edition.txt", []byte("community"), 0600) })
	good := macTestImage(t, first, nil)
	image := filepath.Join(t.TempDir(), "test.DMG")
	test := func(ctx context.Context, data []byte, sha string, want error) {
		t.Helper()
		if err := os.WriteFile(image, data, 0600); err != nil {
			t.Fatal(err)
		}
		called := false
		err := h.stage(ctx, image, sha, false, func(macBundle) (bool, error) { called = true; return false, nil })
		if !errors.Is(err, want) || called != (want == nil) {
			t.Fatal("verification", err, called)
		}
		if _, err = os.Lstat(h.stagePath()); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("active stage left behind", err)
		}
		if files, e := os.ReadDir(h.apps); e != nil || len(files) > 0 {
			t.Fatal("mount or extracted files left behind", files, e)
		}
	}
	test(t.Context(), good, digest(good), nil)
	test(t.Context(), good, digest(nil), errArchive)
	bad := []byte("not a disk image")
	test(t.Context(), bad, digest(bad), errArchive)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	test(ctx, good, digest(good), context.Canceled)
	for _, tc := range []struct {
		name   string
		change func(string, object)
		want   error
	}{
		{"zip", func(_ string, info object) { info["DeckLabArchiveSHA256"] = digest(nil) }, errArchive},
		{"wrong-manifest", func(_ string, info object) { info["DeckLabManifestSHA256"] = digest(nil) }, errVersion},
		{"wrong-edition", func(_ string, info object) { info["DeckLabEdition"] = "internal" }, errVersion},
		{"linked-resources", func(root string, _ object) {
			if err := os.Rename(filepath.Join(root, "Resources"), filepath.Join(root, "other")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("other", filepath.Join(root, "Resources")); err != nil {
				t.Fatal(err)
			}
		}, errArchive},
	} {
		data := macTestImage(t, first, tc.change)
		t.Log(tc.name)
		test(t.Context(), data, digest(data), tc.want)
	}
}

func TestMacUpdateParent(t *testing.T) {
	mux := http.NewServeMux()
	server := httptest.NewTLSServer(mux)
	defer server.Close()
	const base = "/repository/test/releases"
	parent := server.URL + base
	bundle := func(version, url string) string {
		return macTeamFixture(t, version, func(root string) { macTestChannel(t, root, url, server.Certificate().Raw) })
	}
	h := newMacHarness(t)
	h.commandTimeout = 15 * time.Second
	old := bundle("1.0.0", parent+"/macos")
	next := bundle("1.0.1", parent)
	// Even if the old feed advertises the new package, a download or
	// prefetch must not be mistaken for a manual install of a new source.
	name := filename("darwin", "", "1.0.1")
	payload := macTestImage(t, next, nil)
	mux.HandleFunc(base+"/macos/latest.json", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(object{"schema": 1, "edition": "internal", "version": "1.0.1", "packages": object{
			"darwin": object{"name": name, "size": len(payload), "sha256": digest(payload)},
		}})
	})
	mux.HandleFunc(base+"/macos/v1.0.1/"+name, func(w http.ResponseWriter, r *http.Request) {
		w.Write(payload)
	})
	h.commandOK(true, old, "install")
	previous := get(h.expect("1.0.0", true), "manifest_sha256")
	if _, err := h.call(next, "n\n", "install", "--confirm"); err != nil {
		t.Fatal(err)
	}
	for _, src := range []string{bundle("1.0.0", parent), bundle("1.0.1", parent+"/other"), bundle("1.0.1", parent+"/macos/macos")} {
		if _, err := h.call(src, "", "install"); !errors.Is(err, errVersion) {
			t.Fatal("unexpected channel change", err)
		}
	}
	if _, err := h.call(h.root, "", h.writeZip(next)...); !errors.Is(err, errVersion) {
		t.Fatal("changed channel via archive", err)
	}
	for _, args := range [][]string{{"update", "--prepare", "1.0.1"}, {"update", "1.0.1"}} {
		if _, err := h.call(h.root, "", args...); !errors.Is(err, errVersion) {
			t.Fatal("changed channel via download", args, err)
		}
		h.expect("1.0.0", true)
	}
	if h.stops != 0 || h.leases.Load() != 0 {
		t.Fatal("interrupted running service")
	}
	h.commandOK(true, next, "install", "--confirm")
	h.expect("1.0.1", true)
	if _, err := h.call(old, "", "install"); !errors.Is(err, errVersion) {
		t.Fatal("accepted unrecorded rollback", err)
	}
	h.commandOK(true, h.root, "rollback", "--to", previous)
	h.expect("1.0.0", true)
	h.commandOK(true, next, "install")
	h.expect("1.0.1", true)
	h.commandOK(false, h.root, "uninstall", "--yes")
}

func TestMacInterruptedImage(t *testing.T) {
	h := newMacHarness(t)
	first := macFixture(t, "1.0.0", func(root string) { macFile(t, root, "release-edition.txt", []byte("community"), 0600) })
	h.commandOK(true, first, "install")
	h.commandOK(false, h.root, "service", "stop")
	// Model an updater that died after the OS mounted the image, before
	// it received a device number. Recovery must also handle an older
	// download left by a ZIP-only client.
	dir, err := os.MkdirTemp(h.apps, ".decklab-")
	if err != nil {
		t.Fatal(err)
	}
	stage := macStage{dir: dir, marker: h.stagePath()}
	if err := stage.record("dmg"); err != nil {
		t.Fatal(err)
	}
	download, err := h.beginDownload("1.0.1")
	if err != nil {
		t.Fatal(err)
	}
	macFile(t, download, "decklab-1.0.1-macos-arm64-complete.zip", []byte("partial"), 0600)
	macFile(t, dir, "update.dmg", macTestImage(t, first, nil), 0600)
	mount := filepath.Join(dir, "volume")
	if err := os.Mkdir(mount, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := macDiskInfo(t.Context(), "attach", "-readonly", "-noautoopen", "-nobrowse", "-mountpoint", mount, filepath.Join(dir, "update.dmg")); err != nil {
		t.Fatal(err)
	}
	image := filepath.Join(dir, "update.dmg")
	t.Cleanup(func() {
		_ = os.Chmod(image, 0600)
		_ = stage.clearImage()
	})
	// Changed permissions make the image untrusted. Leave its mount and
	// journal alone until the user repairs it and restarts the station.
	if err := os.Chmod(image, 0644); err != nil {
		t.Fatal(err)
	}
	if err := h.clearStage(); !errors.Is(err, errMacImageCleanup) {
		t.Fatal("accepted publicly readable image", err)
	}
	if !regular(filepath.Join(mount, "Install DeckLab.app", "Contents", "Info.plist")) {
		t.Fatal("unverified mount ejected")
	}
	if err := os.Chmod(image, 0600); err != nil {
		t.Fatal(err)
	}
	if err := h.run(t.Context(), func(context.Context, func(string, string)) error { return nil }); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{dir, h.stagePath(), download, filepath.Join(h.dir, "download.active")} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("left behind", path, err)
		}
	}
	h.commandOK(false, h.root, "uninstall", "--yes")
}
