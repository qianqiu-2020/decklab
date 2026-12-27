//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"errors"
	"time"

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
	// A simulated station must not bypass its own USB source to read the host.
	read := func(ctx context.Context) (*stationusb.MacTree, error) {
		snap := s.directoryUSB(ctx)
		if snap == nil || snap.mac == nil {
			return nil, errors.New("USB inventory unavailable")
		}
		return snap.mac, nil
	}
	if r.path == "usb-throughput" {
		return s.macRates(r.ctx, read, time.Second), nil
	}
	return s.macTopology(r.ctx, read), nil
}
