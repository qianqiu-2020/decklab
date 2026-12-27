package stationupdate

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestMacInterruptedDownload(t *testing.T) {
	m := &macStation{dir: t.TempDir()}
	start := func(version string) string {
		t.Helper()
		dir, err := m.beginDownload(version)
		if err != nil {
			t.Fatal(err)
		}
		return dir
	}
	missing := func(path string) {
		t.Helper()
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("scratch path still present", path, err)
		}
	}
	marker := filepath.Join(m.dir, "download.active")
	other, err := os.MkdirTemp(m.dir, "download-")
	if err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(other, filename("darwin", "", "1.0.1"))
	if err = os.WriteFile(keep, []byte("unrelated"), 0600); err != nil {
		t.Fatal(err)
	}

	// Simulate interruption before writing bytes, during the transfer,
	// and after removing the directory but before unlinking the marker.
	first := start("1.0.1")
	second := start("1.0.1")
	missing(first)
	if err = os.WriteFile(filepath.Join(second, filepath.Base(keep)), []byte("partial"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = m.beginDownload("../1.0.2"); !errors.Is(err, errVersion) {
		t.Fatal(err)
	}
	if !regular(filepath.Join(second, filepath.Base(keep))) {
		t.Fatal("bad version triggered cleanup")
	}
	third := start("1.0.2")
	missing(second)
	if err = os.Remove(third); err != nil {
		t.Fatal(err)
	}
	if err = m.discardDownload(); err != nil {
		t.Fatal(err)
	}
	missing(marker)
	if got, err := os.ReadFile(keep); err != nil || string(got) != "unrelated" {
		t.Fatal("untracked download changed", err)
	}
}

func TestMacDownloadPreservesUnexpectedFiles(t *testing.T) {
	for _, name := range []string{"foreign", "extra", "invalid-slot", "wrong-version", "subdir", "directory-link", "package-link", "hardlink", "marker-link", "public-marker"} {
		t.Run(name, func(t *testing.T) {
			m := &macStation{dir: t.TempDir()}
			slot, err := m.beginDownload("1.0.1")
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			must(err)
			marker := filepath.Join(m.dir, "download.active")
			target := filepath.Join(slot, filename("darwin", "", "1.0.1"))
			other := t.TempDir()
			keep := filepath.Join(other, filepath.Base(target))
			must(os.WriteFile(keep, []byte("keep"), 0600))
			switch name {
			case "extra":
				must(os.WriteFile(target, []byte("intact"), 0600))
				must(os.WriteFile(filepath.Join(slot, "unexpected"), []byte("unrelated"), 0600))
			case "foreign":
				target = filepath.Join(slot, "other")
				must(os.WriteFile(target, []byte("unrelated"), 0600))
			case "invalid-slot":
				must(os.WriteFile(marker, []byte("../download-123\n1.0.1"), 0600))
			case "wrong-version":
				must(os.WriteFile(marker, []byte(filepath.Base(slot)+"\n../1.0.1"), 0600))
			case "subdir":
				must(os.Mkdir(target, 0700))
			case "directory-link":
				must(os.Remove(slot))
				must(os.Symlink(other, slot))
			case "package-link":
				must(os.Symlink(keep, target))
			case "hardlink":
				must(os.Link(keep, target))
			case "marker-link":
				must(os.Remove(marker))
				must(os.Symlink(keep, marker))
			case "public-marker":
				must(os.Chmod(marker, 0644))
			}
			if _, err = m.beginDownload("1.0.2"); err == nil {
				t.Fatal("unexpected scratch state accepted")
			}
			if data, err := os.ReadFile(keep); err != nil || string(data) != "keep" {
				t.Fatal("unrelated data lost", err)
			}
			if _, err = os.Lstat(marker); err != nil {
				t.Fatal(err)
			}
			if name == "extra" || name == "foreign" || name == "package-link" || name == "subdir" || name == "hardlink" {
				if _, err = os.Lstat(target); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestMacUninstallInterruptedDownload(t *testing.T) {
	h := newMacHarness(t)
	h.commandOK(true, macFixture(t, "1.0.0", nil), "install")
	dir, err := h.beginDownload("1.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, filename("darwin", "", "1.0.1")), []byte("partial"), 0600); err != nil {
		t.Fatal(err)
	}
	h.commandOK(false, h.root, "uninstall", "--yes")
	for _, p := range []string{dir, filepath.Join(h.dir, "download.active")} {
		if _, err = os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("uninstall left scratch files", p, err)
		}
	}
}
