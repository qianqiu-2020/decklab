//go:build linux || darwin

// Package stationpty allocates local pseudo-terminals for the CLI and
// isolated workstation fixtures. It never enumerates physical ports.
package stationpty

import "golang.org/x/sys/unix"

// Open returns a nonblocking master and the name of its new slave.
// The caller closes the descriptor and configures the slave as needed.
func Open() (int, string, error) {
	fd, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, "", err
	}
	name, err := unlock(fd)
	if err != nil {
		_ = unix.Close(fd)
		return -1, "", err
	}
	return fd, name, nil
}
