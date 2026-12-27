//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"cmp"
	"slices"

	"decklab/mcp-gateway/internal/stationusb"
)

// Report only a missing BSD callout observed in this topology. A USB
// descriptor is neither proof of a driver failure nor a board identity.
func macSerialWarnings(tree *stationusb.MacTree) []object {
	out := []object{}
	if tree == nil {
		return out
	}
	for path, n := range tree.Nodes {
		if n["serial_state"] != "no_callout" || !stationusb.ValidPath(path) {
			continue
		}
		chip := "USB CDC"
		switch n["usb_id"] {
		case "1a86:7523":
			chip = "CH340"
		case "1a86:55d4":
			chip = "WCH"
		case "10c4:ea60", "10c4:ea70":
			chip = "CP210x"
		case "067b:2303":
			chip = "PL2303"
		case "0403:6001", "0403:6010", "0403:6011", "0403:6014", "0403:6015":
			chip = "FTDI"
		}
		out = append(out, object{"port": path, "chip": chip, "platform": "darwin"})
	}
	slices.SortFunc(out, func(a, b object) int { return cmp.Compare(text(a, "port"), text(b, "port")) })
	return out
}
