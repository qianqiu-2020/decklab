//go:build decklab_registry_slice

package stationcore

import (
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationuart"
	"decklab/mcp-gateway/internal/stationusb"
)

// A user station owns the serial reader, not the USB driver. Never reset a
// hub, evict another reader, or disconnect other interfaces on the adapter.
func (s *Station) platformRescue() rescueHelper {
	return rescueHelper{reopen: true, snapshot: func(dir string, p stationuart.Port) *stationtask.RescueAttachment {
		if !stationuart.MacCallout(p.Device) || !stationuart.Attached(dir, p) {
			return nil
		}
		tree, err := stationusb.ReadMacUSB(s.ctx)
		if err != nil || !stationuart.Attached(dir, p) {
			return nil
		}
		return macRescueAttachment(tree, p)
	}}
}
