//go:build !windows

package stationowner

import "context"

// On Unix WithTask already covers the preparation executor.
func TrackImageWorker(ctx context.Context, id string) (context.Context, func(), error) {
	return ctx, func() {}, nil
}
