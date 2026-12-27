//go:build !linux && !darwin

package stationuart

// Windows holds an exclusive COM handle. Never open a second one to test it.
func ExternalReaders([]Port) map[Port]*Conflict { return nil }
