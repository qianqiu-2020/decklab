package stationpath

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// StoragePath expands the two macOS system aliases used by temporary storage.
// Keep the original spelling for request matching. Callers still have to validate
// the returned path with Physical before trusting a source or prepared workspace.
func StoragePath(path string) string {
	if runtime.GOOS == "darwin" && filepath.Clean(path) == path {
		for _, prefix := range []string{"/tmp", "/var"} {
			if path == prefix || strings.HasPrefix(path, prefix+"/") {
				target, err := os.Readlink(prefix)
				if err == nil && (target == "private"+prefix || target == "/private"+prefix) {
					return "/private" + path
				}
				break
			}
		}
	}
	return path
}
