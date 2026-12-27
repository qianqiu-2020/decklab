//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"crypto/rand"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"

	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationpath"
)

const flashCacheLimit int64 = 64 << 30
const imageExpansionLimit int64 = 32 << 30

type flashCache struct {
	mu       sync.Mutex
	reclaim  sync.Mutex
	reserved int64
	images   map[string]chan struct{}
}

func (s *Station) flashRoot() string {
	return filepath.Join(stationpath.StoragePath(s.config.Base), "flashing")
}
func (s *Station) discardTraining(device object) error {
	if e := s.training.Forget(s.flashRoot(), device); e != nil {
		return problem(503, "could not clear memory training for this USB port")
	}
	return nil
}
func (s *Station) cleanupFlash(workspace string) {
	base := s.flashRoot()
	if filepath.Dir(workspace) != filepath.Join(base, "cache") || !stationflash.OwnedWorkspace(base, workspace) {
		return
	}
	r, e := os.OpenRoot(filepath.Dir(workspace))
	if e != nil {
		return
	}
	defer r.Close()
	r.RemoveAll(filepath.Base(workspace))
}
func (s *Station) reserveWorkspace(ctx context.Context, limit, minBytes int64) (string, int64, func(), error) {
	cache := &s.flashCache
	cache.mu.Lock()
	defer cache.mu.Unlock()
	dir := filepath.Join(s.flashRoot(), "cache")
	denied := problem(503, "flashing workspace is unavailable")
	if e := os.MkdirAll(dir, 0700); e != nil {
		return "", 0, nil, denied
	}
	if !stationpath.Physical(dir) {
		return "", 0, nil, denied
	}
	_, free, ok := disk(dir)
	if !ok {
		return "", 0, nil, denied
	}
	budget, e := s.cacheBudget(ctx, limit, int64(free))
	if e != nil {
		return "", 0, nil, e
	}
	if budget < minBytes {
		return "", 0, nil, problem(503, "insufficient free space or cache quota")
	}
	path := filepath.Join(dir, "plan-"+rand.Text()[:8])
	if e := os.Mkdir(path, 0700); e != nil {
		return "", 0, nil, denied
	}
	cache.reserved += budget
	release := sync.OnceFunc(func() { cache.mu.Lock(); defer cache.mu.Unlock(); cache.reserved -= budget })
	return path, budget, release, nil
}
func flashBinding(id, gen, serial string, device, profile object) object {
	return object{"version": 1, "board_serial": serial, "profile": profile, "device": device, "endpoint": "auto-" + id, "target_id": id, "target_generation": gen, "max_expanded_bytes": int64(32 << 30), "max_cache_bytes": flashCacheLimit}
}

// The raw file cache, directory imports and per-operation work areas share
// one quota. Callers hold flashCache.mu through the subsequent reservation.
func (s *Station) cacheBudget(ctx context.Context, limit, free int64) (int64, error) {
	left := flashCacheLimit - s.flashCache.reserved
	for _, name := range []string{"cache", "images", "workdirs"} {
		e := filepath.WalkDir(filepath.Join(s.flashRoot(), name), func(path string, d fs.DirEntry, e error) error {
			if errors.Is(e, fs.ErrNotExist) {
				return nil
			}
			if e != nil {
				return e
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if d.Type().IsRegular() {
				info, err := d.Info()
				if errors.Is(err, fs.ErrNotExist) {
					return nil
				}
				if err != nil {
					return err
				}
				left -= info.Size()
			}
			return nil
		})
		if e != nil {
			return 0, problem(503, "flashing workspace is unavailable")
		}
	}
	return max(int64(0), min(limit, left, free-(256<<20)-s.flashCache.reserved)), nil
}

func (c *flashCache) imageLock(ctx context.Context, sha string) (func(), error) {
	for {
		c.mu.Lock()
		if c.images == nil {
			c.images = map[string]chan struct{}{}
		}
		ch := c.images[sha]
		if ch == nil {
			ch = make(chan struct{})
			c.images[sha] = ch
			c.mu.Unlock()
			return sync.OnceFunc(func() {
				c.mu.Lock()
				defer c.mu.Unlock()
				delete(c.images, sha)
				close(ch)
			}), nil
		}
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ch:
		}
	}
}

func (s *Station) imageBudget(ctx context.Context, workspace string, size int64, localArchive bool) (int64, func(), error) {
	c := &s.flashCache
	c.mu.Lock()
	defer c.mu.Unlock()
	var used int64
	e := filepath.WalkDir(workspace, func(path string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if d.Type().IsRegular() {
			info, e := d.Info()
			if e != nil {
				return e
			}
			used += info.Size()
		}
		return nil
	})
	_, free, ok := disk(workspace)
	if e != nil || !ok {
		return 0, nil, problem(503, "image workspace is unavailable")
	}
	avail, e := s.cacheBudget(ctx, flashCacheLimit, int64(free))
	if e != nil {
		return 0, nil, e
	}
	// The executor counts the input in its budget even if it lives outside
	// the cache. Reserve disk space only for what it can add to the cache.
	var existing int64
	if localArchive {
		existing = size
	}
	reserve := min(avail, imageExpansionLimit+size-existing)
	budget := min(flashCacheLimit, used+reserve+existing)
	if budget < size {
		return 0, nil, imageShortfall(size, budget, problem(503, "控制机刷机缓存或磁盘剩余空间不足，无法准备镜像。"))
	}
	c.reserved += reserve
	return budget, sync.OnceFunc(func() { c.mu.Lock(); defer c.mu.Unlock(); c.reserved -= reserve }), nil
}
