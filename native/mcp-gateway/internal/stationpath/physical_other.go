//go:build !windows

package stationpath

import (
	"os"
	"path/filepath"
)

func Regular(info os.FileInfo) bool { return info.Mode().IsRegular() }

func physicalPath(path string) bool {
	resolved, err := filepath.EvalSymlinks(path)
	return err == nil && resolved == path
}
