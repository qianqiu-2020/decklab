//go:build decklab_registry_slice

package stationvisual

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestMacAccountRevisionStableOnRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test")
	if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	old := accountRevision(st)
	// A short test may finish within one filesystem access-time interval.
	// Modify a copy of the stat result instead of relying on update timing.
	info := st.Sys().(*syscall.Stat_t)
	info.Atimespec.Sec++
	if accountRevision(st) != old {
		t.Fatal("reading changed account revision")
	}
	info.Ctimespec.Sec++
	if accountRevision(st) == old {
		t.Fatal("changed status retained old revision")
	}
	info.Ctimespec.Sec--
	info.Ino++
	if accountRevision(st) == old {
		t.Fatal("file replacement retained old revision")
	}
}
