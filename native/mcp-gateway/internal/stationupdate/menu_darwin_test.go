//go:build arm64

package stationupdate

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Sign a temporary copy of an inert system binary. Never open a menu,
// touch a login item or use any files from the user's Applications folder.
func macMenuFixture(t *testing.T, app, version string) macMenuFiles {
	t.Helper()
	meta := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>CFBundleIdentifier</key><string>io.decklab.menu</string>
<key>CFBundleExecutable</key><string>DeckLabMenu</string>
<key>CFBundleShortVersionString</key><string>%[1]s</string>
<key>CFBundleVersion</key><string>%[1]s</string>
<key>CFBundlePackageType</key><string>APPL</string><key>LSUIElement</key><true/>
</dict></plist>`, version)
	program, err := os.ReadFile("/usr/bin/true")
	if err != nil {
		t.Fatal(err)
	}
	macFile(t, app, "Contents/Info.plist", []byte(meta), 0600)
	macFile(t, app, macMenuProgram, program, 0700)
	for _, name := range macMenuNames {
		if strings.HasPrefix(name, "Contents/Resources/") {
			macFile(t, app, name, []byte("fixture"), 0600)
		}
	}
	if output, err := exec.CommandContext(t.Context(), "/usr/bin/codesign", "--force", "--sign", "-", "--timestamp=none", app).CombinedOutput(); err != nil {
		t.Fatal(err, string(output))
	}
	files, err := macReadMenu(t.Context(), app, version, "")
	if err != nil {
		t.Fatal("menu fixture", err)
	}
	return files
}

func macMenuArchive(t *testing.T, files macMenuFiles, edit func(*zip.FileHeader)) []byte {
	t.Helper()
	var buf bytes.Buffer
	writer := zip.NewWriter(&buf)
	for _, name := range macMenuNames {
		header := &zip.FileHeader{Name: "DeckLab.app/" + name, Method: zip.Deflate}
		header.SetMode(macMenuMode(name))
		if name == macMenuProgram && edit != nil {
			edit(header)
		}
		w, err := writer.CreateHeader(header)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(files[name]); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func (h *macHarness) expectMenu(files macMenuFiles, committed bool) macState {
	h.t.Helper()
	current, e := macMenuInventory(h.menuPath())
	state, err := h.load()
	if err != nil || e != nil || current.hash() != files.hash() {
		h.t.Fatal("menu identity", e, err)
	}
	if committed && (state.Menu != files.hash() || state.MenuExecutable != digest(files[macMenuProgram]) ||
		state.PendingMenu != "" || state.Pending.Hash != "" || state.Starting) {
		h.t.Fatal("menu not committed", state)
	}
	return state
}

func TestMacMenuArchive(t *testing.T) {
	files := macMenuFixture(t, filepath.Join(t.TempDir(), "DeckLab.app"), "1.0.0")
	for _, edit := range []func(*zip.FileHeader){
		func(h *zip.FileHeader) { h.Name = "DeckLab.app/../outside" },
		func(h *zip.FileHeader) { h.Name = "DeckLab.app/Contents/Info.plist" },
		func(h *zip.FileHeader) { h.SetMode(os.ModeSymlink | 0755) },
		func(h *zip.FileHeader) { h.SetMode(0644) },
	} {
		raw := macMenuArchive(t, files, edit)
		if err := (macMenuFiles{}).unpack(raw, digest(raw)); !errors.Is(err, errArchive) {
			t.Fatal("unsafe archive", err)
		}
	}
	raw := macMenuArchive(t, files, nil)
	if err := (macMenuFiles{}).unpack(raw, digest(nil)); !errors.Is(err, errArchive) {
		t.Fatal("wrong digest", err)
	}
}

func macMenuUpgrade(t *testing.T) (*macHarness, string, macMenuFiles, macMenuFiles) {
	t.Helper()
	h := newMacHarness(t)
	h.commandTimeout = 20 * time.Second
	h.commandOK(true, macFixture(t, "1.0.0", nil), "install")
	work := t.TempDir()
	root := filepath.Join(work, "DeckLab")
	if err := os.Rename(macFixture(t, "1.0.1", nil), root); err != nil {
		t.Fatal(err)
	}
	first := macMenuFixture(t, h.menuPath(), "1.0.0")
	next := macMenuFixture(t, filepath.Join(work, "DeckLab.app"), "1.0.1")
	return h, root, first, next
}

func TestMacMenuInstallRollback(t *testing.T) {
	h, root, first, next := macMenuUpgrade(t)
	prior := h.expectMenu(first, false).Current
	extra := "Contents/Resources/UserFile"
	macFile(t, h.menuPath(), extra, []byte("untouched"), 0600)
	if _, err := h.call(root, "", "install", "--with-menu"); !errors.Is(err, errMacConflict) || h.stops != 0 {
		t.Fatal("overwrote foreign menu", err)
	}
	if err := os.Remove(filepath.Join(h.menuPath(), extra)); err != nil {
		t.Fatal(err)
	}
	h.refuseBoot = true
	if _, err := h.call(root, "", "install", "--with-menu"); !errors.Is(err, errMacRollback) {
		t.Fatal("startup refusal", err)
	}
	h.expectMenu(first, true)
	h.refuseBoot = false
	h.commandOK(true, h.root, "service", "start")
	h.commandOK(true, root, "install", "--with-menu")
	state := h.expectMenu(next, true)
	if state.PreviousMenu != first.hash() {
		t.Fatal("missing previous menu")
	}
	slot := h.menuSlot(state.Previous)
	macFile(t, slot, extra, []byte("untouched"), 0600)
	stops := h.stops
	if _, err := h.call(h.root, "", "rollback", "--to", prior.Hash); !errors.Is(err, errMacConflict) || h.stops != stops {
		t.Fatal("edited backup", err)
	}
	if err := os.Remove(filepath.Join(slot, extra)); err != nil {
		t.Fatal(err)
	}
	// Simulate a pre-menu supervisor accepting the old journal fields.
	h.launch = func(ctx context.Context, args ...string) error {
		if args[0] == "bootstrap" {
			s, e := h.load()
			if e != nil {
				return e
			}
			s.Menu, s.MenuExecutable, s.PendingMenu, s.PreviousMenu = "", "", "", ""
			if e = h.save(s); e != nil {
				return e
			}
		}
		return h.launchFake(ctx, args...)
	}
	h.commandOK(true, h.root, "rollback", "--to", prior.Hash)
	h.launch = h.launchFake
	if h.expectMenu(first, true).PreviousMenu != next.hash() {
		t.Fatal("legacy rollback lost menu")
	}
	h.commandOK(true, h.root, "rollback", "--to", state.Current.Hash)
	h.expectMenu(next, true)
	h.commandOK(false, h.root, "uninstall", "--yes")
	if _, err := os.Lstat(slot); !os.IsNotExist(err) {
		t.Fatal("backup remained", err)
	}
	h.expectMenu(next, false)
}

func TestMacMenuInterrupted(t *testing.T) {
	h, root, first, next := macMenuUpgrade(t)
	h.commandOK(false, h.root, "service", "stop")
	for _, afterMenu := range []bool{false, true} {
		s := h.expectMenu(first, false)
		err := h.stage(t.Context(), root, "", true, func(b macBundle) (bool, error) {
			if err := h.planMenu(t.Context(), &s, b); err != nil {
				return false, err
			}
			s.Starting = true
			return h.swap(s, b)
		})
		if err != nil {
			t.Fatal(err)
		}
		state := h.expectMenu(first, false)
		if afterMenu {
			if _, err := h.exchangeMenu(state, false); err != nil {
				t.Fatal(err)
			}
			h.expectMenu(next, false)
		}
		err = h.run(t.Context(), func(context.Context, func(string, string)) error {
			t.Fatal("served interrupted install")
			return nil
		})
		if !errors.Is(err, errMacRollback) {
			t.Fatal(err)
		}
		h.expectMenu(first, true)
		if _, err := os.Lstat(h.menuSlot(state.Pending)); !os.IsNotExist(err) {
			t.Fatal("abandoned menu", err)
		}
	}
}

func TestMacMenuOptOut(t *testing.T) {
	h, root, first, next := macMenuUpgrade(t)
	h.commandOK(true, root, "install", "--with-menu")
	state := h.expectMenu(next, true)
	if state.PreviousMenu != first.hash() {
		t.Fatal("missing previous menu")
	}
	if err := os.RemoveAll(h.menuPath()); err != nil {
		t.Fatal(err)
	}
	h.commandOK(true, h.root, "rollback", "--to", state.Previous.Hash)
	for _, p := range []string{h.menuPath(), h.menuSlot(state.Previous)} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Fatal("recreated removed menu or left backup", err)
		}
	}
}

func TestMacMenuAbandonedStage(t *testing.T) {
	h, root, first, next := macMenuUpgrade(t)
	h.commandOK(false, h.root, "service", "stop")
	for _, kind := range []string{"complete", "partial", "edited", "unexpected"} {
		dir, err := os.MkdirTemp(h.apps, ".decklab-")
		if err != nil {
			t.Fatal(err)
		}
		dst := macStage{dir: dir, marker: h.stagePath(), menu: next}
		b, err := dst.directory(root)
		if err != nil {
			t.Fatal(err)
		}
		b.menu = next.hash()
		if err := dst.writeMenu(t.Context(), b); err != nil {
			t.Fatal(err)
		}
		switch kind {
		case "partial":
			if err := os.Remove(filepath.Join(dir+".menu", macMenuProgram)); err != nil {
				t.Fatal(err)
			}
			macFile(t, dir+".menu", ".writing", []byte("partial"), 0600)
		case "edited":
			macFile(t, dir+".menu", "Contents/Info.plist", []byte("edited"), 0600)
		case "unexpected":
			macFile(t, dir+".menu", "user-file", []byte("do not delete"), 0600)
		}
		if err := h.clearStage(); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Lstat(dir + ".menu"); os.IsNotExist(err) != (kind == "complete" || kind == "partial") {
			t.Fatal(kind, err)
		}
		if _, err := os.Lstat(dir); !os.IsNotExist(err) {
			t.Fatal("station copy left behind", kind, err)
		}
		h.expectMenu(first, false)
	}
}

func TestMacMenuChangedWhileStarting(t *testing.T) {
	h, root, first, _ := macMenuUpgrade(t)
	const file = "Contents/Resources/UserFile"
	h.launch = func(ctx context.Context, args ...string) error {
		if args[0] == "bootstrap" {
			macFile(t, h.menuPath(), file, []byte("untouched"), 0600)
		}
		return h.launchFake(ctx, args...)
	}
	if _, err := h.call(root, "", "install", "--with-menu"); !errors.Is(err, errMacRollback) {
		t.Fatal("no rollback after menu conflict", err)
	}
	<-h.done
	h.cancel = nil
	h.launch = h.launchFake
	if line(filepath.Join(h.menuPath(), file)) != "untouched" {
		t.Fatal("overwrote user file")
	}
	if err := os.Remove(filepath.Join(h.menuPath(), file)); err != nil {
		t.Fatal(err)
	}
	h.commandOK(true, h.root, "service", "start")
	h.expect("1.0.0", true)
	h.expectMenu(first, true)
}

func TestMacMenuDMG(t *testing.T) {
	h := newMacHarness(t)
	h.commandTimeout = 30 * time.Second
	community := func(path string) { macFile(t, path, "release-edition.txt", []byte("community"), 0600) }
	old := macFixture(t, "1.0.0", community)
	next := macFixture(t, "1.0.1", community)
	h.commandOK(true, old, "install")
	currentMenu := macMenuFixture(t, h.menuPath(), "1.0.0")
	update := macMenuFixture(t, filepath.Join(t.TempDir(), "DeckLab.app"), "1.0.1")
	for _, kind := range []string{"digest", "version", "valid"} {
		image := macTestImage(t, next, func(contents string, info object) {
			menu := update
			if kind == "version" {
				menu = currentMenu
			}
			raw := macMenuArchive(t, menu, nil)
			macFile(t, contents, "Resources/Menu.zip", raw, 0600)
			info["DeckLabMenuSHA256"] = digest(raw)
			if kind == "digest" {
				info["DeckLabMenuSHA256"] = digest(nil)
			}
		})
		path := filepath.Join(t.TempDir(), "update.dmg")
		if err := os.WriteFile(path, image, 0600); err != nil {
			t.Fatal(err)
		}
		args := []string{"update", "--archive", path, "--sha256", digest(image)}
		if kind == "valid" {
			h.commandOK(true, h.root, args...)
			state := h.expectMenu(update, true)
			h.commandOK(true, h.root, "rollback", "--to", state.Previous.Hash)
			h.expectMenu(currentMenu, true)
			continue
		}
		if _, err := h.call(h.root, "", args...); err == nil || h.stops != 0 || h.leases.Load() != 0 {
			t.Fatal("invalid menu", kind, err)
		}
		h.expectMenu(currentMenu, false)
	}
}
