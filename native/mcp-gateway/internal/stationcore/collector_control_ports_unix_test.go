//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationboard"
	"decklab/mcp-gateway/internal/strictjson"
)

func TestControlPortWiringFailure(t *testing.T) {
	f := apiStation(t, false)
	s := f.s
	p := virtualPort(t, s.config.Directory, "driver")
	profile, err := strictjson.Decode([]byte(text(driverPreviewSample(t, "board"), "profile_json")))
	if err != nil {
		t.Fatal(err)
	}
	row := object{"profile": profile, "serial": "BOARD-1", "port": p.port.Device, "slot": json.Number("3"), "unit": json.Number("1"), "enabled": true, "allow_agent": false}
	doc := object{"serial_drivers": []any{row}}
	s.wiring.Store(&doc)
	c := s.managedRoute(&doc, "BOARD-1", "reset")
	if c == nil {
		t.Fatal("missing driver before wiring failure")
	}
	rev := serialRevision(c.config)
	bad := object{"serial_drivers": true}
	for _, next := range []*object{nil, &bad, nil} {
		s.wiring.Store(next)
		if s.managedRoute(&doc, "BOARD-1", "reset") != nil || s.managementBook(next) != nil {
			t.Fatal("invalid wiring offered a cached action")
		}
		if err := s.Scan(t.Context()); err != nil || s.ports[p.port.Key] != nil || s.failed[p.port.Key] != nil || !s.managedPorts()(p.port.Device) {
			t.Fatalf("lost the dedicated port after a wiring failure: %v", err)
		}
		f.call(t, "task-start", object{"request_id": randomID(), "kind": "hardware-reset", "serial": "BOARD-1", "connection_id": f.a.id, "client_id": "panel", "wiring_revision": rev}, 404)
	}
	empty := object{}
	s.wiring.Store(&empty)
	if err := s.Scan(t.Context()); err != nil || s.ports[p.port.Key] == nil || s.managedPorts()(p.port.Device) {
		t.Fatalf("valid removal did not return the port to the collector: %v", err)
	}
}

func TestControlPortChangedBeforeReaderResume(t *testing.T) {
	f := apiStation(t, false)
	s, a := f.s, f.a
	alias := filepath.Join(t.TempDir(), "dedicated")
	managementTarget(t, f, "BOARD-1", object{"provider": "serial-relay", "port": alias, "slot": 1, "actions": object{"reset": true}})
	if s.managedPorts()(a.port.Device) {
		t.Fatal("unconnected alias incorrectly matched an ordinary reader")
	}
	a.write.Lock()
	defer a.write.Unlock()
	resume, err := a.pauseForHelper(t.Context(), s.config.Directory)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(a.port.Device, alias); err != nil {
		_ = resume(false)
		t.Fatal(err)
	}
	s.wiring.Store(nil)
	// The scan may itself be waiting for this reader. No scan or registry
	// lock may be required to resolve the last valid dedicated alias.
	s.scan.Lock()
	defer s.scan.Unlock()
	s.management.mu.Lock()
	defer s.management.mu.Unlock()
	done := make(chan error, 1)
	go func() { done <- resume(true) }()
	select {
	case err := <-done:
		if err == nil || !a.stopping.Load() {
			t.Fatal("reader resumed on a dedicated UART")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("reader resume waited for a station lock")
	}
}

func TestControlPortUnverifiedHelperRetainsBus(t *testing.T) {
	var s Station
	p := virtualPort(t, t.TempDir(), "blocked")
	s.management.blocked.Store(stationboard.PortKey(p.port.Device), true)
	if !s.managedPorts()(p.port.Device) {
		t.Fatal("unverified bus helper port offered to a reader")
	}
}

func TestControlPortSnapshotDuringWiringChanges(t *testing.T) {
	// A concurrent resume must see an immutable port list, even while
	// management readers rebuild a book or wiring goes unavailable.
	var s Station
	relay := object{"provider": "serial-relay", "port": "COM5", "slot": 1, "actions": object{"reset": true}}
	doc := object{"boards": object{"BOARD": object{"control": relay}}}
	s.wiring.Store(&doc)
	if !s.managedPorts()("com5") {
		t.Fatal("missing initial reservation")
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		for range 100 {
			s.wiring.Store(nil)
			if !s.managedPorts()("COM5") {
				t.Error("lost reservation while wiring was unavailable")
				return
			}
			next := doc
			s.wiring.Store(&next)
			s.managementBook(&next)
		}
	})
	for range 100 {
		if !s.management.reservedPorts()("com5") {
			t.Error("reader lost reservation across wiring update")
			break
		}
	}
	wg.Wait()
}
