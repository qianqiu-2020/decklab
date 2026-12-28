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
