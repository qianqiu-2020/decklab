//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationuart"
	"decklab/mcp-gateway/internal/stationusb"
)

func TestMacUSBSerialSnapshot(t *testing.T) {
	const dev = "/dev/cu.usbserial-example"
	dir := t.TempDir()
	// Match devfs metadata without reading an actual UART.
	if err := os.Symlink("/dev/null", filepath.Join(dir, "test-port")); err != nil {
		t.Fatal(err)
	}
	var st syscall.Stat_t
	if err := syscall.Stat("/dev/null", &st); err != nil {
		t.Fatal(err)
	}
	port := stationuart.Port{Key: "test-port", Device: dev, Identity: [3]uint64{uint64(st.Dev), st.Ino, uint64(st.Rdev)}}
	a := &attachment{port: port, temporary: "example", callout: "10:11:12", written: new(atomic.Int64)}
	s := &Station{config: Options{Directory: dir}, ports: map[string]*attachment{port.Key: a}}
	var node object
	var during func()
	read := func(context.Context) (*stationusb.MacTree, error) {
		if during != nil {
			during()
		}
		node = object{"path": "1-1", "serial_state": "unbound", "hub_ports": 0, "children": []object{}, "bindings": []object{}}
		dedicated := object{"path": "1-2", "hub_ports": 0, "children": []object{}, "bindings": []object{}}
		return &stationusb.MacTree{
			Buses:       []object{{"bus": 1, "children": []object{node, dedicated}}},
			Nodes:       map[string]object{"1-1": node, "1-2": dedicated},
			SerialPorts: map[string]string{dev: "1-1", "/dev/cu.custom-2": "1-1", "/dev/cu.custom-3": "1-2"},
			CalloutIDs:  map[string]uint64{dev: 10},
			Instances:   map[string]stationusb.Instance{"1-1": {Node: 11, Address: 12}},
		}, nil
	}
	s.config.ExcludedSerial = []string{"/dev/cu.custom-2", "/dev/cu.custom-3"}
	check := func(want string) {
		t.Helper()
		view := s.macTopology(t.Context(), read)
		if view["available"] != true || view["platform"] != "darwin" || len(view["buses"].([]object)[0]["children"].([]object)) != 1 {
			t.Fatal("excluded serial adapter or wrong platform", view)
		}
		list := node["bindings"].([]object)
		if want == "" {
			if len(list) != 0 || node["serial_state"] != "unbound" {
				t.Fatal("stale binding", node)
			}
		} else if len(list) != 1 || list[0]["state"] != want || list[0]["device"] != dev || node["serial_state"] != "connected" || list[0]["serial"] != a.serial() {
			t.Fatal("wrong serial binding", node)
		}
	}
	check("unidentified")
	a.board = &board{record: stationtask.BoardRecord{Label: "Test board", Serial: "BOARD-A"}}
	check("identified")
	tree, _ := read(t.Context())
	a.bytes.Add(321)
	a.written.Add(45)
	if got := s.macSample(tree).serial["1-1"][a]; got.Read != 321 || got.Written != 45 {
		t.Fatal("lost live counts", got)
	}
	a.callout = "9:11:12"
	if got := s.macSample(tree).serial; len(got) != 0 {
		t.Fatal("stale callout counted", got)
	}
	check("")
	a.callout = "10:11:12"
	during = func() { s.ports[port.Key] = &attachment{port: port} }
	check("")
	s.ports[port.Key] = a
	during = func() { a.stopping.Store(true) }
	check("")
	a.stopping.Store(false)
	during = nil
	if err := os.Remove(filepath.Join(dir, "test-port")); err != nil {
		t.Fatal(err)
	}
	check("")
}

func TestMacUSBUnavailable(t *testing.T) {
	s := &Station{}
	for _, path := range []string{"usb-topology", "usb-throughput"} {
		if status, _, _ := s.handle(request{ctx: t.Context(), path: path}); status != 403 {
			t.Fatal("USB diagnostics require owner", path, status)
		}
	}
	out := s.macTopology(t.Context(), func(context.Context) (*stationusb.MacTree, error) { return nil, errors.New("private detail") })
	if out["available"] != false || out["reason"] != "无法读取控制机的 USB 拓扑。" || len(out["buses"].([]object)) != 0 {
		t.Fatal(out)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	out = s.macTopology(ctx, func(context.Context) (*stationusb.MacTree, error) { return &stationusb.MacTree{}, nil })
	if out["available"] != false {
		t.Fatal("cancelled read accepted")
	}
}

func TestMacUSBCablesAndDownload(t *testing.T) {
	const port, dev = "1-1", "/dev/cu.usbserial-test"
	gen := stationusb.Instance{Node: 20, Address: 5, Vendor: 256, Product: 513}
	d := stationadb.Device{Serial: "BOARD-A", Port: port, Generation: gen}
	tree := &stationusb.MacTree{
		Nodes:       map[string]object{port: {"speed_mbps": 480.0}, "1-2": {"speed_mbps": 12.0}},
		SerialPorts: map[string]string{dev: "1-2"},
		CalloutIDs:  map[string]uint64{dev: 10},
		ADB:         map[string]stationusb.Instance{port: gen}, Instances: map[string]stationusb.Instance{port: gen, "1-2": {Node: 11, Address: 12}},
		Sessions: map[string]uint64{port: 234},
	}
	snap := macSnapshot(tree)
	snap.companion = func(path string) string {
		if path != port {
			t.Fatal(path)
		}
		return "1-4"
	}
	s := &Station{config: Options{ADB: &stationadb.Client{Generation: func(string) stationusb.Instance { t.Fatal("extra registry read"); return stationusb.Instance{} }}}}
	b := &board{record: stationtask.BoardRecord{Serial: d.Serial}, adbPath: port}
	v := view{b: b, a: &attachment{board: b, port: stationuart.Port{Device: dev}, callout: "10:11:12"}}
	v.a.verifiedADB.Store(&d)
	wiring := func() object { return s.usbWiringWithSnapshot(v, object{"dev": dev}, usbPresence{}, snap) }
	adbLink := child(wiring(), "adb")
	serial := child(wiring(), "serial")
	if adbLink["current"] != true || adbLink["path"] != port || adbLink["speed_mbps"] != 480.0 || serial["path"] != "1-2" || serial["speed_mbps"] != 12.0 {
		t.Fatal(wiring())
	}
	adb := controlledDownload{adb: &d}
	loader := controlledDownload{previous: &flashSource{port: port, instance: "00000000000000ea"}}
	for _, source := range []*controlledDownload{&adb, &loader} {
		if source.macDownloadHint(snap) != "1.4" || source.macSourceGone(snap) || source.macSourceGone(nil) || source.macSourceGone(&usbSnapshot{}) {
			t.Fatal("hint not tied to source", source)
		}
	}
	delete(tree.Instances, port)
	delete(tree.ADB, port)
	delete(tree.Sessions, port)
	if child(wiring(), "adb")["state"] != "last_verified" || child(wiring(), "adb")["current"] != false {
		t.Fatal(wiring())
	}
	for _, source := range []*controlledDownload{&adb, &loader} {
		if source.macDownloadHint(snap) != "" || source.macSourceGone(snap) {
			t.Fatal("missing metadata is not proof of disconnect")
		}
	}
	gen.Node++
	tree.Instances[port], tree.ADB[port], tree.Sessions[port] = gen, gen, 235
	for _, source := range []*controlledDownload{&adb, &loader} {
		if source.macDownloadHint(snap) != "" || !source.macSourceGone(snap) {
			t.Fatal("accepted reused address")
		}
	}
	if child(wiring(), "adb")["current"] != false {
		t.Fatal("recycled USB generation")
	}
}
func TestMacUSBDownloadMissingBranch(t *testing.T) {
	const data = `<plist><array><dict><key>locationID</key><integer>0</integer><key>IORegistryEntryChildren</key><array>
		<dict><key>IOObjectClass</key><string>IOUSBHostDevice</string><key>locationID</key><integer>0</integer>
		<key>PortNum</key><integer>1</integer><key>bDeviceClass</key><integer>9</integer></dict></array></dict></array></plist>`
	tree, err := stationusb.MacTopology(strings.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	snap := macSnapshot(tree)
	for path, gone := range map[string]bool{"1-1": false, "1-1.4": false, "1-10.4": true, "2-4": false} {
		adb := controlledDownload{adb: &stationadb.Device{Port: path}}
		loader := controlledDownload{previous: &flashSource{port: path, instance: "00000000000000ea"}}
		if adb.macSourceGone(snap) != gone || loader.macSourceGone(snap) != gone {
			t.Error(path, "wrong disconnect evidence")
		}
	}
}

func TestMacFlashSnapshot(t *testing.T) {
	gen := stationusb.Instance{Node: 20, Address: 5, Vendor: 256, Product: 513}
	tree := &stationusb.MacTree{Nodes: map[string]object{"1-3.4": {"speed_mbps": 5000.0}}, Instances: map[string]stationusb.Instance{"1-3.4": gen}, Sessions: map[string]uint64{"1-3.4": 234}}
	snap := macSnapshot(tree)
	serial := "DEMO"
	makeRow := func(session string, address int) flashRow {
		doc, err := json.Marshal(object{"device": object{"usb_address": address, "vendor_id": 256, "product_id": 513, "port_path": []int{1, 3, 4}, "usb_instance": session}, "mode": "loader"})
		if err != nil {
			t.Fatal(err)
		}
		return flashRow{Serial: &serial, Present: true, Seen: 11, Document: doc}
	}
	current := makeRow("00000000000000ea", 5)
	previous := makeRow("00000000000000eb", 5)
	read := func(rows ...flashRow) usbPresence { return snap.observations(rows, 12, snap.inspect)[serial] }
	for _, row := range []flashRow{previous, makeRow("", 5), makeRow("00000000000000ea", 6)} {
		if p := read(row); p.Verified || p.SpeedMbps != 0 {
			t.Fatal("stale selector", p)
		}
	}
	if p := read(previous, current); !p.Verified || p.Ambiguous || p.SpeedMbps != 5000.0 {
		t.Fatal(p)
	}
	if p := read(current, current); !p.Ambiguous || p.Verified {
		t.Fatal(p)
	}
	delete(tree.Sessions, "1-3.4")
	if p := read(current); p.Verified {
		t.Fatal("missing session", p)
	}
}
