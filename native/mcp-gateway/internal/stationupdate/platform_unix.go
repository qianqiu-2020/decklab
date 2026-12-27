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

// Readers may run concurrently and continue a turn. The CLI and managed
// updater both take an exclusive lock on this inode before stopping Web.
func readMacCutover(path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = unix.Flock(int(f.Fd()), unix.LOCK_SH|unix.LOCK_NB); err != nil {
		f.Close()
		return nil, err
	}
	return func() { f.Close() }, nil
}
