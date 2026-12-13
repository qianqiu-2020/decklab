//go:build decklab_registry_slice

package stationtask

import "context"

func (r *LocalRegistry) SettingsActivity(ctx context.Context) (stationActivity, error) {
	return useLocal(ctx, r, false, readStationActivity)
}
