package stationuart

import (
	"errors"
	"syscall"
	"testing"
)

func TestSerialOpenErrors(t *testing.T) {
	// Win32 ERROR_ACCESS_DENIED, ERROR_SHARING_VIOLATION, ERROR_BUSY,
	// ERROR_LOCK_VIOLATION, ERROR_FILE_NOT_FOUND. Exercise on every host.
	for code, kind := range map[syscall.Errno]string{5: "access_denied", 32: "busy", 170: "busy", 33: "busy", 2: ""} {
		err := openError(code, syscall.Errno(5), syscall.Errno(32), syscall.Errno(170), syscall.Errno(33))
		c := OpenConflict(err)
		if !errors.Is(err, code) || (kind == "") != (c == nil) || c != nil && c.Kind != kind {
			t.Fatal(code, err, c)
		}
	}
}
