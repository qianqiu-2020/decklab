//go:build !windows

package stationterm

import "os/exec"

func hide(*exec.Cmd) {}
