//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationusb"
)

func TestMacDirectoryUSBSnapshot(t *testing.T) {
	f := apiStation(t, false)
	s := f.s
	channel := &simulatedCommand{}
	s.config.ADB = channel.client()
	const path = "2-3"
	gen := s.config.ADB.Generation(path)
	d := stationadb.Device{Serial: f.a.serial(), Port: path, BootID: sampleBoot, Generation: gen}
	f.a.verifiedADB.Store(&d)
	tree := &stationusb.MacTree{
		Nodes:     map[string]object{path: {"speed_mbps": 480.0}, "1-1": {"serial_state": "no_callout", "usb_id": "1a86:7523"}},
		Instances: map[string]stationusb.Instance{path: gen},
		ADB:       map[string]stationusb.Instance{path: gen},
	}
	reads := 0
	failed := false
	s.readUSB = func(context.Context) (*usbSnapshot, error) {
		reads++
		if failed {
			return nil, errors.New("inventory unavailable")
		}
		return macSnapshot(tree), nil
	}
	get := func(restricted bool) (object, []object) {
		reply := s.inventory(t.Context(), false, restricted)
		rows := reply["devices"].([]object)
		if reply["registry_degraded"] != false || len(rows) != 1 {
			t.Fatal("missing fixture")
		}
		return child(rows[0], "usb_wiring"), reply["usb_serial_warnings"].([]object)
	}
	if w, warnings := get(true); reads != 0 || len(w) != 0 || len(warnings) != 0 {
		t.Fatal("restricted request consulted host USB", w, warnings)
	}
	w, warnings := get(false)
	if adb := child(w, "adb"); reads != 1 || adb["current"] != true || adb["path"] != path || adb["speed_mbps"] != 480.0 || len(warnings) != 1 || warnings[0]["chip"] != "CH340" {
		t.Fatal("current transport or driver hint missing", w, warnings)
	}
	gen.Node++
	tree.Instances[path], tree.ADB[path] = gen, gen
	delete(tree.Nodes, "1-1")
	if w, warnings = get(false); reads != 2 || len(warnings) != 0 || child(w, "adb")["current"] != false {
		t.Fatal("retained prior USB visit or warnings", w, warnings)
	}
	failed = true
	if w, warnings = get(false); reads != 3 || len(warnings) != 0 || child(w, "adb")["current"] != false || channel.probes.Load() != 0 {
		t.Fatal("unavailable USB reused old observation or probed", w, warnings)
	}
}

func TestMacUSBHTTPDiagnostics(t *testing.T) {
	f := apiStation(t, false)
	const path = "1-4"
	var reads atomic.Int32
	f.s.readUSB = func(context.Context) (*usbSnapshot, error) {
		count := reads.Add(1)
		if count > 3 {
			return nil, errors.New("fixture unavailable")
		}
		disk := object{"path": path, "usb_id": "0001:0002", "children": []object{}, "bindings": []object{}}
		return macSnapshot(&stationusb.MacTree{
			Nodes:     map[string]object{path: disk},
			Buses:     []object{{"bus": 1, "children": []object{disk}}},
			Instances: map[string]stationusb.Instance{path: {Node: 8, Address: 4, Vendor: 1, Product: 2}},
			Storage:   map[string]map[uint64]stationusb.MacByteCounts{path: {1: {Written: uint64(count) * 4096}}},
		}), nil
	}
	// The demo never inspects the host, even if its collector was given
	// a native reader. The private fixture uses its own snapshots below.
	demo := &Station{config: Options{simulated: true}, readUSB: f.s.readUSB}
	for _, endpoint := range []string{"usb-topology", "usb-throughput"} {
		got, err := demo.usbStatus(request{ctx: t.Context(), owner: true, path: endpoint})
		if err != nil || got["available"] != false || reads.Load() != 0 {
			t.Fatal("simulated workstation reached the native reader", endpoint, err, got)
		}
		if status, _, _ := f.s.handle(request{ctx: t.Context(), path: endpoint}); status != 403 || reads.Load() != 0 {
			t.Fatal("restricted diagnostics reached the native reader", endpoint)
		}
	}
	topology := f.call(t, "usb-topology", nil, 200)
	if topology["available"] != true || topology["platform"] != "darwin" || topology["throughput_scope"] != "payload" || len(topology["buses"].([]any)) != 1 || reads.Load() != 1 {
		t.Fatal("missing USB directory", topology)
	}
	rates := f.call(t, "usb-throughput", nil, 200)
	row := child(child(rates, "devices"), path)
	if rates["available"] != true || rates["throughput_scope"] != "payload" || row["supported"] != true || row["tx_bytes_per_second"].(float64) <= 0 || row["rx_bytes_per_second"] != 0.0 || reads.Load() != 3 {
		t.Fatal("missing storage delta", rates)
	}
	for _, endpoint := range []string{"usb-topology", "usb-throughput"} {
		failed := f.call(t, endpoint, nil, 200)
		if failed["available"] != false || failed["devices"] != nil || failed["reason"] == "fixture unavailable" {
			t.Fatal("stale data after read error", failed)
		}
	}
}
