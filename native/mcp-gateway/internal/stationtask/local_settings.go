//go:build decklab_registry_slice

package stationtask

import "context"

func (r *LocalRegistry) SettingsActivity(ctx context.Context) (stationActivity, error) {
	return useLocal(ctx, r, false, readStationActivity)
}

func (r *LocalRegistry) BoardTaskActivity(ctx context.Context) (map[string]bool, error) {
	return readLocal(ctx, r, "device-activity", readBoardTaskActivity)
}
