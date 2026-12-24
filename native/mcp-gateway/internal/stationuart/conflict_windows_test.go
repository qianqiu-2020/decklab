package stationuart

import (
	"testing"

	"golang.org/x/sys/windows"
)

func TestCOMConflictOnlyAtOpen(t *testing.T) {
	for code, kind := range map[error]string{windows.ERROR_ACCESS_DENIED: "access_denied", windows.ERROR_SHARING_VIOLATION: "busy", windows.ERROR_BUSY: "busy", windows.ERROR_LOCK_VIOLATION: "busy", windows.ERROR_FILE_NOT_FOUND: ""} {
		c := OpenConflict(comOpenError(code))
		if (kind == "") != (c == nil) || c != nil && c.Kind != kind || OpenConflict(comError(code)) != nil {
			t.Fatal(code, c)
		}
	}
}
