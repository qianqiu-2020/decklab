//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"fmt"

	"decklab/mcp-gateway/internal/stationimage"
	"golang.org/x/sys/unix"
)

// Different spellings can open the same APFS directory. Keep the path lock
// across directory replacement, then serialize aliases by the actual object.
// The directory identity is stable across our atomic member replacements.
func (c *flashCache) imageDirectoryLock(ctx context.Context, path string) (func(), error) {
	var before, after unix.Stat_t
	if unix.Lstat(path, &before) != nil || before.Mode&unix.S_IFMT != unix.S_IFDIR {
		return nil, stationimage.ErrChanged
	}
	unlock, err := c.imageLock(ctx, "path:"+fingerprint(path))
	if err != nil {
		return nil, err
	}
	release, err := c.imageLock(ctx, fmt.Sprintf("directory:%d:%d", before.Dev, before.Ino))
	if err != nil {
		unlock()
		return nil, err
	}
	finish := func() { release(); unlock() }
	if unix.Lstat(path, &after) != nil || after.Dev != before.Dev || after.Ino != before.Ino {
		finish()
		return nil, stationimage.ErrChanged
	}
	return finish, nil
}
