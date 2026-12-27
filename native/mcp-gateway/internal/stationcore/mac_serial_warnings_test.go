//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"reflect"
	"testing"

	"decklab/mcp-gateway/internal/stationusb"
)

func TestMacSerialWarnings(t *testing.T) {
	tree := &stationusb.MacTree{Nodes: map[string]object{
		"2-3":     {"serial_state": "no_callout", "usb_id": "1a86:7523", "product": "untrusted"},
		"2-4":     {"serial_state": "no_callout", "usb_id": "1a86:5523"},
		"2-5":     {"serial_state": "no_callout", "usb_id": "10c4:ea71"},
		"2-6":     {"serial_state": "no_callout", "usb_id": "1a86:7522"},
		"2-2":     {"serial_state": "no_callout", "usb_id": "0000:0000"},
		"2-1":     {"serial_state": "unbound", "usb_id": "0403:6001"},
		"1-1":     {"serial_state": "connected", "usb_id": "10c4:ea60"},
		"1-2":     {"usb_id": "1a86:7523"},
		"invalid": {"serial_state": "no_callout"},
	}}
	want := []object{
		{"port": "2-2", "chip": "USB CDC", "platform": "darwin"},
		{"port": "2-3", "chip": "CH340", "platform": "darwin"},
		{"port": "2-4", "chip": "CH341", "platform": "darwin"},
		{"port": "2-5", "chip": "CP210x", "platform": "darwin"},
		{"port": "2-6", "chip": "CH340", "platform": "darwin"},
	}
	if got := macSerialWarnings(tree); !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
	if got := macSnapshot(tree).warnings; !reflect.DeepEqual(got, want) {
		t.Fatal("empty serial directory lost USB warnings", got)
	}
	tree.Nodes["2-2"]["serial_state"] = "unbound"
	for _, path := range []string{"2-3", "2-4", "2-5", "2-6"} {
		delete(tree.Nodes, path)
	}
	if len(macSerialWarnings(tree)) != 0 || len(macSerialWarnings(nil)) != 0 {
		t.Fatal("retained a missing-callout warning after refresh")
	}
}
