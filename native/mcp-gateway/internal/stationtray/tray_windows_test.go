package stationtray

import (
	"context"
	"testing"
	"unsafe"
)

func TestTrayWin64ABI(t *testing.T) {
	if unsafe.Sizeof(uintptr(0)) != 8 {
		t.Skip("Windows x64 package")
	}
	var n notifyIconData
	if unsafe.Sizeof(n) != 976 || unsafe.Offsetof(n.version) != 816 || unsafe.Offsetof(n.icon) != 32 ||
		unsafe.Sizeof(windowClass{}) != 80 || unsafe.Sizeof(message{}) != 48 {
		t.Fatalf("unexpected Win64 API layout, icon=%d version=%d", unsafe.Sizeof(n), unsafe.Offsetof(n.version))
	}
}

func TestOnlyQueueShortcutWhenSupervisorWillNotOpen(t *testing.T) {
	for _, quiet := range []bool{false, true} {
		tray := &Tray{quiet: quiet}
		tray.handle(0, reopenEvent, 0, 0)
		if tray.openOnReady != quiet {
			t.Fatal("foreground launch must not open twice; quiet startup should honor a click")
		}
	}
	tray := &Tray{}
	tray.active.Store(&Station{})
	tray.handle(0, readyEvent, 0, 0)
	tray.active.Store(nil) // Data directory relocation.
	if tray.openOnReady {
		t.Fatal("relocation alone should not open a browser")
	}
	tray.handle(0, reopenEvent, 0, 0)
	if !tray.openOnReady {
		t.Fatal("lost explicit click during relocation")
	}
}

func TestTrayDoesNotTreatWindowCloseOrStrayMessagesAsStationStop(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	tray := &Tray{cancel: cancel, closed: make(chan struct{})}
	tray.active.Store(&Station{Stop: func() error { t.Fatal("stopped without confirmation"); return nil }})
	for _, id := range []uint32{0x0010, 0x0011, 0x0016, stopResultEvent, finishEvent, iconEvent} {
		tray.handle(0, id, 0, 0)
	}
	if ctx.Err() != nil {
		t.Fatal(ctx.Err())
	}
}

func TestMenuFindsPrimaryWorkArea(t *testing.T) {
	// The primary screen contains (0,0), but the taskbar need not be below it.
	work, ok := menuWorkArea(point{})
	if !ok || work.left >= work.right || work.top >= work.bottom {
		t.Fatalf("missing primary work area: %+v", work)
	}
}
