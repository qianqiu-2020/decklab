//go:build decklab_registry_slice

package stationcore

import (
	"decklab/mcp-gateway/internal/stationuart"
	"decklab/mcp-gateway/internal/stationusb"
)

func downloadCompanion(string) string { return "" }

func (s *Station) usbStatus(r request) (object, error) {
	if r.path == "usb-throughput" {
		return stationusb.WindowsThroughput(r.ctx), nil
	}
	return s.windowsTopology(r.ctx, stationuart.ReadWindowsUSB), nil
}
