//go:build !windows

package stationdriver

import "os/exec"

func driverCommand(argv []string) *exec.Cmd {
	return exec.Command(argv[0], argv[1:]...)
}
