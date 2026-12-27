//go:build !darwin

package stationupdate

func (s *Service) macInterrupted(object) bool { return false }
