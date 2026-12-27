//go:build decklab_registry_slice

package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCollectorCheckpointDirectory(t *testing.T) {
	base := filepath.Join(t.TempDir(), "station")
	if path := collectorCheckpoint(base); path != filepath.Join(base, "collector-observed.json") {
		t.Fatal("missing private observation path")
	}
	link := base + "-link"
	if err := os.Symlink(base, link); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(base, 0770); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{"", "relative", link, base} {
		if collectorCheckpoint(invalid) != "" {
			t.Fatal("accepted unsuitable observation directory", invalid)
		}
	}
}
