//go:build decklab_registry_slice

package stationcore

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationuart"
	"decklab/mcp-gateway/internal/stationusb"
)

func TestWindowsUSBTree(t *testing.T) {
	in := stationuart.WindowsUSBInventory{Buses: []stationuart.WindowsUSBBus{{Bus: 1, HubPorts: 4}}, Devices: []stationuart.WindowsUSBDevice{
		{Path: "1-1", HubPorts: 3}, {Path: "1-1.2", Instance: "new", Serial: "sensitive-descriptor"},
	}}
	tree := windowsNodes(in)
	if tree == nil || len(tree.buses[0]["children"].([]object)) != 1 {
		t.Fatal("hub tree")
	}
	raw, e := json.Marshal(tree.buses)
	if e != nil || bytes.Contains(raw, []byte("sensitive-descriptor")) {
		t.Fatal("private serial in tree")
	}
	rows := "sensitive-descriptor device transport_id:18\n"
	if len(debugRows(rows+rows)) != 0 || len(debugRows(rows+"other device transport_id:18\n")) != 0 {
		t.Fatal("ambiguous ADB descriptor")
	}
	client := &stationadb.Client{
		Listing:  func(context.Context) (string, error) { return rows, nil },
		ExtraUSB: func(context.Context) ([]string, error) { return []string{"18"}, nil },
		Identify: func(context.Context, string) (stationadb.Device, error) {
			return stationadb.Device{Serial: "demo", BootID: "00000000-0000-4000-8000-000000000000"}, nil
		},
	}
	run := func(instance string) int {
		tree := windowsNodes(in)
		bindWindowsDebug(t.Context(), client, tree, in, func(bool) (stationuart.WindowsUSBInventory, error) {
			changed := in
			changed.Devices = append([]stationuart.WindowsUSBDevice(nil), in.Devices...)
			changed.Devices[1].Instance = instance
			return changed, nil
		}, func(sn string) object { return object{"serial": sn} })
		return len(tree.nodes["1-1.2"]["bindings"].([]object))
	}
	if run("other") != 0 || run("new") != 1 {
		t.Fatal("USB evidence revalidation")
	}
	client.ExtraUSB = func(context.Context) ([]string, error) { return nil, nil }
	if run("new") != 0 {
		t.Fatal("not a verified USB endpoint")
	}
}

func TestExcludedSerialUSBTopology(t *testing.T) {
	in := stationuart.WindowsUSBInventory{
		Buses: []stationuart.WindowsUSBBus{{Bus: 1, HubPorts: 2}},
		Devices: []stationuart.WindowsUSBDevice{
			{Path: "1-1", HubPorts: 3}, {Path: "1-1.1", Product: "sensor"},
			{Path: "1-1.2", Product: "shared"}, {Path: "1-1.3", Product: "board"},
		},
		SerialPorts: map[string]string{"COM1": "1-1.1", "COM2": "1-1.2", "COM3": "1-1.2", "COM4": "1-1.3"},
	}
	s := &Station{config: Options{ExcludedSerial: []string{"COM1", "COM2", "COM4"}}}
	s.filterSerialPorts(nil)
	tree := windowsNodes(in)
	addWindowsBinding(tree.nodes["1-1.3"], object{"kind": "flash"})
	s.hideSerialUSB(tree.buses, in.SerialPorts)
	nodes := tree.nodes["1-1"]["children"].([]object)
	if len(nodes) != 2 || nodes[0]["product"] != "shared" || nodes[1]["product"] != "board" {
		t.Fatal("dedicated sensor must disappear without hiding shared USB devices")
	}
}

func TestWindowsFlashTopology(t *testing.T) {
	serial := "DEMO"
	row := flashRow{Serial: &serial, Present: true, Seen: 11, Document: json.RawMessage(`{"device":{"usb_address":5,"vendor_id":256,"product_id":513,"port_path":[1,3,4],"usb_serial":"x"},"scan_mode":"loader"}`)}
	read := func(rows []flashRow) usbPresence { return usbObservations(rows, 12, nil)[serial] }
	p := read([]flashRow{row})
	d := stationuart.WindowsUSBDevice{DeviceNumber: 5, USBID: "0100:0201", Path: "2-3.4", Serial: "X"}
	if !p.Verified || p.Path != "1-3.4" || p.Mode != "loader" || !windowsFlashMatch(d, p) {
		t.Fatal(p)
	}
	d.DeviceNumber++
	if windowsFlashMatch(d, p) {
		t.Fatal("replaced USB device")
	}
	if !read([]flashRow{row, row}).Ambiguous {
		t.Fatal("duplicate verified board")
	}
	if usbObservations([]flashRow{row}, 27, nil)[serial].Verified {
		t.Fatal("stale")
	}
	linux := usbObservations([]flashRow{row}, 12, func(string) (stationusb.Instance, float64) {
		return stationusb.Instance{Node: 42, Vendor: 256, Product: 513, Address: 7}, 480
	})
	if linux[serial].Verified {
		t.Fatal("moved device")
	}
	row.Serial = nil
	row.Document = json.RawMessage(`{"device":{"port_path":[1,3,4]},"uart_link":{"serial":"DEMO","state":"linked"}}`)
	if read([]flashRow{row}).Verified {
		t.Fatal("missing echo connection")
	}
}
