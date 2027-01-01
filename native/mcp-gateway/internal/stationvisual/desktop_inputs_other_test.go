//go:build decklab_registry_slice && !windows

package stationvisual

import (
	"os"
	"testing"
)

func allowVideoReaders(t *testing.T, name string) {
	t.Helper()
	if err := os.Chmod(name, 0644); err != nil {
		t.Fatal(err)
	}
}

func checkUntrustedVideoFile(t *testing.T, name string, s *Service) {
	t.Helper()
	if e := os.Chmod(name, 0664); e != nil {
		t.Fatal(e)
	}
	if s.videoURL() != "" {
		t.Fatal("mutable URL accepted")
	}
	if e := os.Rename(name, name+".old"); e != nil {
		t.Fatal(e)
	}
	if e := os.Chmod(name+".old", 0600); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink(name+".old", name); e != nil {
		t.Fatal(e)
	}
	if s.videoURL() != "" {
		t.Fatal("linked input")
	}
}
