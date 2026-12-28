//go:build !linux && !darwin && !windows

package stationuart

func PortIdentity(string) ([3]uint64, bool) { return [3]uint64{}, false }
