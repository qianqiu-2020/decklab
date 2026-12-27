//go:build linux || darwin

package stationuart

import (
	"errors"
	"testing"

	"golang.org/x/sys/unix"
)

func TestUnixSerialOpenErrors(t *testing.T) {
	for code, kind := range map[error]string{
		unix.EACCES: "access_denied", unix.EPERM: "access_denied",
		unix.EBUSY: "busy", unix.ENOENT: "", unix.EIO: "", nil: "",
	} {
		err := unixOpenError(code)
		c := OpenConflict(err)
		if !errors.Is(err, code) || (kind == "") != (c == nil) || c != nil && c.Kind != kind {
			t.Fatal(code, err, c)
		}
		if OpenConflict(code) != nil {
			t.Fatal("driver error outside open classified as a conflict", code)
		}
	}
}
