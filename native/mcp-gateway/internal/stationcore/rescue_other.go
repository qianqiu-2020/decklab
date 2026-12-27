//go:build decklab_registry_slice && !linux && !darwin

package stationcore

func (s *Station) platformRescue() rescueHelper { return rescueHelper{} }
