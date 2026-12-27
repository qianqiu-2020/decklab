//go:build decklab_registry_slice && !windows && !linux && !darwin

package stationcore

func bootID() string  { return "" }
func uptime() float64 { return -1 }
