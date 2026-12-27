//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"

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
	a := &attachment{port: port, temporary: "example"}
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
