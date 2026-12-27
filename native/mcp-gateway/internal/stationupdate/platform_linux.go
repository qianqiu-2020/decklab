package stationupdate

import (
	"context"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

func (s *Service) available() bool {
	fi, e := os.Lstat(s.socket)
	return e == nil && fi.Mode()&os.ModeSocket != 0 && fi.Sys().(*syscall.Stat_t).Uid == 0 && writable(s.socket)
}
func (s *Service) submit(ctx context.Context, r request) error { return s.submitLinux(ctx, r) }

// MacAgentPID is inert in the Linux station and portable launcher tests.
func MacAgentPID(int) {}

func (s *Service) installWindows(context.Context, request, packages, func() error, bool) error {
	return errUnavailable
}

func privileged() bool { return os.Geteuid() == 0 }

func quietInput() error {
	f, e := os.Open(os.DevNull)
	if e != nil {
		return e
	}
	defer f.Close()
	return unix.Dup2(int(f.Fd()), 0)
}
