//go:build !windows

package stationdesktop

import (
	"os"
	"os/exec"
)

func inheritVNC(cmd *exec.Cmd, screen, actions *os.File) ([]uintptr, error) {
	first := uintptr(3 + len(cmd.ExtraFiles))
	cmd.ExtraFiles = append(cmd.ExtraFiles, screen, actions)
	return []uintptr{first, first + 1}, nil
}
