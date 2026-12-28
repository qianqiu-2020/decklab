//go:build decklab_registry_slice

package stationcore

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestControlPortLateAliasNeverOpensUART(t *testing.T) {
	f := apiStation(t, false)
	s := f.s
	p := virtualPort(t, s.config.Directory, "late")
	alias := filepath.Join(t.TempDir(), "controller")
	managementTarget(t, f, "BOARD-1", object{"provider": "serial-relay", "port": alias, "slot": 1, "actions": object{"reset": true}})
	if s.managedPorts()(p.port.Device) {
		t.Fatal("the initial discovery snapshot must allow this UART")
	}
	watch, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(watch)
	if _, err := unix.InotifyAddWatch(watch, p.port.Device, unix.IN_OPEN|unix.IN_MODIFY); err != nil {
		t.Fatal(err)
	}
	// A by-id link may be created after discovery but before open.
	if err := os.Symlink(p.port.Device, alias); err != nil {
		t.Fatal(err)
	}
	s.scan.Lock()
	defer s.scan.Unlock()
	if err := s.attach(t.Context(), p.port, nil, observedCallout{}, portArrival{}); err != nil || s.ports[p.port.Key] != nil || s.failed[p.port.Key] != nil {
		t.Fatalf("late alias was published as a console or failure: %v", err)
	}
	if n, err := unix.Read(watch, make([]byte, 4096)); n > 0 || !errors.Is(err, unix.EAGAIN) {
		t.Fatalf("private control port was opened or written: %d bytes of events, %v", n, err)
	}
}
