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
		"2-2":     {"serial_state": "no_callout", "usb_id": "0000:0000"},
		"2-1":     {"serial_state": "unbound", "usb_id": "0403:6001"},
		"1-1":     {"serial_state": "connected", "usb_id": "10c4:ea60"},
		"1-2":     {"usb_id": "1a86:7523"},
		"invalid": {"serial_state": "no_callout"},
	}}
	want := []object{
		{"port": "2-2", "chip": "USB CDC", "platform": "darwin"},
		{"port": "2-3", "chip": "CH340", "platform": "darwin"},
	}
	if got := macSerialWarnings(tree); !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
	if got := macSnapshot(tree).warnings; !reflect.DeepEqual(got, want) {
		t.Fatal("empty serial directory lost USB warnings", got)
	}
	tree.Nodes["2-2"]["serial_state"] = "unbound"
	delete(tree.Nodes, "2-3")
	if len(macSerialWarnings(tree)) != 0 || len(macSerialWarnings(nil)) != 0 {
		t.Fatal("retained a missing-callout warning after refresh")
	}
}
