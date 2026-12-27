//go:build decklab_registry_slice

package stationvisual

import (
	"fmt"
	"os"
	"syscall"
)

func accountRevision(st os.FileInfo) string {
	// A read can change Atimespec. Only use attributes of the replacement
	// itself so a refresh or repeated plan preflight keeps the same account.
	info := st.Sys().(*syscall.Stat_t)
	return digest([]byte(fmt.Sprintf("(%d, %d, %d, %d)", info.Dev, info.Ino, st.ModTime().UnixNano(), info.Ctimespec.Nano())))
}
