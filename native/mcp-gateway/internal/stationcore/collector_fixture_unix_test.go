//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationcases"
	"decklab/mcp-gateway/internal/stationpty"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationuart"
	"decklab/mcp-gateway/internal/stationusb"
	"golang.org/x/sys/unix"
)

// Discovery is restricted to the slave of this private pseudo-terminal.
// Never enumerate /dev or open a hardware UART in workstation fixtures.
func virtualPort(t *testing.T, directory, key string) testPort {
	t.Helper()
	m, name, err := stationpty.Open()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Close(m) })
	var info unix.Stat_t
	if err = unix.Stat(name, &info); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(name, filepath.Join(directory, key)); err != nil {
		t.Fatal(err)
	}
	return testPort{m, stationuart.Port{Key: key, Device: name, Identity: [3]uint64{uint64(info.Dev), info.Ino, uint64(info.Rdev)}}}
}

type testPort struct {
	fd   int
	port stationuart.Port
}

func (p testPort) feed(t *testing.T, data string) (lastWrite time.Time) {
	t.Helper()
	// The PTY master is nonblocking. Even a successful write can accept
	// only a prefix while the collector is processing an earlier chunk.
	remaining := []byte(data)
	deadline := time.Now().Add(3 * time.Second)
	for len(remaining) != 0 {
		// Mark the write that delivers the last byte. A peer may receive it
		// and start its reply timer before this goroutine runs again.
		lastWrite = time.Now()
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
	return lastWrite
}

// Independent synthetic IORegistry entries for every PTY. Reopening the
// same slave preserves its identity, while a replacement gets a new one.
func fixturePTYCallout(p stationuart.Port) string {
	if runtime.GOOS != "darwin" || p.Identity == [3]uint64{} {
		return ""
	}
	return fmt.Sprintf("%d:%d:1", p.Identity[1], p.Identity[2])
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
	// Even read-only board inventory must not inspect the host USB tree.
	s.readUSB = func(context.Context) (*usbSnapshot, error) { return &usbSnapshot{}, nil }
	if runtime.GOOS == "darwin" {
		s.callouts = func(_ context.Context, ports []stationuart.Port) map[string]observedCallout {
			out := make(map[string]observedCallout, len(ports))
			for _, p := range ports {
				out[p.Device] = observedCallout{instance: fixturePTYCallout(p)}
			}
			return out
		}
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
	records := make([]priorConnection, 0, len(ports))
	previous := newTestStation(t, opts)
	for i, v := range ports {
		serial := fmt.Sprintf("BOARD-%d", i+1)
		id := randomID()
		info, _ := json.Marshal(object{"serial": serial, "hostname": "demo", "serial_source": "device-tree", "identity_status": "confirmed"})
		_, err := previous.registry.Identity(t.Context(), stationtask.IdentityRequest{Action: "bind", Serial: serial, Path: v.port.Key, Device: v.port.Device, Info: info, ConnectionID: &id})
		if err != nil {
			t.Fatal(err)
		}
		records = append(records, priorConnection{Key: v.port.Key, Device: v.port.Device, Serial: serial, Identity: v.port.Identity[:], Callout: fixturePTYCallout(v.port)})
	}
	if e := previous.Close(); e != nil {
		t.Fatal(e)
	}
	// Model a previous collector that stopped one second ago. A small wall
	// clock correction between saving this fixture and Open must not turn
	// it into future evidence. Use the real startup and expiry checks.
	created, stamp := epoch()-1, uptime()-1
	record := restartRecord{Version: 1, Created: &created, Boot: bootID(), Connections: records, Tick: &stamp}
	if e := publishRecord(filepath.Join(opts.Base, "collector-handoff.json"), record, nil); e != nil {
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
