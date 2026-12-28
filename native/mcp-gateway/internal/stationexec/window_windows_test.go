package stationexec

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestNoWindowPreservesHelperStreams(t *testing.T) {
	const child = "DECKLAB_TEST_WINDOWLESS_CHILD"
	if os.Getenv(child) == "1" {
		// A background child can still have a console code page. Check
		// whether it has a visible console window, including on Session 0.
		hwnd, _, _ := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetConsoleWindow").Call()
		if hwnd != 0 {
			visible, _, _ := windows.NewLazySystemDLL("user32.dll").NewProc("IsWindowVisible").Call(hwnd)
			if visible != 0 {
				t.Fatal("station helper opened a visible console window")
			}
		}
		if _, err := io.Copy(os.Stdout, os.Stdin); err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(os.Stderr, "status")
		return
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestNoWindowPreservesHelperStreams$")
	cmd.Env = append(os.Environ(), child+"=1")
	cmd.Stdin = strings.NewReader("request")
	var out, diagnostic bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &diagnostic
	attr := &syscall.SysProcAttr{CreationFlags: windows.CREATE_DEFAULT_ERROR_MODE}
	cmd.SysProcAttr = attr
	NoWindow(cmd)
	if cmd.SysProcAttr != attr || attr.CreationFlags != windows.CREATE_DEFAULT_ERROR_MODE|windows.CREATE_NO_WINDOW {
		t.Fatal("lost existing process attributes")
	}
	if err := cmd.Run(); err != nil || !strings.HasPrefix(out.String(), "request") || diagnostic.String() != "status" {
		t.Fatalf("helper: %v, output %q, diagnostic %q", err, out.String(), diagnostic.String())
	}
}
