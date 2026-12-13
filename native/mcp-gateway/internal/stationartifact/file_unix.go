//go:build decklab_registry_slice && !windows

package stationartifact

import (
	"os"
	"syscall"
)

const extraFlags = syscall.O_NOFOLLOW | syscall.O_NONBLOCK

func privateFile(_ *os.File, i os.FileInfo) bool {
	st, ok := i.Sys().(*syscall.Stat_t)
	return ok && st.Nlink == 1
}
