package stationupdate

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"decklab/mcp-gateway/internal/stationowner"
)

func TestMacInterruptedStage(t *testing.T) {
	src := macFixture(t, "1.0.0", nil)
	for _, tc := range []string{"all", "missing", "writing", "modified", "unlisted", "tampered", "replaced", "empty", "unexpected", "protected", "pending", "adopted", "foreign", "hardlink", "symlink", "partial-complete", "marker", "location"} {
		t.Run(tc, func(t *testing.T) {
			h := newMacHarness(t)
			must := func(e error) {
				t.Helper()
				if e != nil {
					t.Fatal(e)
				}
			}
			must(h.prepare())
			dir, err := os.MkdirTemp(h.apps, ".decklab-")
			must(err)
			copy, err := (macStage{dir: dir, marker: h.stagePath()}).directory(src)
			must(err)
			other, err := os.MkdirTemp(h.apps, ".decklab-")
			must(err)
			foreign := filepath.Join(other, "user")
			must(os.WriteFile(foreign, []byte("intact"), 0600))
			slot := filepath.Base(dir)
			exe := filepath.Join(dir, "decklab")
			writing := filepath.Join(dir, macWriting(slot))
			discard := tc == "all" || tc == "missing" || tc == "writing" || tc == "empty"
			refused := tc == "marker" || tc == "location"
			switch tc {
			case "missing", "writing", "hardlink", "symlink":
				must(os.Remove(exe))
				switch tc {
				case "writing":
					must(os.WriteFile(writing, []byte("first bytes"), 0600))
				case "hardlink":
					must(os.Link(foreign, writing))
				case "symlink":
					must(os.Symlink(foreign, writing))
				}
				if _, err := macDirectory(dir, ""); err == nil {
					t.Fatal("incomplete staging tree was considered a distribution")
				}
			case "replaced":
				must(os.Rename(dir, dir+".moved"))
				must(os.Mkdir(dir, 0700))
				_, err := macDirectory(src, dir)
				must(err)
			case "empty", "unexpected":
				children, e := os.ReadDir(dir)
				must(e)
				for _, d := range children {
					must(os.RemoveAll(filepath.Join(dir, d.Name())))
				}
				must((macStage{dir: dir, marker: h.stagePath()}).record(""))
				if tc == "unexpected" {
					must(os.WriteFile(exe, []byte("user"), 0600))
				}
			case "modified":
				must(os.WriteFile(exe, []byte("changed"), 0700))
			case "unlisted":
				must(os.WriteFile(filepath.Join(dir, "notes"), []byte("new"), 0600))
			case "partial-complete":
				must(os.WriteFile(writing, []byte("not scratch"), 0600))
			case "tampered":
				b, err := os.ReadFile(filepath.Join(dir, macManifest))
				must(err)
				must(os.WriteFile(filepath.Join(dir, macManifest), append(b, '\n'), 0600))
			case "protected", "pending", "adopted":
				cur := copy.ref()
				cur.Slot = filepath.Base(h.root)
				state := macState{Current: cur}
				switch tc {
				case "protected":
					state.Previous = copy.ref()
				case "pending":
					state.Pending = copy.ref()
					state.Operation = "install"
				case "adopted":
					must(os.Rename(dir, h.root))
					dir = h.root
				}
				must(h.save(state))
			case "foreign":
				must(os.RemoveAll(dir))
				must(os.Symlink(other, dir))
			case "marker":
				must(os.Chmod(h.stagePath(), 0666))
			case "location":
				must(stationowner.ReplacePrivate(h.stagePath(), []byte("../"+slot+"\n"+copy.hash), nil))
			}
			err = h.clearStage()
			if (err != nil) != refused {
				t.Fatal("journal", err)
			}
			if _, err = os.Lstat(dir); errors.Is(err, os.ErrNotExist) != discard {
				t.Fatal("unexpected stage retention", err)
			}
			if b, err := os.ReadFile(foreign); err != nil || string(b) != "intact" {
				t.Fatal("untracked folder changed", err)
			}
			if _, err := os.Lstat(h.stagePath()); (err == nil) != refused {
				t.Fatal("stale marker", err)
			}
		})
	}
}

func TestMacVerifiedDescriptor(t *testing.T) {
	dir := t.TempDir()
	data := []byte("zip")
	src := filepath.Join(dir, "source")
	if err := os.WriteFile(src, data, 0600); err != nil {
		t.Fatal(err)
	}
	f, err := verified(src, digest(data), dir, 512)
	if err != nil {
		t.Fatal(err)
	}
	defer discard(f)
	if _, err := os.Lstat(f.Name()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("temporary ZIP still named", err)
	}
	b := make([]byte, len(data))
	if _, err = f.ReadAt(b, 0); err != nil || string(b) != string(data) {
		t.Fatal("open descriptor", err)
	}
}
