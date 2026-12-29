package stationtray

import "testing"

func TestExplorerCallbacks(t *testing.T) {
	const v4 = 1 << 16
	for _, tc := range []struct {
		name string
		w, l uintptr
		want iconAction
	}{
		{"legacy press", 1, 0x204, noAction},
		{"legacy right release", 1, 0x205, showMenu},
		{"legacy left release", 1, 0x202, openStation},
		{"v4 right press", 0x02ca03f5, v4 | 0x204, noAction},
		{"v4 right release", 0x02ca03f5, v4 | 0x205, waitForContext},
		{"v4 menu", 0x02ca03f5, v4 | 0x7b, showMenu},
		{"keyboard menu", 0xffffffff, v4 | 0x7b, showMenu},
		{"v4 left release", 1, v4 | 0x202, noAction},
		{"v4 select", 0x02ca03f5, v4 | 0x400, openStation},
		{"v4 key select", 0, v4 | 0x401, openStation},
		{"other icon", 2, 0x205, noAction},
		{"other v4 icon", 1, 2<<16 | 0x7b, noAction},
		{"mouse move", 1, 0x200, noAction},
	} {
		if got := decodeIconEvent(tc.w, tc.l); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestMenuExpandsIntoClickedMonitor(t *testing.T) {
	for _, tc := range []struct {
		name string
		area rect
		at   point
		want uintptr
	}{
		{"monitor to the right and below", rect{0, 0, 1920, 1040}, point{1890, 1060}, 0x28},
		{"left monitor", rect{-2560, -360, 0, 1030}, point{-32, 950}, 0x28},
		{"above primary", rect{0, -1080, 1920, -40}, point{120, -20}, 0x20},
		{"top taskbar", rect{1920, 60, 5760, 2160}, point{5720, 30}, 0x08},
		{"left taskbar", rect{2000, 0, 4480, 1440}, point{1960, 90}, 0},
		{"upper left monitor corner", rect{-1920, -1080, 0, 0}, point{-1, -1}, 0x28},
	} {
		// Explorer packs signed virtual-screen coordinates in the mouse event.
		packed := uintptr(uint16(tc.at.x)) | uintptr(uint16(tc.at.y))<<16
		if p := mousePoint(packed); p != tc.at || menuAlignment(p, tc.area) != tc.want {
			t.Errorf("%s: at %v got flags %#x, want %#x", tc.name, p, menuAlignment(p, tc.area), tc.want)
		}
	}
}
