//go:build linux || darwin

package stationboard

import (
	"strconv"
	"syscall"
)

func PortIdentity(path string) ([3]uint64, bool) {
	var st syscall.Stat_t
	if syscall.Stat(path, &st) != nil || st.Mode&syscall.S_IFMT != syscall.S_IFCHR {
		return [3]uint64{}, false
	}
	return [3]uint64{uint64(st.Dev), st.Ino, uint64(st.Rdev)}, true
}
func characterKey(port string) string {
	if id, ok := PortIdentity(port); ok {
		return "tty:" + strconv.FormatUint(id[2], 10)
	}
	return ""
}
