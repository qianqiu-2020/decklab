//go:build decklab_registry_slice

package stationartifact

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func TestArchivePreviewRevision(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(base, "control.zip")
	if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	ref := archiveRef{Path: path, ModifiedNS: info.ModTime().UnixNano()}
	ref.Revision = strconv.FormatInt(ref.ModifiedNS, 10)
	if ref.check(f, info.Size()) == nil {
		t.Fatal("a timestamp-only preview reference still allowed the original to be used")
	}
	ref.Revision = archiveRevision(f, info)
	if err := ref.check(f, info.Size()); err != nil {
		t.Fatalf("could not reimport original: %v", err)
	}
}
