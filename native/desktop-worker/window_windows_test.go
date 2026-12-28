package main

import "testing"

func TestUSBDesktopADBHasNoConsole(t *testing.T) {
	cmd, err := adbCommand([]string{"adb.exe", "-t", "2", "shell", "-T", "fixture"}, "2")
	if err != nil || cmd.SysProcAttr == nil || cmd.SysProcAttr.CreationFlags&createNoWindow == 0 {
		t.Fatalf("background ADB command must not open a console: %v", err)
	}
}
