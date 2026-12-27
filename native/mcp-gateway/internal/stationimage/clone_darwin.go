package stationimage

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// fclonefileat creates the destination. Resolve its parent through the task's
// root and supply only a leaf name, never an unchecked path to the syscall.
func forkFile(src *os.File, dest *os.Root, name string) (*os.File, bool, error) {
	dir, err := dest.Open(filepath.Dir(name))
	if err != nil {
		return nil, false, err
	}
	defer dir.Close()
	parent, leaf := int(dir.Fd()), filepath.Base(name)
	source := int(src.Fd())
	// Unlike a data-only copy, a clone would bring file flags and extended
	// attributes with it. Keep the ordinary sparse copy for those sources.
	var in unix.Stat_t
	if err := unix.Fstat(source, &in); err != nil {
		return nil, false, err
	}
	if in.Mode&unix.S_IFMT != unix.S_IFREG || in.Flags != 0 || in.Mode&0400 == 0 {
		return createFork(dest, name)
	}
	if n, err := unix.Flistxattr(source, nil); err != nil || n != 0 {
		return createFork(dest, name)
	}
	if err := unix.Fclonefileat(source, parent, leaf, unix.CLONE_NOOWNERCOPY); err != nil {
		return createFork(dest, name)
	}
	// Never reopen through a symlink or chmod a linked source. A failure
	// after creation belongs to this task and must not start a second copy.
	fd, err := unix.Openat(parent, leaf, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, false, err
	}
	var out unix.Stat_t
	if unix.Fstat(fd, &out) != nil || out.Mode&unix.S_IFMT != unix.S_IFREG ||
		out.Nlink != 1 || out.Dev == in.Dev && out.Ino == in.Ino {
		unix.Close(fd)
		return nil, false, ErrChanged
	}
	return os.NewFile(uintptr(fd), name), true, nil
}
