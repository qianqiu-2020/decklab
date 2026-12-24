//go:build decklab_registry_slice

package stationcore

import (
	"os"
	"os/exec"
	"testing"

	"golang.org/x/sys/unix"
)

// An idle process inherits a readable PTY descriptor, without consuming input.
func externalReader(t *testing.T, path string) func() {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOCTTY|unix.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	cmd := exec.Command("cat")
	cmd.ExtraFiles = []*os.File{f}
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := false
	stop := func() {
		if !done {
			done = true
			in.Close()
			if err := cmd.Wait(); err != nil {
				t.Error(err)
			}
		}
	}
	t.Cleanup(stop)
	return stop
}

func TestSerialConflictRecovery(t *testing.T) {
	s, p := readerFixture(t)
	stop := externalReader(t, p.port.Device)
	if err := s.Scan(t.Context()); err != nil {
		t.Fatal(err)
	}
	failed := s.failed["slot"]
	if failed == nil || failed.conflict.Load() == nil || s.ports["slot"] != nil {
		t.Fatal("opened second reader")
	}
	if failed.temporary == "" || failed.conflict.Load().Kind != "reader" {
		t.Fatal("missing port identity or reader evidence")
	}
	if _, err := s.selectView("", "", failed.id); err == nil {
		t.Fatal("busy port accepted input")
	}
	stop()
	if err := s.Scan(t.Context()); err != nil {
		t.Fatal(err)
	}
	a := s.ports["slot"]
	if a == nil || a.id == failed.id || a.consoleKey() != failed.consoleKey() || a.conflict.Load() != nil {
		t.Fatal("did not recover on release")
	}
	stop = externalReader(t, p.port.Device)
	if err := s.Scan(t.Context()); err != nil {
		t.Fatal(err)
	}
	if s.ports["slot"] != a || a.conflict.Load() == nil {
		t.Fatal("missed late reader")
	}
	v := view{a, a.board}
	for _, owner := range []bool{true, false} {
		row := s.snapshotWithSSH(v, owner, false, object{})
		c := row["serial_conflict"].(object)
		if c["kind"] != "reader" || (c["pid"] != nil) != owner || (c["process"] != nil) != owner {
			t.Fatal(c)
		}
	}
	page := s.terminalPage(t.Context(), v, terminalRead{})
	if c, ok := page["serial_conflict"].(object); !ok || c["kind"] != "reader" || len(c) != 1 {
		t.Fatal(page)
	}
	stop()
	if err := s.Scan(t.Context()); err != nil || s.ports["slot"] != a || a.conflict.Load() != nil {
		t.Fatal("live recovery", err)
	}
}
