package stationowner

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

func receiptBusy(err error) bool {
	return errors.Is(err, windows.ERROR_SHARING_VIOLATION) ||
		errors.Is(err, windows.ERROR_LOCK_VIOLATION) || errors.Is(err, windows.ERROR_ACCESS_DENIED)
}

// RecordBusy identifies a failed rename that a reader could have blocked.
func RecordBusy(path string, err error) bool {
	var link *os.LinkError
	if !errors.As(err, &link) || link.Op != "rename" || link.New != path {
		return false
	}
	if errors.Is(link.Err, windows.ERROR_SHARING_VIOLATION) || errors.Is(link.Err, windows.ERROR_LOCK_VIOLATION) {
		return true
	}
	// MoveFileEx can report access denied for a destination opened without
	// FILE_SHARE_DELETE. Distinguish sharing from an actual permission error.
	if !errors.Is(link.Err, windows.ERROR_ACCESS_DENIED) {
		return false
	}
	name, e := windows.UTF16PtrFromString(path)
	if e != nil {
		return false
	}
	h, e := windows.CreateFile(name, windows.DELETE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if e == nil {
		// The reader may have closed between the failed rename and this
		// check. We can delete the target now, so retry the same record.
		return windows.CloseHandle(h) == nil
	}
	return errors.Is(e, windows.ERROR_SHARING_VIOLATION)
}
