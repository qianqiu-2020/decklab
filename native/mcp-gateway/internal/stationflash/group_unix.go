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
		// On Darwin an exiting group can briefly return EPERM before
		// Wait reaps the last member. Never treat EPERM as proof of exit
		// or send another signal. Only ESRCH releases the USB reservation.
		if e != nil && !errors.Is(e, syscall.EPERM) {
			return false
		}
		for range 100 {
			if errors.Is(syscall.Kill(pg, 0), syscall.ESRCH) {
				return true
			}
			time.Sleep(10 * time.Millisecond)
		}
		return false
	}, nil
}
