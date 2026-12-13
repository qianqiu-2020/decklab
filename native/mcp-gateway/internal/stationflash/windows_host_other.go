//go:build !windows

package stationflash

import "os/exec"

func StartWebHost(cmd *exec.Cmd) (func() bool, error) { return startGroup(cmd) }
