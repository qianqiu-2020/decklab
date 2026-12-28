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
