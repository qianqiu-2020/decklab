//go:build decklab_registry_slice

package stationcore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationuart"
	"golang.org/x/sys/unix"
)

type testPort struct {
	fd   int
	port stationuart.Port
}

func virtualPort(t *testing.T, directory, key string) testPort {
	t.Helper()
	m, e := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { unix.Close(m) })
	if e = unix.IoctlSetPointerInt(m, unix.TIOCSPTLCK, 0); e != nil {
		t.Fatal(e)
	}
	index, e := unix.IoctlGetInt(m, unix.TIOCGPTN)
	if e != nil {
		t.Fatal(e)
	}
	name := fmt.Sprintf("/dev/pts/%d", index)
	var info unix.Stat_t
	if e = unix.Stat(name, &info); e != nil {
		t.Fatal(e)
	}
	if e = os.Symlink(name, filepath.Join(directory, key)); e != nil {
		t.Fatal(e)
	}
	return testPort{m, stationuart.Port{Key: key, Device: name, Identity: [3]uint64{uint64(info.Dev), info.Ino, uint64(info.Rdev)}}}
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

func TestCollectorConcurrentCaptureSwapAndRestart(t *testing.T) {
	opts := Options{Base: t.TempDir(), Directory: t.TempDir()}
	var ports []testPort
	for i := range 4 {
		ports = append(ports, virtualPort(t, opts.Directory, fmt.Sprintf("uart-%d", i)))
	}
	records := prepareStation(t, opts, ports...)
	open := func() *Station {
		s := newTestStation(t, opts)
		if e := s.Scan(t.Context()); e != nil {
			t.Fatal(e)
		}
		if len(s.ports) != 4 {
			t.Fatal(len(s.ports))
		}
		return s
	}
	s := open()
	if other, e := Open(t.Context(), opts); !errors.Is(e, stationowner.ErrBusy) {
		if other != nil {
			other.Close()
		}
		t.Fatal("second collector was not refused", e)
	}
	ids := map[string]string{}
	for i, v := range ports {
		a := s.ports[v.port.Key]
		ids[v.port.Key] = a.id
		if a.serial() != records[i].Serial {
			t.Fatal(a.key(), a.serial())
		}
		if line, e := stationuart.OpenLine(v.port, DefaultSettings().request()); e == nil {
			line.Close()
			t.Fatal("second reader")
		}
	}
	want := map[int]string{}
	for round := range 20 {
		for i, v := range ports {
			chunk := fmt.Sprintf("stream-%d-%02d\r\n", i, round)
			v.feed(t, chunk)
			want[i] += chunk
		}
		if round%4 == 0 {
			if e := s.Scan(t.Context()); e != nil {
				t.Fatal(e)
			}
		}
	}
	for i, v := range ports {
		a := s.ports[v.port.Key]
		if a.id != ids[v.port.Key] {
			t.Fatal("unexpected turnover")
		}
		awaitBytes(t, a, want[i])
	}
	if e := s.Close(); e != nil {
		t.Fatal(e)
	}
	for i, r := range records {
		names, e := filepath.Glob(filepath.Join(opts.Base, "logs", r.Serial, "serial-*.log"))
		if e != nil || len(names) != 1 {
			t.Fatal(names, e)
		}
		data, e := os.ReadFile(names[0])
		if e != nil || bytes.Count(data, []byte(fmt.Sprintf("  stream-%d-", i))) != 20 || bytes.Count(data, []byte("\n")) != 20 {
			t.Fatalf("archive for %v, %d %v", i, len(data), e)
		}
	}
	s = open()
	for i, v := range ports {
		a := s.ports[v.port.Key]
		if a.id == ids[v.port.Key] || a.serial() != records[i].Serial {
			t.Error("wrong restart binding")
		}
	}
	v := ports[2]
	old := s.ports[v.port.Key]
	if e := os.Remove(filepath.Join(opts.Directory, v.port.Key)); e != nil {
		t.Fatal(e)
	}
	replacement := virtualPort(t, opts.Directory, v.port.Key)
	if e := s.Scan(t.Context()); e != nil {
		t.Fatal(e)
	}
	select {
	case <-old.done:
	default:
		t.Fatal("old reader still active")
	}
	current := s.ports[v.port.Key]
	if current.id == old.id || current.serial() != "" || !strings.HasPrefix(current.key(), "unprovisioned-") {
		t.Error("reassigned device inherited prior identity")
	}
	replacement.feed(t, "new\r\n")
	awaitBytes(t, current, "new\r\n")
}

func TestRegistryConnectionRecheckedBeforeCommit(t *testing.T) {
	opts := Options{Base: t.TempDir(), Directory: t.TempDir()}
	v := virtualPort(t, opts.Directory, "demo")
	records := prepareStation(t, opts, v)
	s := newTestStation(t, opts)
	n := 0
	id := randomID()
	e := s.registry.Attach(context.Background(), records[0].Serial, id, func() bool { n++; return n == 1 })
	var f *stationtask.QueueFailure
	if !errors.As(e, &f) || f.Status != 409 || n != 2 {
		t.Fatal("late change accepted", e, n)
	}
	if e = s.Scan(t.Context()); e != nil {
		t.Fatal(e)
	}
	if s.ports["demo"].serial() != records[0].Serial {
		t.Error("failed transaction left new owner")
	}
}
