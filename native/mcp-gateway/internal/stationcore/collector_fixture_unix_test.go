//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationcases"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationuart"
	"decklab/mcp-gateway/internal/stationusb"
	"golang.org/x/sys/unix"
)

type testPort struct {
	fd   int
	port stationuart.Port
}

func (p testPort) feed(t *testing.T, data string) {
	t.Helper()
	// The PTY master is nonblocking. Even a successful write can accept
	// only a prefix while the collector is processing an earlier chunk.
	remaining := []byte(data)
	deadline := time.Now().Add(3 * time.Second)
	for len(remaining) != 0 {
		n, err := unix.Write(p.fd, remaining)
		if n > 0 {
			remaining = remaining[n:]
		}
		if err != nil && err != unix.EAGAIN && err != unix.EINTR || n == 0 && err == nil {
			t.Fatalf("pty input %d/%d bytes: %v", len(data)-len(remaining), len(data), err)
		}
		if len(remaining) > 0 && time.Now().After(deadline) {
			t.Fatalf("pty input stalled after %d/%d bytes", len(data)-len(remaining), len(data))
		}
		if err == unix.EAGAIN {
			if _, e := unix.Poll([]unix.PollFd{{Fd: int32(p.fd), Events: unix.POLLOUT}}, 20); e != nil && e != unix.EINTR {
				t.Fatal(e)
			}
		}
	}
}
func newTestStation(t *testing.T, opts Options) *Station {
	t.Helper()
	opts.workbench = stationcases.LocalPaths(opts.Base)
	// Open otherwise starts the host ADB client on discovery. A separate
	// network namespace still shares USB and can displace a live station.
	// Tests that need a device provide their own simulated client.
	if opts.ADB == nil {
		opts.ADB = &stationadb.Client{
			Listing:    func(context.Context) (string, error) { return "", nil },
			ExtraUSB:   func(context.Context) ([]string, error) { return nil, nil },
			Generation: func(string) stationusb.Instance { return stationusb.Instance{} },
			Identify: func(context.Context, string) (stationadb.Device, error) {
				return stationadb.Device{}, stationadb.ErrOffline
			},
			Prepare: func(context.Context, stationadb.Device) (stationadb.Channel, error) {
				return nil, stationadb.ErrOffline
			},
		}
	}
	s, e := Open(t.Context(), opts)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		if e := s.Close(); e != nil {
			t.Error(e)
		}
	})
	return s
}

func prepareStation(t *testing.T, opts Options, ports ...testPort) []priorConnection {
	t.Helper()
	var records []priorConnection
	previous := newTestStation(t, opts)
	for i, v := range ports {
		serial := fmt.Sprintf("BOARD-%d", i+1)
		id := randomID()
		info, _ := json.Marshal(object{"serial": serial, "hostname": "demo", "serial_source": "device-tree", "identity_status": "confirmed"})
		_, err := previous.registry.Identity(t.Context(), stationtask.IdentityRequest{Action: "bind", Serial: serial, Path: v.port.Key, Device: v.port.Device, Info: info, ConnectionID: &id})
		if err != nil {
			t.Fatal(err)
		}
		records = append(records, priorConnection{Key: v.port.Key, Device: v.port.Device, Serial: serial, Identity: v.port.Identity[:]})
	}
	if e := previous.Close(); e != nil {
		t.Fatal(e)
	}
	if e := saveHandoff(filepath.Join(opts.Base, "collector-handoff.json"), records); e != nil {
		t.Fatal(e)
	}
	return records
}
func awaitBytes(t *testing.T, a *attachment, want string) {
	t.Helper()
	until := time.Now().Add(3 * time.Second)
	for time.Now().Before(until) {
		b := a.stream.read(t.Context(), 0, "", 0, 0).Data
		if bytes.Equal(b, []byte(want)) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("incomplete serial capture %d/%d", a.stream.cursor(), len(want))
}
