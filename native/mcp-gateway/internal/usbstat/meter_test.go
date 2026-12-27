//go:build darwin || linux

package usbstat

import (
	"encoding/binary"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationusb"
)

func fixture() *stationusb.MacTree {
	return &stationusb.MacTree{
		Sessions:  map[string]uint64{"256-2.3": 10, "4-2.3": 12},
		Instances: map[string]stationusb.Instance{"256-2.3": {Node: 1, Address: 7, Vendor: 5, Product: 4}, "4-2.3": {Node: 2, Address: 8, Vendor: 5, Product: 4}},
	}
}

func waitFor(t *testing.T, w *Window, n uint64) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		meters.Lock()
		got, _ := w.Bytes("256-2.3", fixture())
		meters.Unlock()
		if got.Read+got.Written >= n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("got %v, want %d bytes", got, n)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestInheritedCounter(t *testing.T) {
	if os.Getenv("USB_COUNTER_TEST") == "yes" {
		s := Inherited()
		if s == nil || s.fd != 4 {
			t.Fatal("missing private socket after task lock")
		}
		s.Count([]int{256, 2, 3}, "000000000000000a", 7, 5, 4, false, 17)
		s.Count([]int{256, 2, 3}, "000000000000000a", 7, 5, 4, true, 65)
		return
	}
	other, e := os.Open(os.DevNull)
	if e != nil {
		t.Fatal(e)
	}
	defer other.Close()
	cmd := exec.Command(os.Args[0], "-test.run=^TestInheritedCounter$")
	cmd.Env = []string{"USB_COUNTER_TEST=yes"}
	cmd.ExtraFiles = []*os.File{other}
	w := Start(fixture())
	defer w.Close()
	defer Attach(cmd)()
	if cmd.ExtraFiles[0] != other {
		t.Fatal("task lock replaced")
	}
	if out, e := cmd.CombinedOutput(); e != nil {
		t.Fatal(e, string(out))
	}
	waitFor(t, w, 82)
	w.Close()
	got, ok := w.Bytes("256-2.3", fixture())
	if !ok || got.Written != 17 || got.Read != 65 {
		t.Fatal(got, ok)
	}
}

func TestSampleMidTransfer(t *testing.T) {
	cmd := new(exec.Cmd)
	defer Attach(cmd)()
	s := &Sender{fd: int(cmd.ExtraFiles[0].Fd())}
	push := func(n int) { s.Count([]int{256, 2, 3}, "000000000000000a", 7, 5, 4, false, n) }
	push(200)
	if s.sequence != 0 {
		t.Fatal("counted outside a window")
	}
	// Inactive transfers must not accumulate a backlog of commands.
	for range 100 {
		Start(fixture()).Close()
	}
	for i := 1; i <= 3; i++ {
		w := Start(fixture())
		if w == nil || Start(fixture()) != nil {
			t.Fatal("sample ownership")
		}
		defer w.Close()
		s.Count([]int{256, 2, 4}, "000000000000000a", 7, 5, 4, false, 100)
		s.Count([]int{256, 2, 3}, "000000000000000b", 7, 5, 4, false, 101)
		s.Count([]int{256, 2, 3}, "000000000000000a", 8, 5, 4, false, 102)
		s.Count([]int{256, 2, 3}, "000000000000000a", 7, 6, 4, false, 103)
		s.Count([]int{256, 2, 3}, "000000000000000a", 7, 5, 3, false, 104)
		s.Count([]int{4, 2, 3}, "000000000000000c", 8, 5, 4, true, 37)
		push(i)
		waitFor(t, w, uint64(i))
		w.Close()
		push(201)
		got, ok := w.Bytes("256-2.3", fixture())
		if !ok || got.Written != uint64(i) || got.Read != 0 {
			t.Fatal(got, ok)
		}
		if got, ok := w.Bytes("4-2.3", fixture()); !ok || got.Read != 37 || got.Written != 0 {
			t.Fatal(got, ok)
		}
		last := fixture()
		last.Sessions["256-2.3"]++
		if _, ok := w.Bytes("256-2.3", last); ok {
			t.Fatal("same address and new USB session")
		}
		last = fixture()
		g := last.Instances["256-2.3"]
		g.Node++
		last.Instances["256-2.3"] = g
		if _, ok := w.Bytes("256-2.3", last); ok {
			t.Fatal("attachment changed")
		}
	}
}

func TestMissingOrLostSample(t *testing.T) {
	file, e := os.Open(os.DevNull)
	if e != nil {
		t.Fatal(e)
	}
	defer file.Close()
	for _, fd := range []string{"", "1", "-1", strconv.Itoa(int(file.Fd()))} {
		t.Setenv(descriptor, fd)
		if Inherited() != nil {
			t.Fatal("accepted", fd)
		}
	}
	w := Start(fixture())
	defer w.Close()
	cmd := new(exec.Cmd)
	defer Attach(cmd)()
	fd := int(cmd.ExtraFiles[0].Fd())
	// No data from legacy executors. Neither old packets nor sequence
	// gaps may fill the new sample with zero or a misleading fraction.
	r := report{Window: w.id - 1, Session: 10, Path: [8]byte{255, 2, 3}, Vendor: 5, Product: 4, Address: 7, Bytes: 8, Sequence: 1}
	write := func() {
		p, _ := binary.Append(nil, binary.LittleEndian, r)
		if _, e := syscall.Write(fd, p); e != nil {
			t.Fatal(e)
		}
	}
	write()
	r.Window = w.id
	write()
	waitFor(t, w, 8)
	other := new(exec.Cmd)
	defer Attach(other)()
	good := &Sender{fd: int(other.ExtraFiles[0].Fd())}
	good.Count([]int{4, 2, 3}, "000000000000000c", 8, 5, 4, true, 91)
	r.Sequence = 3
	write()
	deadline := time.Now().Add(3 * time.Second)
	for {
		meters.Lock()
		lost := false
		for _, s := range w.samples {
			lost = lost || s.incomplete
		}
		_, seen := w.Bytes("4-2.3", fixture())
		meters.Unlock()
		if lost && seen {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("sequence gap not detected")
		}
		time.Sleep(time.Millisecond)
	}
	w.Close()
	if _, ok := w.Bytes("256-2.3", fixture()); ok {
		t.Fatal("partial sample reported")
	}
	if c, ok := w.Bytes("4-2.3", fixture()); !ok || c.Read != 91 || c.Written != 0 {
		t.Fatal("lost measurement of separate device")
	}
}

func TestSaturatedOrClosedCounterCannotStall(t *testing.T) {
	fds, e := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_DGRAM, 0)
	if e != nil {
		t.Fatal(e)
	}
	defer syscall.Close(fds[0])
	s := &Sender{fd: fds[0], window: uint64(time.Now().Add(time.Second).UnixNano())}
	send := func() { s.Count([]int{256, 2, 3}, "000000000000000a", 7, 5, 4, true, 512) }
	for range 5000 {
		send()
	}
	syscall.Close(fds[1])
	send()
	s.window = 1
	send()
	if s.window != 0 {
		t.Fatal("expired counter")
	}
}
