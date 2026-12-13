//go:build !windows

package stationflash

import (
	"errors"
	"os/exec"
	"syscall"
	"time"
)

func startGroup(cmd *exec.Cmd) (func() bool, error) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if e := cmd.Start(); e != nil {
		return nil, e
	}
	pg := -cmd.Process.Pid
	return func() bool {
		e := syscall.Kill(pg, syscall.SIGKILL)
		if errors.Is(e, syscall.ESRCH) {
			return true
		}
		if e != nil {
			return false
		}
		// Wait runs concurrently, so zombies in the root group have a
		// chance to disappear before releasing the USB reservation.
		for range 100 {
			if errors.Is(syscall.Kill(pg, 0), syscall.ESRCH) {
				return true
			}
			time.Sleep(10 * time.Millisecond)
		}
		return false
	}, nil
}
