//go:build decklab_registry_slice

package stationagent

import (
	"golang.org/x/sys/windows"
	"os/exec"
	"syscall"
)

func init() {
	prepareRunner = func(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW} }
}
