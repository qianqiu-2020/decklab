//go:build !darwin && !linux

package usbstat

import "os/exec"

func Attach(*exec.Cmd) func() { return func() {} }
