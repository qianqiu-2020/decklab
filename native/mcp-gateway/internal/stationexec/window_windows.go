// Package stationexec keeps background station helpers off the desktop.
package stationexec

import (
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

// NoWindow leaves the command's standard streams and inherited handles intact.
// A parent without a console would otherwise create a window for each helper.
func NoWindow(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_NO_WINDOW
}
