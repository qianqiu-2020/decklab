//go:build decklab_registry_slice

package stationcore

import (
	"context"

	"decklab/mcp-gateway/internal/stationuart"
	"decklab/mcp-gateway/internal/stationusb"
)

func platformCallouts(ctx context.Context, ports []stationuart.Port) map[string]observedCallout {
	for _, p := range ports {
		if stationuart.MacCallout(p.Device) {
			tree, err := stationusb.ReadMacUSB(ctx)
			if err == nil {
				return macObservations(tree)
			}
			break
		}
	}
	return nil
}
