//go:build decklab_registry_slice

package main

import (
	"testing"
)

func TestStationBindAddress(t *testing.T) {
	for raw, want := range map[string]string{"localhost": "127.0.0.1", "LOCALHOST": "127.0.0.1", "::1": "::1", "0.0.0.0": "0.0.0.0", "example.test": "example.test"} {
		if got := stationBindAddress(raw); got != want {
			t.Errorf("%s: %s", raw, got)
		}
	}
}
