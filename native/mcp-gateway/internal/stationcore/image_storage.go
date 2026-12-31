//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"decklab/mcp-gateway/internal/stationpath"
	"decklab/mcp-gateway/internal/stationtask"
)

// Only the station owner can inspect or clear the shared cache. No request
// supplies a file path or digest. Recompute a confirmed selection under the
// reclamation lock and check each reference again at the point of removal.
func (s *Station) imageStorage(r request, action string) (int, object, error) {
	if !r.owner || r.actor != "web" || r.principal != nil {
		return 403, nil, problem(403, "磁盘占用仅限工位管理员查看和管理。")
	}
	for key := range r.data {
		if key != "action" && key != "actor" && key != "client_id" && !(key == "revision" && action == "clear-cache") {
			return 400, nil, problem(400, "invalid storage request")
		}
	}
	if action == "clear-cache" {
		return s.clearImageCache(r.ctx, text(r.data, "revision"))
	}
	// The cache may not have been created on a fresh installation.
	base := s.imageDir("")
	for base != stationpath.StoragePath(s.config.Base) {
		if _, err := os.Lstat(base); !os.IsNotExist(err) {
			break
		}
		base = filepath.Dir(base)
	}
	if !stationpath.Physical(base) {
		return 503, nil, problem(503, "无法读取刷机缓存目录。")
	}
	total, free, ok := disk(base)
	c := &s.flashCache
	c.mu.Lock()
	reserved := c.reserved
	c.mu.Unlock()
	p, err := s.measureFlashSpace(r.ctx, int64(free), reserved)
	if err != nil {
		return 0, nil, err
	}
	files, err := s.registry.ArtifactUsage(r.ctx)
	if err != nil {
		return 0, nil, err
	}
	policy := s.artifacts.Limits()
	plan := s.idleImages(r.ctx)
	if err := r.ctx.Err(); err != nil {
		return 0, nil, err
	}
	return 200, object{
		"disk": object{"available": ok, "total": total, "free": free, "margin": flashDiskMargin},
		"flash": object{"temporary": p.temporary, "images": p.images, "workdirs": p.workdirs,
			"limit": flashCacheLimit, "used": p.used(), "reserved": p.reserved, "remaining": p.remaining(),
			"available": p.available(), "expansion_limit": imageExpansionLimit},
		"transfers": object{"used": files.Used, "count": files.Count, "pending": files.Pending, "limit": policy.MaxTotal, "max_files": policy.MaxFiles, "max_file": policy.MaxFile},
		"reclaim":   object{"count": len(plan.images), "bytes": plan.total, "revision": plan.revision, "status": plan.status},
	}, nil
}

type idleImage struct {
	entry os.FileInfo
	size  int64
}
type cacheSelection struct {
	images           []idleImage
	origins          map[string]string
	total            int64
	status, revision string
}

func (s *Station) idleImages(ctx context.Context) cacheSelection {
	plan := cacheSelection{status: "unavailable"}
	dir := s.imageDir("")
	if _, err := os.Lstat(dir); os.IsNotExist(err) {
		plan.status = "empty"
		return plan
	}
	if s.registry.Degraded() || !stationpath.Physical(dir) {
		return plan
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return plan
	}
	defer root.Close()
	candidates, err := cachedImages(root)
	if err != nil {
		return plan
	}
	if len(candidates) == 0 {
		plan.status = "empty"
		return plan
	}
	origins, snapshot := s.cacheOrigins(ctx)
	if snapshot == nil {
		return plan
	}
	plan.origins = origins
	c := &s.flashCache
	c.mu.Lock()
	if c.reserved != 0 {
		c.mu.Unlock()
		plan.status = "busy"
		return plan
	}
	for digest := range c.images {
		snapshot.Digests = append(snapshot.Digests, digest)
	}
	c.mu.Unlock()
	var keys strings.Builder
	plan.status = "protected"
	for _, entry := range candidates {
		if ctx.Err() != nil {
			return cacheSelection{status: "unavailable"}
		}
		if imageInUse(*snapshot, origins, s.imageDir(entry.Name())) {
			continue
		}
		size := s.disposableImageBytes(ctx, entry.Name())
		if size > 0 {
			plan.images = append(plan.images, idleImage{entry, size})
			plan.total += size
			fmt.Fprintf(&keys, "%s %d %d\n", entry.Name(), entry.ModTime().UnixNano(), size)
		}
	}
	if len(plan.images) > 0 {
		plan.status = "ready"
		plan.revision = fingerprint(keys.String())
	}
	return plan
}

func (s *Station) clearImageCache(ctx context.Context, revision string) (int, object, error) {
	if !stationtask.ValidDigest(revision) {
		return 400, nil, problem(400, "请先查看可清理的缓存。")
	}
	if !s.flashCache.reclaim.TryLock() {
		return 409, nil, problem(409, "缓存正在清理，请稍后刷新。")
	}
	defer s.flashCache.reclaim.Unlock()
	plan := s.idleImages(ctx)
	if revision != plan.revision {
		return 409, nil, problem(409, "缓存或占用状态已变化，请刷新后重新确认。")
	}
	dir := s.imageDir("")
	if !stationpath.Physical(dir) {
		return 503, nil, problem(503, "无法读取刷机缓存目录。")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return 503, nil, problem(503, "无法读取刷机缓存目录。")
	}
	defer root.Close()
	var released int64
	removed := 0
	for _, item := range plan.images {
		if ctx.Err() != nil || s.registry.Degraded() {
			break
		}
		if s.disposableImageBytes(ctx, item.entry.Name()) != item.size {
			continue
		}
		if name := s.detachCachedImage(ctx, root, item.entry, plan.origins, false); name != "" && root.RemoveAll(name) == nil {
			released += item.size
			removed++
		}
	}
	return 200, object{"removed": removed, "released_bytes": released, "skipped": len(plan.images) - removed}, nil
}
