//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"decklab/mcp-gateway/internal/stationusb"
)

func platformUSB(ctx context.Context) (*usbSnapshot, error) {
	tree, err := stationusb.ReadMacUSB(ctx)
	if err != nil {
		return nil, err
	}
	return macSnapshot(tree), nil
}

func downloadCompanion(string) string { return "" }

func (s *Station) usbStatus(r request) (object, error) {
	if r.path == "usb-throughput" {
		return object{"available": false, "platform": "darwin", "reason": "macOS 暂不支持 USB 吞吐量采样。"}, nil
	}
	return s.macTopology(r.ctx, stationusb.ReadMacUSB), nil
}
