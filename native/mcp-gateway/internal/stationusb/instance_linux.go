package stationusb

import (
	"os"
	"syscall"
)

func nodeID(info os.FileInfo) uint64 {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return st.Ino
	}
	return 0
}
