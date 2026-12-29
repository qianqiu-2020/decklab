//go:build decklab_registry_slice

package stationweb

import (
	"context"
	_ "embed"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

// Embed the same read-only diagnostic shipped for CLI use. The Web process
// never invokes the IT policy helper or evaluates an adjacent script file.
//
//go:embed firewall/Get-decklab-LANFirewall.ps1
var firewallScript string

func inspectFirewall(ctx context.Context, port int) []byte {
	system, err := windows.GetSystemDirectory()
	if err != nil {
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return nil
	}
	// The executable path is data, including when it contains shell syntax.
	script := "$ProgressPreference='SilentlyContinue'; $ErrorActionPreference='Stop'; $checks = @(& {\n" + firewallScript + "\n} -DescribeScope -Program $env:DECKLAB_FIREWALL_PROGRAM -Port " + strconv.Itoa(port) + "); ConvertTo-Json -InputObject $checks -Compress"
	cmd := exec.CommandContext(ctx, filepath.Join(system, "WindowsPowerShell", "v1.0", "powershell.exe"),
		"-NoLogo", "-NoProfile", "-NonInteractive", "-Command", script)
	cmd.Env = append(os.Environ(), "DECKLAB_FIREWALL_PROGRAM="+exe)
	cmd.Dir = system
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	cmd.WaitDelay = time.Second
	data, err := cmd.Output()
	if err != nil {
		return nil
	}
	return data
}
