//go:build decklab_registry_slice

package stationcore

import "golang.org/x/sys/unix"

func bootID() string {
	// A failed query must not allow adoption of an earlier boot's readers.
	id, _ := unix.Sysctl("kern.bootsessionuuid")
	return id
}

func uptime() float64 {
	var ts unix.Timespec
	if unix.ClockGettime(unix.CLOCK_MONOTONIC, &ts) != nil {
		return -1
	}
	return float64(ts.Nano()) / 1e9
}

func disk(dir string) (uint64, uint64, bool) {
	var st unix.Statfs_t
	if unix.Statfs(dir, &st) != nil || st.Bsize == 0 {
		return 0, 0, false
	}
	return st.Blocks * uint64(st.Bsize), st.Bavail * uint64(st.Bsize), true
}
