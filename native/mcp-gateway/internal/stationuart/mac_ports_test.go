//go:build linux || darwin

package stationuart

import (
	"strings"
	"testing"
)

func TestMacCalloutDiscovery(t *testing.T) {
	for _, key := range []string{"cu.usbserial-A1", "cu.usbmodem123401", "cu.wchusbserial-1010",
		"cu.SLAB_USBtoUART", "cu.SLAB_USBtoUART2", "cu.usbserial-FT_2.1", "cu.ch9102-001"} {
		if !macSerialDevice("/dev", key, "/dev/"+key) {
			t.Error("missed", key)
		}
		if macSerialDevice("/dev", key, "/dev/cu.usbserial-other") {
			t.Error("accepted redirected system device", key)
		}
	}
	for _, key := range []string{"tty.usbserial-A1", "cu.debug-console", "cu.Bluetooth-Incoming-Port",
		"cu.wlan-debug", "tty", "ttys001", "cu.other", "cu.usbmodem/../zero", "cu.usbserial\n", "null"} {
		if macSerialDevice("/dev", key, "/dev/"+key) {
			t.Error("unexpected automatic device", key)
		}
	}
	for _, path := range []string{"/dev/ttys001", "/dev/cu.custom-1"} {
		if !macSerialDevice("/private/ports", "alias", path) {
			t.Error("missed explicit endpoint", path)
		}
	}
	for _, path := range []string{"/dev/cu.Bluetooth-Incoming-Port", "/dev/cu.debug-console", "/dev/tty.usbmodem1",
		"/dev/zero", "/dev/tty", "/dev/ttys", "/dev/ttys100foo", "/tmp/cu.usbmodem1"} {
		if macSerialDevice("/private/ports", "alias", path) {
			t.Error("unexpected explicit endpoint", path)
		}
	}
}

func TestMacExternalReaderRecords(t *testing.T) {
	port := Port{Key: "fixture", Device: "/dev/cu.usbserial-A"}
	other := Port{Key: "second", Device: "/dev/cu.usbserial-B"}
	pty := Port{Key: "pty", Device: "/dev/ttys002"}
	paths := macReaderPaths([]Port{port, other, pty, {Key: "ignored", Device: "/dev/tty"}})
	if len(paths) != 5 || paths["/dev/tty.usbserial-A"] != port || paths[pty.Device] != pty {
		t.Fatal(paths)
	}
	out := strings.Join([]string{
		"p100\x00cself\x00", "f4\x00au\x00n/dev/cu.usbserial-B\x00",
		"p101\x00cwriter\x00", "f1\x00aw\x00n/dev/cu.usbserial-B\x00",
		"p102\x00cterminal\x00", "f4\x00ar\x00n/dev/tty.usbserial-A\x00",
		"f5\x00n/dev/cu.usbserial-B\x00",
		"p103\x00cother\x00", "f6\x00au\x00n/dev/cu.usbserial-A\x00",
		"p104\x00ctest\x00", "f7\x00ar\x00n/dev/ttys002\x00",
		"pbad\x00cunknown\x00", "f6\x00au\x00n/dev/cu.usbserial-B\x00",
	}, "\n")
	got := macReaders([]byte(out), paths, 100)
	if len(got) != 2 || got[port] == nil || *got[port] != (Conflict{Kind: "reader", PID: 102, Process: "terminal"}) ||
		got[pty] == nil || *got[pty] != (Conflict{Kind: "reader", PID: 104, Process: "test"}) {
		t.Fatal(got)
	}
}
