//go:build decklab_registry_slice

package stationcore

import (
	"time"

	"decklab/mcp-gateway/internal/stationuart"
)

// ReleaseWindows runs on console cancellation, before waiting for active HTTP
// requests and jobs. Do not close the descriptor here: only readGeneration
// can drain its final frame and release the handle after the last writer.
func (s *Station) ReleaseWindows() {
	s.stop()
	s.scan.Lock()
	defer s.scan.Unlock()
	for _, a := range s.ports {
		if a.stopping.Load() {
			continue
		}
		a.halt()
		p := &a.pause
		p.mu.Lock()
		if p.request == nil {
			if a.serial() != "" && time.Now().After(a.switchDeadline()) {
				a.exitBoard = a.board
			}
			a.device.CancelPending()
		}
		p.mu.Unlock()
	}
}

// Called under Station.scan with a fresh SetupAPI snapshot. A reassigned
// COM number may be adopted at the next boot by stable USB identity, but
// a replacement during shutdown must not inherit this terminal snapshot.
func (s *Station) windowsHandoff(ports []stationuart.Port) []priorConnection {
	byKey := map[string]stationuart.Port{}
	ambiguous := map[string]bool{}
	for _, p := range ports {
		if _, ok := byKey[p.Key]; ok {
			ambiguous[p.Key] = true
		}
		byKey[p.Key] = p
	}
	var records []priorConnection
	for key, a := range s.ports {
		if a.exitBoard == nil || a.exitBoard != a.board || ambiguous[key] || byKey[key] != a.port || !time.Now().After(a.switchDeadline()) {
			continue
		}
		records = append(records, priorConnection{Key: key, Device: a.port.Device, Serial: a.serial(), Identity: a.port.Identity[:]})
	}
	return records
}
