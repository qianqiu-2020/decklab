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
)

const flashCacheLimit int64 = 64 << 30

type flashCache struct {
	mu       sync.Mutex
	reserved int64
}

func (s *Station) flashRoot() string { return filepath.Join(s.config.Base, "flashing") }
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
	if real, e := filepath.EvalSymlinks(dir); e != nil || real != dir {
		return "", 0, nil, denied
	}
	_, free, ok := disk(dir)
	if !ok {
		return "", 0, nil, denied
	}
	remain := flashCacheLimit - cache.reserved
	e := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if d.Type().IsRegular() {
			i, e := d.Info()
			if e != nil {
				if errors.Is(e, fs.ErrNotExist) {
					return nil
				}
				return e
			}
			remain -= i.Size()
		}
		return nil
	})
	if e != nil {
		return "", 0, nil, denied
	}
	budget := min(limit, remain, int64(free)-(256<<20)-cache.reserved)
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
