//go:build !linux && !windows

package stationtitanx

func machineIdentity() []byte { return nil }
