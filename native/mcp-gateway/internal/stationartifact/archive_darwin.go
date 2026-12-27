//go:build decklab_registry_slice

package stationartifact

import (
	"fmt"
	"os"
	"syscall"
)

// Imported archives remain in place. Recheck the same file and its change
// time even if a replacement preserves both the byte count and modification time.
func archiveRevision(_ *os.File, fi os.FileInfo) string {
	st := fi.Sys().(*syscall.Stat_t)
	return fmt.Sprintf("%d:%d:%d:%d", st.Dev, st.Ino, st.Ctimespec.Sec, st.Ctimespec.Nsec)
}
