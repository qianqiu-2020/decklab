//go:build linux || darwin

package stationupdate

import (
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

func trusted(path string, dir bool, owner int) error {
	fi, e := os.Lstat(path)
	if e != nil {
		return e
	}
	if dir != fi.IsDir() || !dir && !fi.Mode().IsRegular() || fi.Mode().Perm()&0022 != 0 || int(fi.Sys().(*syscall.Stat_t).Uid) != owner {
		return errInstallation
	}
	return nil
}
func writable(path string) bool { return unix.Access(path, unix.W_OK) == nil }
