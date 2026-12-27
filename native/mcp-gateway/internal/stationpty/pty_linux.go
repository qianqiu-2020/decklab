package stationpty

import (
	"fmt"

	"golang.org/x/sys/unix"
)

const (
	TCGet = unix.TCGETS
	TCSet = unix.TCSETS
)

func unlock(fd int) (string, error) {
	index, err := unix.IoctlGetInt(fd, unix.TIOCGPTN)
	if err != nil {
		return "", err
	}
	if err := unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0); err != nil {
		return "", err
	}
	return fmt.Sprintf("/dev/pts/%d", index), nil
}
