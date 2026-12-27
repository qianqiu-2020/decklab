//go:build decklab_registry_slice && !darwin

package stationcore

import (
	"context"
	"path/filepath"
	"runtime"
	"strings"
)

func (c *flashCache) imageDirectoryLock(ctx context.Context, path string) (func(), error) {
	if runtime.GOOS == "windows" {
		path = strings.ToLower(filepath.Clean(path))
	}
	return c.imageLock(ctx, "path:"+fingerprint(path))
}
