//go:build decklab_registry_slice

package stationcore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationuart"
	"golang.org/x/sys/unix"
)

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
func TestExcludedSerialPortNeverCaptured(t *testing.T) {
	base, dir := t.TempDir(), t.TempDir()
	sensor := virtualPort(t, dir, "COM1")
	// After the last slave closes, a nonblocking master returns EIO until
	// someone opens it again. A newly allocated pair starts with EAGAIN.
	slave, err := unix.Open(sensor.port.Device, unix.O_RDONLY|unix.O_NOCTTY|unix.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := unix.Close(slave); err != nil {
		t.Fatal(err)
	}
	virtualPort(t, dir, "COM10")
	other := virtualPort(t, dir, "second")
	alias := filepath.Join(t.TempDir(), "sensor-link")
	if err := os.Symlink(other.port.Device, alias); err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"com1", ""} {
		t.Setenv("DECKLAB_SERIAL_EXCLUDE_PORTS", value)
		opts := Options{Base: base, Directory: dir}
		if err := opts.LoadSettings(); err != nil {
			t.Fatal(err)
		}
		if value != "" {
			opts.ExcludedSerial = append(opts.ExcludedSerial, alias)
		}
		s := newTestStation(t, opts)
		for range 2 {
			if err := s.Scan(t.Context()); err != nil {
				t.Fatal(err)
			}
			if s.ports["COM10"] == nil || s.serialHidden("COM10") {
				t.Fatal("an exclusion must not match a port prefix")
			}
			if value != "" {
				if !s.serialHidden("com1") || len(s.ports) != 1 || len(s.failed) != 0 {
					t.Fatal("collector opened an excluded port")
				}
				var b [1]byte
				if _, err := unix.Read(sensor.fd, b[:]); err != unix.EIO {
					t.Fatalf("the excluded PTY has a reader or received data: %v", err)
				}
			} else if len(s.ports) != 3 {
				t.Fatal("removing exclusions did not restore discovery")
			}
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestExcludedSerialDirectoryAndRestoration(t *testing.T) {
	base, dir := t.TempDir(), t.TempDir()
	first := newTestStation(t, Options{Base: base, Directory: dir})
	if _, _, err := first.aliases(request{ctx: t.Context(), owner: true, data: object{"port": "usb-1-2", "alias": "sensor"}}); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	s := newTestStation(t, Options{Base: base, Directory: dir, ExcludedSerial: []string{"COM1"}})
	// Windows may expose a USB location as the stable key and a COM name
	// as the OS device. Neither may become an empty alias in port order.
	ports := s.filterSerialPorts([]stationuart.Port{{Device: "com1", Key: "usb-1-2"}, {Device: "COM10", Key: "usb-1-3"}})
	if len(ports) != 1 || ports[0].Device != "COM10" || !s.serialHidden("usb-1-2") {
		t.Fatal(ports)
	}
	_, aliases, err := s.aliases(request{ctx: t.Context(), owner: true})
	if err != nil || len(aliases["ports"].(map[string]string)) != 0 {
		t.Fatal("an empty alias would expose the excluded port")
	}
	if _, _, err = s.aliases(request{ctx: t.Context(), owner: true, data: object{"port": "usb-1-2", "alias": ""}}); err == nil {
		t.Fatal("a stale client could erase the hidden alias")
	}
	if _, _, err = s.aliases(request{ctx: t.Context(), owner: true, data: object{"port": "usb-1-3", "alias": "visible",
		"connection_id": "", "revision": aliases["revision"]}}); err != nil {
		t.Fatal(err)
	}
	s.boards["OLD"] = &board{record: stationtask.BoardRecord{Serial: "OLD", LastDev: "COM1", LastPath: "usb-1-2"}}
	for _, owner := range []bool{true, false} {
		rows := s.inventory(t.Context(), owner, false)["devices"].([]object)
		if len(rows) != 1 || rows[0]["serial"] != "OLD" || rows[0]["last_dev"] != "" || rows[0]["last_path"] != "" || rows[0]["port_alias"] != "" {
			t.Fatal("board history was lost or exposed a hidden COM port")
		}
	}
	s.filterSerialPorts([]stationuart.Port{{Device: "COM1", Key: "usb-1-4"}, {Device: "COM10", Key: "usb-1-2"}})
	if ports := s.portAliases(); ports["usb-1-2"] != "sensor" || ports["usb-1-3"] != "visible" || !s.serialHidden("usb-1-4") {
		t.Fatal("exclusion followed the old USB location or lost saved aliases")
	}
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
	port := &stationtask.ReopenedPort{Path: v.port.Key, Device: "changed-device"}
	e := s.registry.Attach(context.Background(), records[0].Serial, id, port, func() bool { n++; return n == 1 })
	var f *stationtask.QueueFailure
	if !errors.As(e, &f) || f.Status != 409 || n != 2 {
		t.Fatal("late change accepted", e, n)
	}
	port.Path = "different-slot"
	e = s.registry.Attach(t.Context(), records[0].Serial, id, port, func() bool { return true })
	if !errors.As(e, &f) || f.Status != 409 {
		t.Fatal("changed USB location accepted", e)
	}
	row, err := s.registry.Directory(t.Context(), stationtask.DirectoryRequest{Action: "lookup", Serial: &records[0].Serial})
	if err != nil || row.Record == nil || row.Record.Board == nil || row.Record.Board.LastDev != v.port.Device {
		t.Fatalf("failed attachment changed last device: %v", err)
	}
	if e = s.Scan(t.Context()); e != nil {
		t.Fatal(e)
	}
	if s.ports["demo"].serial() != records[0].Serial {
		t.Error("failed transaction left new owner")
	}
}
