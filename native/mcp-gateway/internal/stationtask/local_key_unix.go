//go:build decklab_registry_slice && (linux || darwin)

package stationtask

import (
	"golang.org/x/sys/unix"
	"io"
	"os"
)

func readKey(path string) ([32]byte, error) {
	var key [32]byte
	f, e := os.OpenFile(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if e != nil {
		return key, keyUnavailable
	}
	defer f.Close()
	var st unix.Stat_t
	if unix.Fstat(int(f.Fd()), &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Mode&0077 != 0 || int(st.Uid) != os.Geteuid() || st.Size != 32 {
		return key, keyUnavailable
	}
	if _, e = io.ReadFull(f, key[:]); e != nil {
		return key, keyUnavailable
	}
	return key, nil
}
