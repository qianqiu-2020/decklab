//go:build !linux && !darwin

package stationupdate

func readMacLock(string) (func(), error) { return nil, errUnavailable }
