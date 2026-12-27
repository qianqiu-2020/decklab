//go:build decklab_registry_slice

package main

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// Use only the service's private runtime directory. Never fall back to a
// shared temporary directory or periodically write the data disk.
func collectorCheckpoint(dir string) string {
	if !filepath.IsAbs(dir) || strings.Contains(dir, ":") {
		return ""
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0022 != 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return ""
	}
	var fs unix.Statfs_t
	if unix.Statfs(dir, &fs) != nil || fs.Type != unix.TMPFS_MAGIC {
		return ""
	}
	return filepath.Join(dir, "collector-observed.json")
}
