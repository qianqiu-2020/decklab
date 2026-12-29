package stationtray

const iconID = 1

type point struct{ x, y int32 }
type rect struct{ left, top, right, bottom int32 }

func mousePoint(w uintptr) point {
	return point{int32(int16(w)), int32(int16(w >> 16))}
}

// Open toward the larger part of this monitor's work area. The taskbar
// itself can be outside the work area on any of its four sides.
func menuAlignment(p point, work rect) uintptr {
	const rightAlign, bottomAlign = 0x0008, 0x0020 // TPM_RIGHTALIGN, TPM_BOTTOMALIGN
	var flags uintptr
	if p.x-work.left > work.right-p.x {
		flags |= rightAlign
	}
	if p.y-work.top > work.bottom-p.y {
		flags |= bottomAlign
	}
	return flags
}

type iconAction uint8

const (
	noAction iconAction = iota
	openStation
	showMenu
	waitForContext
)

// Decode the callback itself. The shell can be using the original protocol
// even for an icon which previously negotiated NOTIFYICON_VERSION_4.
func decodeIconEvent(w, l uintptr) iconAction {
	if l>>16 == 0 && w == iconID {
		switch l {
		case 0x0202: // WM_LBUTTONUP
			return openStation
		case 0x0205: // WM_RBUTTONUP
			return showMenu
		}
	}
	if uint16(l>>16) == iconID {
		switch uint16(l) {
		case 0x0400, 0x0401: // NIN_SELECT / NIN_KEYSELECT
			return openStation
		case 0x007b: // WM_CONTEXTMENU (also keyboard)
			return showMenu
		case 0x0205: // Usually followed by WM_CONTEXTMENU.
			return waitForContext
		}
	}
	return noAction
}
