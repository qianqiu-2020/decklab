//go:build decklab_registry_slice

package stationcore

import (
	"context"

	"decklab/mcp-gateway/internal/stationuart"
	"decklab/mcp-gateway/internal/stationusb"
)

func (*Station) channelUSBInstance(ctx context.Context, path string) string {
	if ctx.Err() == nil && stationusb.ValidPath(path) {
		tree, err := stationuart.ReadWindowsUSB(false)
		if err == nil {
			for _, d := range tree.Devices {
				if d.Path == path {
					return d.Instance
				}
			}
		}
	}
	return ""
}

func downloadCompanion(string) string { return "" }

func (s *Station) usbStatus(r request) (object, error) {
	if r.path == "usb-throughput" {
		return stationusb.WindowsThroughput(r.ctx), nil
	}
	return s.windowsTopology(r.ctx, stationuart.ReadWindowsUSB), nil
}
