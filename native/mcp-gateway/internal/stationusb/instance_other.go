//go:build !linux

package stationusb

import "os"

func nodeID(os.FileInfo) uint64 { return 0 }
