package stationlog

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRelocationAbortAppendAndRetry(t *testing.T) {
	base := t.TempDir()
	root, e := os.OpenRoot(base)
	if e != nil {
		t.Fatal(e)
	}
	defer root.Close()
	if e := root.Mkdir("pending", 0700); e != nil {
		t.Fatal(e)
	}
	for step, result := range []Outcome{RolledBack, RolledBack, Uncertain, Committed} {
		for _, kind := range []string{"serial", "ssh", "adb"} {
			path := filepath.Join(base, "pending", kind+"-20261001.log")
			if e = os.WriteFile(path, []byte(strings.Repeat(kind, min(step+1, 3))), 0600); e != nil {
				t.Fatal(e)
			}
		}
		move, e := Prepare(root, "board")
		if e != nil {
			t.Fatal(e)
		}
		if e = move.Stage(t.Context(), "pending", "serial-"+strings.Repeat("a", 24)+"-"); e != nil {
			t.Fatal(e)
		}
		if e = move.Finish(result); e != nil {
			t.Fatal(e)
		}
		_, e = root.Stat("pending")
		if (result == Committed) != os.IsNotExist(e) {
			t.Fatal("source history mismatch")
		}
		files, e := os.ReadDir(filepath.Join(base, "board"))
		if e != nil {
			t.Fatal(e)
		}
		if result == RolledBack {
			if len(files) != 0 {
				t.Fatal("aborted archive copy survived")
			}
			continue
		}
		if len(files) != 3 {
			t.Fatal("duplicate or missing log")
		}
		for _, f := range files {
			raw, e := os.ReadFile(filepath.Join(base, "board", f.Name()))
			if e != nil || string(raw) != strings.Repeat(Kind(f.Name()), 3) {
				t.Fatal("log changed kind")
			}
		}
	}
}
func TestRelocationCollisionAndExternalChange(t *testing.T) {
	base := t.TempDir()
	root, e := os.OpenRoot(base)
	if e != nil {
		t.Fatal(e)
	}
	defer root.Close()
	for i := 0; i < 3; i++ {
		if e = root.Mkdir("source", 0700); e != nil {
			t.Fatal(e)
		}
		if e = os.WriteFile(filepath.Join(base, "source", "ssh-20261001.log"), []byte(fmt.Sprint(i)), 0600); e != nil {
			t.Fatal(e)
		}
		m, e := Prepare(root, "target")
		if e != nil {
			t.Fatal(e)
		}
		if e = m.Stage(t.Context(), "source", ""); e != nil {
			t.Fatal(e)
		}
		if e = m.Finish(Committed); e != nil {
			t.Fatal(e)
		}
	}
	files, e := os.ReadDir(filepath.Join(base, "target"))
	if e != nil || len(files) != 3 {
		t.Fatal("lost colliding file")
	}
	for _, f := range files {
		if Kind(f.Name()) != "ssh" {
			t.Fatal("SSH log classified as serial")
		}
	}
	if e = os.WriteFile(filepath.Join(base, "occupied"), []byte("abc"), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e = Prepare(root, "occupied"); e == nil {
		t.Fatal("accepted non-directory")
	}
	m, e := Prepare(root, "next")
	if e != nil {
		t.Fatal(e)
	}
	if e = m.Stage(t.Context(), "target", ""); e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(filepath.Join(base, "target", files[0].Name()), []byte("new"), 0600); e != nil {
		t.Fatal(e)
	}
	if m.Finish(Committed) == nil {
		t.Fatal("deleted newer file")
	}
	if b, e := os.ReadFile(filepath.Join(base, "target", files[0].Name())); e != nil || string(b) != "new" {
		t.Fatal("changed file missing")
	}
}
