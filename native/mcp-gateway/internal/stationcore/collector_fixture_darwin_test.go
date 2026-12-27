//go:build decklab_registry_slice

package stationcore

import (
	"os"
	"path/filepath"
	"testing"
	"unsafe"

	"decklab/mcp-gateway/internal/stationuart"
	"golang.org/x/sys/unix"
)

// Restrict discovery to the slave of this private terminal. Never enumerate
// /dev, open a hardware UART or ask a system USB service to reset anything.
func virtualPort(t *testing.T, directory, key string) testPort {
	t.Helper()
	m, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { unix.Close(m) })
	for _, req := range []uint{unix.TIOCPTYGRANT, unix.TIOCPTYUNLK} {
		if err := unix.IoctlSetInt(m, req, 0); err != nil {
			t.Fatal(err)
		}
	}
	var buf [128]byte
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(m), unix.TIOCPTYGNAME, uintptr(unsafe.Pointer(&buf[0]))); errno != 0 {
		t.Fatal(errno)
	}
	name := unix.ByteSliceToString(buf[:])
	var info unix.Stat_t
	if err = unix.Stat(name, &info); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(name, filepath.Join(directory, key)); err != nil {
		t.Fatal(err)
	}
	return testPort{m, stationuart.Port{Key: key, Device: name, Identity: [3]uint64{uint64(info.Dev), info.Ino, uint64(info.Rdev)}}}
}
