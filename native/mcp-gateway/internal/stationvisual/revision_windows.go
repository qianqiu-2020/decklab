//go:build decklab_registry_slice

package stationvisual

import (
	"fmt"
	"os"
	"syscall"
)

func accountRevision(st os.FileInfo) string {
	// LastAccessTime can change on a read. Only creation and write timestamps
	// describe the replaced file across repeated requests.
	info := st.Sys().(*syscall.Win32FileAttributeData)
	return digest([]byte(fmt.Sprintf("%d:%d", info.CreationTime.Nanoseconds(), info.LastWriteTime.Nanoseconds())))
}
