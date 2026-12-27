//go:build decklab_registry_slice && !linux && !darwin && !windows

package stationcore

func disk(string) (uint64, uint64, bool) { return 0, 0, false }
