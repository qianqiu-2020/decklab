//go:build decklab_registry_slice && !windows

package stationvisual

import "os"

func trustedVideoFile(_ *os.File, info os.FileInfo) bool {
	return info.Mode().Perm()&0o022 == 0
}
