//go:build decklab_registry_slice && !linux

package stationcore

func (s *Station) platformRescue() rescueHelper { return rescueHelper{} }
