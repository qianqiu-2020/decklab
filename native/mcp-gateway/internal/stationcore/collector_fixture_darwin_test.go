//go:build decklab_registry_slice

package stationcore

import (
	"testing"

	"golang.org/x/sys/unix"
)

func replacePTY(src, dst int) error {
	if err := unix.Dup2(src, dst); err != nil {
		return err
	}
	unix.CloseOnExec(dst)
	return nil
}

func verifyReaderProfile(t *testing.T, fd int, serial string) {
	t.Helper()
	term, err := unix.IoctlGetTermios(fd, unix.TIOCGETA)
	if err != nil {
		t.Fatal(err)
	}
	expected := uint64(unix.B19200)
	if serial != "" {
		expected = unix.B9600
	}
	if term.Ispeed != expected || term.Ospeed != expected || (term.Cflag&unix.CSTOPB != 0) != (serial != "") || (term.Iflag&unix.INPCK != 0) != (serial != "") {
		t.Fatalf("wrong line at open: flags=%x input=%x speed=%d/%d", term.Cflag, term.Iflag, term.Ispeed, term.Ospeed)
	}
}
