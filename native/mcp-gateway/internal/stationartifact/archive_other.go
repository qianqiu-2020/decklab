//go:build decklab_registry_slice && !linux && !darwin && !windows

package stationartifact

import (
	"os"
	"strconv"
)

func archiveRevision(_ *os.File, fi os.FileInfo) string {
	return strconv.FormatInt(fi.ModTime().UnixNano(), 10)
}
