package stationusb

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
)

func usbFixture(t *testing.T, root, p string, fields map[string]string) {
	t.Helper()
	dir := filepath.Join(root, p)
	if e := os.MkdirAll(dir, 0700); e != nil {
		t.Fatal(e)
	}
	for k, v := range fields {
		if e := os.WriteFile(filepath.Join(dir, k), []byte(v+"\n"), 0600); e != nil {
			t.Fatal(e)
		}
	}
}

func TestLinuxUSBTree(t *testing.T) {
	root := t.TempDir()
	dev := func(path, speed, ports string) {
		usbFixture(t, root, path, map[string]string{"idVendor": "1a2b", "idProduct": "cdef", "devnum": "8", "speed": speed, "maxchild": ports, "bcdDevice": "0110"})
	}
	for _, bus := range []struct{ id, rate string }{{"2", "5000"}, {"1", "480"}} {
		usbFixture(t, root, "usb"+bus.id, map[string]string{"maxchild": "2", "speed": bus.rate})
		usbFixture(t, root, bus.id+"-0:1.0/usb"+bus.id+"-port1", map[string]string{"connect_type": "hotplug", "location": "0x80000015"})
		dev(bus.id+"-1", bus.rate, "4")
	}
	dev("1-1.1", "12", "0")
	dev("1-2.3", "12", "0")
	dev("1-1.2", "12", "0")
	tree, e := LinuxTopology(root)
	if e != nil {
		t.Fatal(e)
	}
	if len(tree.Buses) != 2 || tree.Buses[0]["bus"] != uint(1) || len(tree.Nodes) != 4 || tree.Nodes["1-2.3"] != nil || len(children(tree.Nodes["1-1"])) != 2 || tree.Nodes["1-1.1"]["usb_id"] != "1a2b:cdef" {
		t.Fatalf("invalid parent or generation %+v", tree)
	}
	if tree.Groups["2-1"] != "1-1" || tree.Protocols["1-1"] != 5000 || tree.Protocols["1-1.2"] != 480 {
		t.Fatal(tree.Groups, tree.Protocols)
	}
	if hint := tree.CompanionHint("1-1.1"); hint != "2-1.1" || tree.CompanionHint("2-1.1") != "" || tree.CompanionHint("1-2.3") != "" {
		t.Fatalf("expected only the empty companion of an attached port, got %q", hint)
	}
	dev("2-1.1", "5000", "0")
	if changed, e := LinuxTopology(root); e != nil || len(changed.Groups) != 0 || changed.CompanionHint("1-1.1") != "" {
		t.Fatal("two endpoints share a slot", e, changed.Groups)
	}
}

func TestLinuxUSBSpeed(t *testing.T) {
	root := t.TempDir()
	for _, p := range []string{"1-2", "1-3"} {
		usbFixture(t, root, p, map[string]string{"idVendor": "1234", "idProduct": "5678", "devnum": "8", "speed": "480"})
	}
	socket := filepath.Join(root, "s")
	l, e := net.Listen("unix", socket)
	if e != nil {
		t.Fatal(e)
	}
	defer l.Close()
	var cache rateCache
	done := make(chan node, 1)
	go func() { done <- cache.measure(context.Background(), root, socket) }()
	c, e := l.Accept()
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	if cache.measure(context.Background(), root, socket)["pending"] != true {
		t.Fatal("duplicate sample")
	}
	usbFixture(t, root, "1-3", map[string]string{"devnum": "9"})
	fmt.Fprintln(c, `{"seconds":2,"counts":{"1:8":[5,7]},"dropped":3}`)
	out := <-done
	d, ok := out["devices"].(node)
	if !ok || len(d) != 1 || d["1-2"] == nil || out["dropped"] != uint32(3) {
		t.Fatal(out)
	}
	row := d["1-2"].(node)
	if row["tx_bytes_per_second"] != float64(2) || row["rx_bytes_per_second"] != float64(4) || row["instance"] == "" {
		t.Fatal(out)
	}
	if cache.measure(context.Background(), root, socket)["available"] != true {
		t.Fatal("missing cache")
	}
}
