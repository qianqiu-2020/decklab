//go:build decklab_registry_slice

package stationvisual

import (
	"fmt"
	"os"
	"syscall"
)

func accountRevision(st os.FileInfo) string {
	info := st.Sys().(*syscall.Stat_t)
	return digest([]byte(fmt.Sprintf("(%d, %d, %d, %d)", info.Dev, info.Ino, st.ModTime().UnixNano(), int64(info.Ctim.Sec)*1e9+int64(info.Ctim.Nsec))))
}
