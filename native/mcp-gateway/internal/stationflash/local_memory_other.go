//go:build !linux && !windows

package stationflash

func importMemoryAvailable() bool { return false }
