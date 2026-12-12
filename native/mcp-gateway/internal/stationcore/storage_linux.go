//go:build decklab_registry_slice

package stationcore

import "golang.org/x/sys/unix"

func disk(dir string) (uint64, uint64, bool) {
	var status unix.Statfs_t
	if unix.Statfs(dir, &status) != nil {
		return 0, 0, false
	}
	return status.Blocks * uint64(status.Frsize), status.Bavail * uint64(status.Frsize), true
}
