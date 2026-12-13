//go:build decklab_registry_slice && !windows

package stationowner

func RecordBusy(string, error) bool { return false }
