package stationtitanx

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestTitanXRetainedLinux(t *testing.T) {
	root := t.TempDir()
	if e := os.MkdirAll(filepath.Join(root, "var/lib"), 0700); e != nil {
		t.Fatal(e)
	}
	files := object{}
	for _, name := range []string{"case-cli", "edge"} {
		data := []byte(name)
		writeFixture(t, filepath.Join(root, packaged, name), data)
		files[name] = fmt.Sprintf("%x", sha256.Sum256(data))
	}
	inventory := filepath.Join(root, "usr/share/doc/decklab/titanx-components.json")
	writeFixture(t, inventory, nil)
	if e := save(inventory, files, 65536); e != nil {
		t.Fatal(e)
	}
	if e := RetainLinux(root, "fixture"); e != nil {
		t.Fatal(e)
	}
	if e := RetainLinux(root, "fixture"); e != nil {
		t.Fatal(e)
	}
	if LinuxWorker(root) != filepath.Join(root, retained, "edge") {
		t.Fatal("retained worker missing")
	}
	writeFixture(t, filepath.Join(root, retained, "edge"), []byte("unexpected"))
	if RetainLinux(root, "fixture") == nil {
		t.Fatal("retained file mismatch ignored")
	}
}
