//go:build !linux && !windows && !(darwin && arm64)

package stationflash

func importMemoryAvailable() bool { return false }
