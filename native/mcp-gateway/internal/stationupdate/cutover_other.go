//go:build !linux && !darwin

package stationupdate

func readMacCutover(string) (func(), error) { return nil, errUnavailable }
