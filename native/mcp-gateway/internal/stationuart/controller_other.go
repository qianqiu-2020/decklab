//go:build !linux && !windows

package stationuart

func ControllerCandidate(string) (string, bool) { return "", false }
