package stationtray

import (
	"context"
	"errors"
	"runtime"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// A hidden top-level window receives TaskbarCreated when Explorer restarts.
// The supervisor owns it. Neither the web page nor the menu owns any worker.
const (
	trayClass = "DeckLab.Station.Tray"

	iconEvent       = 0x8001 // WM_APP + 1
	reopenEvent     = 0x8002
	readyEvent      = 0x8003
	finishEvent     = 0x8004
	stopResultEvent = 0x8005

	addTimer  = 1
	menuTimer = 2
)

var (
	postMessage   = user32.NewProc("PostMessageW")
	defWindowProc = user32.NewProc("DefWindowProcW")
)

type windowClass struct {
	size, style                        uint32
	proc                               uintptr
	classExtra, windowExtra            int32
	instance, icon, cursor, background uintptr
	menu, name                         *uint16
	smallIcon                          uintptr
}

type message struct {
	window         uintptr
	id             uint32
	wParam, lParam uintptr
	time           uint32
	cursor         point
	private        uint32
}

// Station functions are installed together when the Web process reports
// readiness. A data directory change clears them before the next generation.
type Station struct {
	Base   string
	Status func() (state, target string)
	Stop   func() error
}

type Tray struct {
	root, version string
	quiet         bool
	mutex         windows.Handle
	cancel        context.CancelFunc
	active        atomic.Pointer[Station]
	closed, done  chan struct{}
	stopResults   chan error

	// Only the message thread mutates the following fields.
	window, taskbar, icon                uintptr
	added, inMenu, stopping, openOnReady bool
	rightUp                              *point
}

// Open returns nil without error for a second shortcut. Reopen the first
// supervisor's actual URL, even if the shortcut named a different port.
func Open(root, base, version string, noBrowser bool, cancel context.CancelFunc) (*Tray, error) {
	name := instance(root, base)
	mutex, err := windows.CreateMutex(nil, false, text("Local\\"+name))
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		if mutex != 0 {
			defer windows.CloseHandle(mutex)
		}
		if !noBrowser {
			find := user32.NewProc("FindWindowW")
			for i := 0; i < 40; i++ {
				win, _, _ := find.Call(uintptr(unsafe.Pointer(text(trayClass))), uintptr(unsafe.Pointer(text(name))))
				if win != 0 {
					postMessage.Call(win, reopenEvent, 0, 0)
					break
				}
				time.Sleep(50 * time.Millisecond)
			}
		}
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	t := &Tray{root: root, version: version, quiet: noBrowser, mutex: mutex, cancel: cancel,
		closed: make(chan struct{}), done: make(chan struct{}), stopResults: make(chan error, 1)}
	ready := make(chan error)
	go t.loop(name, ready)
	if err := <-ready; err != nil {
		windows.CloseHandle(mutex)
		return nil, err
	}
	return t, nil
}

func (t *Tray) Ready(station *Station) {
	t.active.Store(station)
	postMessage.Call(t.window, readyEvent, 0, 0)
}

func (t *Tray) Close() {
	close(t.closed)
	postMessage.Call(t.window, finishEvent, 0, 0)
	select {
	case <-t.done:
	case <-time.After(time.Second):
		// A popup may still be open during an installer-driven shutdown.
	}
	windows.CloseHandle(t.mutex)
}

func (t *Tray) loop(name string, ready chan<- error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(t.done)
	// Keep Explorer's click, the icon and the popup in the same screen
	// coordinates on mixed-DPI desktops. Only change the tray's UI thread.
	setDPI := user32.NewProc("SetThreadDpiAwarenessContext")
	if setDPI.Find() == nil {
		const perMonitorV2 = ^uintptr(3) // DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2
		if previous, _, _ := setDPI.Call(perMonitorV2); previous != 0 {
			defer setDPI.Call(previous)
		}
	}
	var mod windows.Handle
	if err := windows.GetModuleHandleEx(windows.GET_MODULE_HANDLE_EX_FLAG_UNCHANGED_REFCOUNT, nil, &mod); err != nil {
		ready <- err
		return
	}
	wc := windowClass{proc: windows.NewCallback(t.handle), instance: uintptr(mod), name: text(trayClass)}
	wc.size = uint32(unsafe.Sizeof(wc))
	atom, _, err := user32.NewProc("RegisterClassExW").Call(uintptr(unsafe.Pointer(&wc)))
	if atom == 0 {
		ready <- err
		return
	}
	defer user32.NewProc("UnregisterClassW").Call(atom, uintptr(mod))
	t.taskbar, _, _ = user32.NewProc("RegisterWindowMessageW").Call(uintptr(unsafe.Pointer(text("TaskbarCreated"))))
	win, _, err := user32.NewProc("CreateWindowExW").Call(0, atom, uintptr(unsafe.Pointer(text(name))), 0, 0, 0, 0, 0, 0, 0, uintptr(mod), 0)
	if win == 0 {
		ready <- err
		return
	}
	t.window = win
	defer user32.NewProc("DestroyWindow").Call(win)
	if path := iconPath(t.root); path != "" {
		const imageIcon, fromFile, defaultSize = 1, 0x10, 0x40
		t.icon, _, _ = user32.NewProc("LoadImageW").Call(0, uintptr(unsafe.Pointer(text(path))), imageIcon, 0, 0, fromFile|defaultSize)
	}
	if t.icon == 0 {
		t.icon, _, _ = user32.NewProc("LoadIconW").Call(0, 32512) // shared IDI_APPLICATION
	} else {
		defer user32.NewProc("DestroyIcon").Call(t.icon)
	}
	t.addIcon()
	defer t.notify(2, "") // NIM_DELETE
	ready <- nil
	var msg message
	get, dispatch := user32.NewProc("GetMessageW"), user32.NewProc("DispatchMessageW")
	for {
		n, _, _ := get.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(n) <= 0 {
			return
		}
		dispatch.Call(uintptr(unsafe.Pointer(&msg)))
	}
}

func (t *Tray) handle(win uintptr, id uint32, w, l uintptr) uintptr {
	switch id {
	case 0x0010: // WM_CLOSE must never end collection.
		return 0
	case 0x0011: // WM_QUERYENDSESSION
		return 1
	case 0x0016: // WM_ENDSESSION
		if w != 0 {
			t.cancel()
			select {
			case <-t.closed:
			case <-time.After(4 * time.Second):
			}
		}
	case finishEvent:
		select {
		case <-t.closed:
			user32.NewProc("PostQuitMessage").Call(0)
		default:
		}
	case 0x0113: // WM_TIMER: Explorer may not yet exist during user logon.
		if w == addTimer && !t.added {
			t.addIcon()
		} else if w == menuTimer && t.rightUp != nil {
			t.showContextMenu()
		}
	case iconEvent:
		if t.inMenu {
			return 0
		}
		switch decodeIconEvent(w, l) {
		case openStation:
			t.open()
		case showMenu:
			t.showContextMenu()
		case waitForContext:
			// Version 4 supplies signed screen coordinates on mouse events.
			// Give the paired menu request priority; a release on its own
			// must still work. WM_TIMER is dispatched after queued input.
			p := mousePoint(w)
			t.rightUp = &p
			if id, _, _ := user32.NewProc("SetTimer").Call(t.window, menuTimer, 80, 0); id == 0 {
				t.showContextMenu()
			}
		}
	case reopenEvent:
		t.open()
	case readyEvent:
		// Only the very first foreground launch opens a page itself. Queue
		// explicit clicks while the station is relocating after that.
		t.quiet = true
		if t.openOnReady && t.active.Load() != nil {
			t.openOnReady = false
			t.open()
		}
	case stopResultEvent:
		select {
		case err := <-t.stopResults:
			t.stopping = false
			if err != nil {
				t.warning("未确认停止。请核对任务、设备占用、终端、桌面和设备助手，再查看工位状态。")
			}
		default:
		}
	default:
		if t.taskbar != 0 && uintptr(id) == t.taskbar {
			t.addIcon()
		} else {
			result, _, _ := defWindowProc.Call(win, uintptr(id), w, l)
			return result
		}
	}
	return 0
}
