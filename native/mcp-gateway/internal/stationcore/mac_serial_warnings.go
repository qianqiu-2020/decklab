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
		chip := cmp.Or(stationusb.MacSerialChip(text(n, "usb_id")), "USB CDC")
		out = append(out, object{"port": path, "chip": chip, "platform": "darwin"})
	}
	slices.SortFunc(out, func(a, b object) int { return cmp.Compare(text(a, "port"), text(b, "port")) })
	return out
}
