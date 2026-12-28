package stationtray

const iconID = 1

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
