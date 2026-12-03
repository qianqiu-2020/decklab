package stationdriver

import (
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

func driverCommand(argv []string) *exec.Cmd {
	command := exec.Command(argv[0], argv[1:]...)
	command.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	return command
}
