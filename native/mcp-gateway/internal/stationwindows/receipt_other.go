//go:build decklab_registry_slice && !windows

package stationwindows

func recordBusy(string, error) bool { return false }
