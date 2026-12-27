package stationflash

import (
	"context"

	"decklab/mcp-gateway/internal/stationusb"
)

func observeUSB(ctx context.Context, port, instance string, start Document) usbMonitor {
	return sampleMacUSB(ctx, port, instance, start, stationusb.ReadMacUSB)
}
