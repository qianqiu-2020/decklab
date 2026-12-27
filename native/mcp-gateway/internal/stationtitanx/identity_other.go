//go:build !linux && !windows && !darwin

package stationtitanx

func machineIdentity() []byte { return nil }
