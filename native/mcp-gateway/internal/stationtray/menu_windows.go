package stationtray

import (
	"unsafe"

	"decklab/mcp-gateway/internal/desktopentry"
	"golang.org/x/sys/windows"
)

type notifyIconData struct {
	size                uint32
	window              uintptr
	id, flags, callback uint32
	icon                uintptr
	tip                 [128]uint16
	state, mask         uint32
	info                [256]uint16
	version             uint32
	title               [64]uint16
	infoFlags           uint32
	guid                windows.GUID
	balloonIcon         uintptr
}

var notifyIcon = windows.NewLazySystemDLL("shell32.dll").NewProc("Shell_NotifyIconW")

func (t *Tray) notify(action uintptr, tip string) bool {
	const showTip = 0x80
	data := notifyIconData{window: t.window, id: iconID, flags: 1 | 2 | 4 | showTip, callback: iconEvent, icon: t.icon, version: 4}
	data.size = uint32(unsafe.Sizeof(data))
	wide, _ := windows.UTF16FromString(tip)
	copy(data.tip[:len(data.tip)-1], wide)
	ok, _, _ := notifyIcon.Call(action, uintptr(unsafe.Pointer(&data)))
	return ok != 0
}

func (t *Tray) addIcon() {
	const add, modify, setVersion = 0, 1, 4
	tip := "DeckLab " + t.version + "\n单击打开工作台，右键管理工位"
	t.clearRightUp()
	t.added = t.notify(add, tip) || t.notify(modify, tip)
	if t.added {
		// A shell that doesn't support v4 already has a usable legacy icon.
		t.notify(setVersion, "")
		user32.NewProc("KillTimer").Call(t.window, addTimer)
	} else {
		user32.NewProc("SetTimer").Call(t.window, addTimer, 5000, 0)
	}
}

func (t *Tray) clearRightUp() {
	if t.rightUp != nil {
		user32.NewProc("KillTimer").Call(t.window, menuTimer)
		t.rightUp = nil
	}
}

func (t *Tray) showContextMenu() {
	// Legacy wParam is an icon ID. For keyboard invocation position the
	// popup at the icon, even if the cursor is on a different monitor.
	var p point
	if t.rightUp != nil {
		p = *t.rightUp
		t.clearRightUp()
	} else {
		key := struct {
			size   uint32
			window uintptr
			id     uint32
			guid   windows.GUID
		}{window: t.window, id: iconID}
		key.size = uint32(unsafe.Sizeof(key))
		var r rect
		if hr, _, _ := windows.NewLazySystemDLL("shell32.dll").NewProc("Shell_NotifyIconGetRect").Call(
			uintptr(unsafe.Pointer(&key)), uintptr(unsafe.Pointer(&r))); hr == 0 {
			p = point{(r.left + r.right) / 2, (r.top + r.bottom) / 2}
		} else if ok, _, _ := user32.NewProc("GetCursorPos").Call(uintptr(unsafe.Pointer(&p))); ok == 0 {
			return
		}
	}
	t.menu(p)
}

func menuWorkArea(p point) (rect, bool) {
	const nearest = 2 // MONITOR_DEFAULTTONEAREST
	// A single pixel selects the monitor at the original click, even if
	// the pointer moved before the menu request reached the tray.
	pixel := rect{p.x, p.y, p.x + 1, p.y + 1}
	monitor, _, _ := user32.NewProc("MonitorFromRect").Call(uintptr(unsafe.Pointer(&pixel)), nearest)
	var info struct {
		size         uint32
		screen, work rect
		flags        uint32
	}
	info.size = uint32(unsafe.Sizeof(info))
	ok, _, _ := user32.NewProc("GetMonitorInfoW").Call(monitor, uintptr(unsafe.Pointer(&info)))
	return info.work, ok != 0
}

func (t *Tray) warning(msg string) {
	_, _ = windows.MessageBox(windows.HWND(t.window), text(msg), text("DeckLab"), windows.MB_OK|windows.MB_ICONWARNING)
}

func (t *Tray) show(target string) {
	if target == "" {
		t.warning("暂时没有可用的本机地址，请检查工位的网页服务和监听地址。")
		return
	}
	if err := windows.ShellExecute(windows.Handle(t.window), nil, text(target), nil, nil, windows.SW_SHOWNORMAL); err != nil {
		t.warning("无法打开，请检查系统默认应用。")
	}
}

func (t *Tray) open() {
	s := t.active.Load()
	if s == nil {
		// Foreground launches open the browser on readiness themselves.
		t.openOnReady = t.quiet
		return
	}
	_, target := s.Status()
	t.show(desktopentry.URL(target))
}

func (t *Tray) menu(p point) {
	if t.inMenu {
		return
	}
	t.inMenu = true
	defer func() { t.inMenu = false }()
	menu, _, _ := user32.NewProc("CreatePopupMenu").Call()
	if menu == 0 {
		return
	}
	defer user32.NewProc("DestroyMenu").Call(menu)
	const (
		open = iota + 1
		copyAddress
		dataFolder
		stop
	)
	appendMenu := user32.NewProc("AppendMenuW")
	add := func(id uintptr, label string, enabled bool) {
		var flags uintptr
		if !enabled {
			flags = 1
		} // MF_GRAYED
		appendMenu.Call(menu, flags, id, uintptr(unsafe.Pointer(text(label))))
	}
	state, target := "starting", ""
	s := t.active.Load()
	if s != nil {
		state, target = s.Status()
	}
	if t.stopping {
		state = "stopping"
	}
	add(0, "DeckLab "+t.version+"  ·  "+statusText(state), false)
	add(open, "打开工作台", target != "")
	add(copyAddress, "复制本机地址", target != "")
	add(dataFolder, "打开数据目录", s != nil)
	appendMenu.Call(menu, 0x0800, 0, 0) // MF_SEPARATOR
	add(stop, "停止工位并退出…", canStop(state))
	const returnCommand, noNotify, rightButton = 0x0100, 0x0080, 0x0002
	flags := uintptr(returnCommand | noNotify | rightButton)
	if work, ok := menuWorkArea(p); ok {
		flags |= menuAlignment(p, work)
	}
	user32.NewProc("SetForegroundWindow").Call(t.window)
	action, _, _ := user32.NewProc("TrackPopupMenu").Call(menu, flags, uintptr(p.x), uintptr(p.y), 0, t.window, 0)
	postMessage.Call(t.window, 0, 0, 0) // WM_NULL dismisses a tray popup after a click elsewhere.
	t.notify(3, "")                     // NIM_SETFOCUS
	// A popup can outlive a web restart or a move to a different data root.
	if action == 0 || s == nil || s != t.active.Load() {
		return
	}
	state, target = s.Status()
	switch action {
	case open:
		t.show(desktopentry.URL(target))
	case copyAddress:
		if target == "" || !copyText(t.window, target) {
			t.warning("无法复制本机地址，请检查工位状态或剪贴板。")
		}
	case dataFolder:
		t.show(s.Base)
	case stop:
		if t.stopping || !canStop(state) {
			return
		}
		answer, _ := windows.MessageBox(windows.HWND(t.window), text("停止工位后，采集和网页访问将中断。\n\n只想关掉界面？直接关闭浏览器页面即可，采集会继续。\n\n确定停止工位并退出吗？"),
			text("DeckLab"), windows.MB_YESNO|windows.MB_ICONQUESTION|windows.MB_DEFBUTTON2)
		if answer == 6 && s == t.active.Load() { // IDYES
			t.stopping = true
			go func() {
				t.stopResults <- s.Stop()
				postMessage.Call(t.window, stopResultEvent, 0, 0)
			}()
		}
	}
}

// The system takes ownership of the movable allocation only on success.
func copyText(window uintptr, value string) bool {
	wide, err := windows.UTF16FromString(value)
	if err != nil {
		return false
	}
	size := uintptr(len(wide) * 2)
	block, _, _ := kernel32.NewProc("GlobalAlloc").Call(2, size)
	if block == 0 {
		return false
	}
	owned := true
	defer func() {
		if owned {
			kernel32.NewProc("GlobalFree").Call(block)
		}
	}()
	buf, _, _ := kernel32.NewProc("GlobalLock").Call(block)
	if buf == 0 {
		return false
	}
	kernel32.NewProc("RtlMoveMemory").Call(buf, uintptr(unsafe.Pointer(&wide[0])), size)
	kernel32.NewProc("GlobalUnlock").Call(block)
	if ok, _, _ := user32.NewProc("OpenClipboard").Call(window); ok == 0 {
		return false
	}
	defer user32.NewProc("CloseClipboard").Call()
	if ok, _, _ := user32.NewProc("EmptyClipboard").Call(); ok == 0 {
		return false
	}
	const unicodeText = 13
	ok, _, _ := user32.NewProc("SetClipboardData").Call(unicodeText, block)
	owned = ok == 0
	return ok != 0
}
