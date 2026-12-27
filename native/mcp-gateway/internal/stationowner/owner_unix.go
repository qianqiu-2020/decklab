//go:build linux || darwin

package stationowner

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

// OwnsSettings prevents an offline reset as root from publishing a new
// mode-0600 file that the unprivileged service can no longer read.
func OwnsSettings(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Sys().(*syscall.Stat_t).Uid == uint32(os.Geteuid())
}

func openLock(path string) (*os.File, error) {
	if os.Geteuid() != 0 {
		return os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	}
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if !errors.Is(err, os.ErrNotExist) {
		return file, err
	}
	base := filepath.Dir(path)
	info, err := os.Stat(filepath.Join(base, "registry.sqlite3"))
	if errors.Is(err, os.ErrNotExist) {
		info, err = os.Stat(base)
	}
	if err != nil {
		return nil, err
	}
	owner := info.Sys().(*syscall.Stat_t)
	if owner.Uid == 0 {
		return os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	}

	// Match the offline administrator. Publish the service-owned inode
	// without replacing a lock another process may already hold.
	stage, err := os.CreateTemp(base, ".collector-lock-")
	if err != nil {
		return nil, err
	}
	defer os.Remove(stage.Name())
	defer stage.Close()
	if err := stage.Chown(int(owner.Uid), int(owner.Gid)); err != nil {
		return nil, err
	}
	if err := stage.Chmod(0o600); err != nil {
		return nil, err
	}
	if err := os.Link(stage.Name(), path); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	return os.OpenFile(path, os.O_RDWR, 0)
}

func acquireFile(file *os.File) error {
	err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	if errors.Is(err, unix.EWOULDBLOCK) {
		return ErrBusy
	}
	return err
}

func releaseFile(file *os.File) error {
	return file.Close()
}
