//go:build decklab_registry_slice

package stationwindows

import (
	"context"
	"os"
	"os/signal"
	"syscall"
	"time"

	"decklab/mcp-gateway/internal/desktopentry"
	"golang.org/x/sys/windows"
)

// Console close events have a short OS deadline. Give the parent a chance
// to signal EOF on the private child pipes before Windows tears down the job.
func Console() (context.Context, func()) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	done := make(chan struct{})
	handler := windows.NewCallback(func(event uint32) uintptr {
		switch event {
		case windows.CTRL_BREAK_EVENT, windows.CTRL_CLOSE_EVENT, windows.CTRL_LOGOFF_EVENT, windows.CTRL_SHUTDOWN_EVENT:
			stop()
			select {
			case <-done:
			case <-time.After(4500 * time.Millisecond):
			}
			return 1
		}
		return 0
	})
	api := windows.NewLazySystemDLL("kernel32.dll").NewProc("SetConsoleCtrlHandler")
	ok, _, _ := api.Call(handler, 1)
	return ctx, func() {
		close(done)
		if ok != 0 {
			api.Call(handler, 0)
		}
		stop()
	}
}
func OpenBrowser(r Ready, setup bool) {
	if target := r.BrowserURL(setup); target != "" {
		url, e := windows.UTF16PtrFromString(desktopentry.URL(target))
		if e == nil {
			_ = windows.ShellExecute(0, nil, url, nil, nil, windows.SW_SHOWNORMAL)
		}
	}
}
