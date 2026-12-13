//go:build decklab_registry_slice && !linux && !windows

package stationvisual

import (
	"fmt"
	"os"
)

func accountRevision(st os.FileInfo) string {
	return digest([]byte(fmt.Sprintf("%v:%d", st.Sys(), st.ModTime().UnixNano())))
}
