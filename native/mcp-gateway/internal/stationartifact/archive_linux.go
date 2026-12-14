//go:build decklab_registry_slice

package stationartifact

import (
	"fmt"
	"os"
	"syscall"
)

func archiveRevision(_ *os.File, fi os.FileInfo) string {
	st := fi.Sys().(*syscall.Stat_t)
	return fmt.Sprintf("%d:%d:%d:%d", st.Dev, st.Ino, st.Ctim.Sec, st.Ctim.Nsec)
}
