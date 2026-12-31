//go:build decklab_registry_slice && !windows

package stationcore

import (
	"context"

	"decklab/mcp-gateway/internal/stationusb"
)

func (s *Station) channelUSBInstance(ctx context.Context, path string) string {
	if !stationusb.ValidPath(path) || ctx.Err() != nil {
		return ""
	}
	id, _ := s.directoryUSB(ctx).inspect(path)
	return id.Key()
}
