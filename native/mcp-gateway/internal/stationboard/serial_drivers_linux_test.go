package stationboard

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"decklab/mcp-gateway/internal/stationpty"
	"golang.org/x/sys/unix"
)

// Watch only the two private pseudo terminals allocated here. Checking a
// profile or rechecking a bus must not acquire either serial endpoint.
func TestSerialDriverPreflightDoesNotOpenPorts(t *testing.T) {
	watch, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(watch)
	newPort := func() string {
		master, path, err := stationpty.Open()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = unix.Close(master) })
		if _, err := unix.InotifyAddWatch(watch, path, unix.IN_OPEN|unix.IN_MODIFY); err != nil {
			t.Fatal(err)
		}
		return path
	}
	driverPort, relayPort := newPort(), newPort()
	alias := filepath.Join(t.TempDir(), "relay")
	if err := os.Symlink(relayPort, alias); err != nil {
		t.Fatal(err)
	}
	doc := hardware(object{"provider": "serial-relay", "slot": 1, "port": alias, "actions": object{"power-off": true}})
	doc["serial_drivers"] = []any{fixtureDriver("SERIAL", driverPort, "fixture", "reset", 1, 0)}
	if err := CheckSerialDrivers(doc); err != nil {
		t.Fatal(err)
	}
	book, err := Compile(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(driverPort, alias); err != nil {
		t.Fatal(err)
	}
	if CheckSerialDrivers(object{"serial_drivers": doc["serial_drivers"]}, alias) == nil {
		t.Fatal("dedicated port reached through an excluded alias")
	}
	if book.CheckBuses() == nil || CheckSerialDrivers(doc) == nil {
		t.Fatal("relay alias moved to a dedicated driver port without being detected")
	}
	if n, err := unix.Read(watch, make([]byte, 4096)); n > 0 || !errors.Is(err, unix.EAGAIN) {
		t.Fatalf("unexpected port activity during validation: %d bytes of events, %v", n, err)
	}
}
