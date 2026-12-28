//go:build !windows

package main

import "os/exec"

func hideADBWindow(*exec.Cmd) {}
