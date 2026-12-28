//go:build darwin || linux

package macusb

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"unsafe"
)

func TestLibusbABI(t *testing.T) {
	if unsafe.Sizeof(descriptor{}) != 18 || unsafe.Sizeof(configuration{}) != 40 ||
		unsafe.Sizeof(usbInterface{}) != 16 || unsafe.Sizeof(setting{}) != 40 || unsafe.Sizeof(endpoint{}) != 32 {
		t.Fatal("unexpected 64-bit libusb structure layout")
	}
}

// Each child executes next to its own test library in a private directory.
// There is no library path override or simulator switch in production code.
func TestUSBFixture(t *testing.T) {
	if name := os.Getenv("MACUSB_TEST_CHILD"); name != "" {
		checkFixture(t, name)
		return
	}
	cc, err := exec.LookPath("cc")
	if err != nil {
		t.Skip("C compiler needed for the USB fixture")
	}
	dir := filepath.Join(t.TempDir(), "USB fixture")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(dir, "usb-test")
	if err := os.WriteFile(exe, data, 0700); err != nil {
		t.Fatal(err)
	}
	run := func(t *testing.T, name string) {
		t.Helper()
		log := filepath.Join(dir, name+".log")
		cmd := exec.Command(exe, "-test.run=^TestUSBFixture$", "-test.timeout=15s")
		cmd.Env = append(os.Environ(), "MACUSB_TEST_CHILD="+name, "MACUSB_FIXTURE_CASE="+name, "MACUSB_FIXTURE_LOG="+log)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v: %s", name, err, out)
		}
		if name == "missing" || name == "incompatible" {
			return
		}
		trace, err := os.ReadFile(log)
		if name == "duplicate" && bytes.Contains(trace, []byte("claim-")) {
			t.Fatal("ambiguous port was claimed")
		}
		if strings.HasPrefix(name, "rom-") {
			want := 0
			switch name {
			case "rom-ok", "rom-inactive", "rom-changed":
				want = 1
			}
			if bytes.Count(trace, []byte("open-rom")) != want || bytes.Count(trace, []byte("claim-k3")) != want {
				t.Fatalf("unexpected opening or claim of the ROM: %s", trace)
			}
		}
		if err != nil || bytes.Count(trace, []byte("fixture-init")) == 0 ||
			bytes.Count(trace, []byte("fixture-init")) != bytes.Count(trace, []byte("fixture-exit")) ||
			bytes.Count(trace, []byte("claim-")) != bytes.Count(trace, []byte("release")) {
			t.Fatalf("%s: resources not released: %s (%v)", name, trace, err)
		}
	}
	run(t, "missing")
	if err := os.WriteFile(filepath.Join(dir, "incompatible.c"), []byte("int libusb_init(void) { return -1; }"), 0600); err != nil {
		t.Fatal(err)
	}
	compile := func(src, dst string) {
		flag := "-shared"
		if runtime.GOOS == "darwin" {
			flag = "-dynamiclib"
		}
		cmd := exec.Command(cc, flag, "-std=c11", "-Wall", "-Wextra", "-Werror", "-fPIC", src, "-o", dst)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("compile test library: %v: %s", err, out)
		}
	}
	lib := filepath.Join(dir, "libusb-1.0.dylib")
	compile(filepath.Join(dir, "incompatible.c"), lib)
	run(t, "incompatible")
	if err := os.Remove(lib); err != nil {
		t.Fatal(err)
	}
	compile("testdata/libusb.c", lib)
	for _, name := range strings.Fields("rom-ok rom-denied rom-multiple rom-unrelated rom-missing rom-wrong-interface rom-inactive rom-changed rom-stale") {
		t.Run(name, func(t *testing.T) { run(t, name) })
	}
	for _, name := range strings.Fields("normal empty denied no-session invalid-address no-hop no-port list-failed no-bulk-in duplicate-in alternate stale-address stale-session stale-serial stale-vendor stale-product missing-pin wrong-port duplicate swap-session swap-port swap-serial swap-address busy drain-error busy-drain short-write unplug oversize") {
		t.Run(name, func(t *testing.T) { run(t, name) })
	}
}

func checkFixture(t *testing.T, mode string) {
	// Even when a child is launched incorrectly, never touch a host USB bus.
	if filepath.Base(os.Args[0]) != "usb-test" || os.Getenv("MACUSB_FIXTURE_CASE") != mode {
		t.Fatal("missing fixture")
	}
	if !strings.HasPrefix(mode, "swap-") {
		devices, err := List()
		switch mode {
		case "missing", "incompatible", "list-failed":
			if err == nil {
				t.Fatal("bad provider accepted")
			}
			return
		case "rom-denied", "rom-multiple", "rom-unrelated", "rom-missing", "rom-wrong-interface":
			if err != nil || len(devices) != 1 || devices[0].Serial != "test-k1-001" {
				t.Fatal(devices, err)
			}
			return
		case "empty", "no-session", "invalid-address", "no-hop", "no-port", "no-bulk-in", "duplicate-in", "alternate":
			if err != nil || len(devices) != 0 {
				t.Fatal(devices, err)
			}
			return
		}
		if err != nil || len(devices) != 2 {
			t.Fatal(devices, err)
		}
		if strings.HasPrefix(mode, "rom-") && (devices[0].Serial != "" || devices[0].Product != 0x1001) {
			t.Fatal("incorrect ROM identity", devices)
		}
		if mode == "normal" {
			a, b := devices[0], devices[1]
			if !slices.Equal(a.PortPath, []int{1, 2, 3}) || !slices.Equal(b.PortPath, []int{256, 4}) ||
				a.Instance != "000000000000000a" || b.Instance != "fedcba9876543210" ||
				a.Serial != "test-k3-001" || b.Serial != "test-k1-001" || a.Speed != 4 || b.Speed != 3 {
				t.Fatal("bad identity or port", devices)
			}
		}
	}
	b := New(1500)
	defer b.Destroy()
	b.SetExpectedDevice(7, 0x361c, 0x1001, "test-k3-001")
	b.SetExpectedInstance("000000000000000a")
	if strings.HasPrefix(mode, "rom-") {
		b.SetExpectedDevice(7, 0x361c, 0x1001, "")
	}
	path := []int{1, 2, 3}
	switch mode {
	case "wrong-port":
		path[2]++
	case "stale-address":
		b.expected.Address++
	case "stale-session", "rom-stale":
		b.SetExpectedInstance("000000000000000b")
	case "stale-serial":
		b.expected.Serial = "stale"
	case "stale-vendor":
		b.expected.Vendor++
	case "stale-product":
		b.expected.Product++
	case "missing-pin":
		b.SetExpectedInstance("")
	}
	if b.Open("") == nil {
		t.Fatal("unselected open accepted")
	}
	err := b.OpenByPortPath(path)
	switch mode {
	case "short-write", "unplug", "oversize", "normal", "busy-drain", "drain-error", "rom-ok":
		if err != nil || !b.IsOpen() {
			t.Fatal(err)
		}
	default:
		if err == nil || b.IsOpen() {
			t.Fatal("wrong or unavailable connection opened")
		}
		return
	}
	// A successful short transfer contributes only actual bytes, while
	// an error or an impossible length contributes none.
	var sent, received int
	b.Count = func(d Device, read bool, n int) {
		if d.Instance != "000000000000000a" || d.Address != 7 || !slices.Equal(d.PortPath, []int{1, 2, 3}) || d.Serial != "" || n <= 0 {
			t.Fatal("counter did not use the claimed attachment")
		}
		if read {
			received += n
		} else {
			sent += n
		}
	}
	b.SetExpectedInstance("000000000000000b")
	err = b.FlushBuffers()
	if mode == "busy-drain" || mode == "drain-error" {
		if err == nil {
			t.Fatal("failed initial drain not detected")
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	err = b.Write([]byte("getvar:version-IC"))
	if mode == "short-write" || mode == "unplug" {
		if mode == "short-write" && sent != len("getvar:version-IC")-1 || mode == "unplug" && sent != 0 || received != 0 {
			t.Fatal(sent, received)
		}
		if err == nil || mode == "short-write" && !errors.Is(err, io.ErrShortWrite) {
			t.Fatal(err)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	var reply [65]byte
	n, err := b.Read(reply[:])
	if mode == "oversize" {
		if err == nil || n != 0 || received != 0 {
			t.Fatal(n, err)
		}
		return
	}
	if err != nil || n != 65 || !bytes.HasPrefix(reply[:], []byte("OKAYSPA3609")) {
		t.Fatal(n, err, reply)
	}
	// Exercise the same command, two payload writes and confirmation as a
	// real executor, exclusively against the in-memory fixture.
	for _, step := range []struct {
		send [][]byte
		want string
	}{
		{[][]byte{[]byte("download:00100101")}, "DATA00100101"},
		{[][]byte{bytes.Repeat([]byte{0xa5}, 1<<20), bytes.Repeat([]byte{0x5a}, 257)}, "OKAY"},
		{[][]byte{[]byte("flash:fixture")}, "OKAY"},
	} {
		for _, data := range step.send {
			if err := b.Write(data); err != nil {
				t.Fatal(err)
			}
		}
		n, err := b.Read(reply[:])
		if err != nil || n != 65 || string(bytes.TrimRight(reply[:], "\x00")) != step.want {
			t.Fatal(n, err, reply)
		}
	}
	if sent != len("getvar:version-IC")+len("download:00100101")+(1<<20)+257+len("flash:fixture") || received != 4*65 {
		t.Fatal(sent, received)
	}
	b.Close()
	if b.Write(nil) == nil || b.IsOpen() {
		t.Fatal("closed interface used")
	}
}
