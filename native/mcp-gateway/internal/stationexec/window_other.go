//go:build !windows

package stationexec

import "os/exec"

func NoWindow(*exec.Cmd) {}
