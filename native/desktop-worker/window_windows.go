package main

import (
	"os/exec"
	"syscall"
)

// The worker owns an ADB subprocess connected by pipes. It never uses a console.
const createNoWindow = 0x08000000

func hideADBWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow}
}
