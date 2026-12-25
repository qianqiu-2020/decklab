package stationdesktop

import (
	"os"
	"os/exec"
	"syscall"
)

func inheritVNC(cmd *exec.Cmd, screen, actions *os.File) ([]uintptr, error) {
	// Only the worker ends are inheritable, and the parent closes both
	// as soon as Start returns (including failure).
	pipes := []uintptr{screen.Fd(), actions.Fd()}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	for _, fd := range pipes {
		handle := syscall.Handle(fd)
		if err := syscall.SetHandleInformation(handle, syscall.HANDLE_FLAG_INHERIT, syscall.HANDLE_FLAG_INHERIT); err != nil {
			return nil, err
		}
		cmd.SysProcAttr.AdditionalInheritedHandles = append(cmd.SysProcAttr.AdditionalInheritedHandles, handle)
	}
	return pipes, nil
}
