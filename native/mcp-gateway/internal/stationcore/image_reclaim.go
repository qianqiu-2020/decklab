//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationpath"
	"decklab/mcp-gateway/internal/stationtask"
)

// The executor does not report the final expanded size of a failing archive.
// Bound reclamation by the most this job can use, never by the whole pool.
type imageCacheShortage struct {
	cause  error
	bytes  int64
	size   int64
	budget imageAllowance
}

func (e *imageCacheShortage) Error() string { return e.cause.Error() }
func (e *imageCacheShortage) Unwrap() error { return e.cause }

func imageShortfall(size int64, budget imageAllowance, cause error) error {
	missing := min(flashCacheLimit, min(size, flashCacheLimit)+imageExpansionLimit) - budget.total
	return &imageCacheShortage{cause: cause, bytes: max(0, missing), size: size, budget: budget}
}

func (e *imageCacheShortage) detail() string {
	p := e.budget.space
	reason := "刷机缓存额度不足。请在「镜像商店 → 磁盘占用」查看可清理的缓存。"
	if e.bytes == 0 {
		reason = "已分配最大准备额度，请核对镜像展开上限和包内容。"
	} else if p.diskBudget() < p.remaining() {
		reason = "控制机磁盘可用空间不足。请在「镜像商店 → 磁盘占用」核对磁盘余量。"
	}
	if p.reserved > 0 && e.bytes > 0 {
		reason += "其他任务已预留空间，可等任务结束后重试。"
	}
	expanded := min(imageExpansionLimit, max(0, e.budget.total-e.size))
	detail := fmt.Sprintf("本次准备额度 %.2f GiB，原包 %.2f GiB，最多可展开 %.2f GiB。",
		float64(e.budget.total)/(1<<30), float64(e.size)/(1<<30), float64(expanded)/(1<<30))
	var failure *stationflash.Failure
	if errors.As(e.cause, &failure) && failure.DiagnosticID != "" {
		detail += "（诊断 " + failure.DiagnosticID + "）"
	}
	return reason + detail
}

func imagePathsOverlap(a, b string) bool {
	ab, errAB := filepath.Rel(a, b)
	ba, errBA := filepath.Rel(b, a)
	return errAB == nil && filepath.IsLocal(ab) || errBA == nil && filepath.IsLocal(ba)
}

// Resolve directory origins outside the registry guard. An import may point
// at a child of a cache directory without having the same artifact digest.
func (s *Station) cacheOrigins(ctx context.Context) (map[string]string, *stationtask.ImageCacheSnapshot) {
	q := stationtask.ImagePrepare{Action: "cache"}
	q.Actor = "system"
	reply, err := s.registry.ImagePrepare(ctx, q)
	if err != nil || reply.Cache == nil || reply.Cache.Blocked {
		return nil, nil
	}
	origins := map[string]string{}
	for _, id := range reply.Cache.Directories {
		var origin imageOrigin
		b, err := s.artifacts.Origin(id)
		if ctx.Err() != nil || err != nil || json.Unmarshal(b, &origin) != nil || origin.Version != 1 ||
			len(origin.Files) == 0 || !absolutePath(origin.Root) {
			return nil, nil
		}
		origins[id] = filepath.Clean(origin.Root)
	}
	return origins, reply.Cache
}

func imageInUse(snapshot stationtask.ImageCacheSnapshot, origins map[string]string, dir string) bool {
	if slices.Contains(snapshot.Digests, filepath.Base(dir)) {
		return true
	}
	for _, p := range snapshot.Workspaces {
		if imagePathsOverlap(dir, p) {
			return true
		}
	}
	for _, id := range snapshot.Directories {
		if p, known := origins[id]; !known || imagePathsOverlap(dir, p) {
			return true
		}
	}
	return false
}

// Only sealed, generated extractions are disposable. Leave modified payloads,
// unrecognised files, original directories and user-edited workdirs alone.
func (s *Station) disposableImageBytes(ctx context.Context, digest string) int64 {
	dir := s.imageDir(digest)
	if !stationflash.OwnedWorkspace(s.flashRoot(), dir) {
		return 0
	}
	seal := "prepared-" + digest + ".json"
	doc, err := stationflash.ReadReceipt(dir, seal, 16<<20)
	if err != nil || usbNumber(doc, "version") != 1 || doc["artifact_sha256"] != digest {
		return 0
	}
	root := text(doc, "root_path")
	// Archives often wrap fastboot.yaml in one or more folders. The first
	// component must still be the executor's extraction directory, and the
	// walk below must account for every file, including siblings of root.
	rel, err := filepath.Rel(dir, root)
	if err != nil || !filepath.IsLocal(rel) || !strings.HasPrefix(rel, "image-") || !stationpath.Physical(root) || !preparedMembersValid(doc) {
		return 0
	}
	allowed := map[string]bool{filepath.Join(dir, seal): true, filepath.Join(dir, "image-metadata.json"): true}
	files, _ := doc["files"].([]any)
	for _, item := range files {
		m, _ := item.(object)
		allowed[filepath.Join(root, text(m, "name"))] = true
	}
	var total int64
	err = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if entry.IsDir() && (path == dir || imagePathsOverlap(root, path)) {
			return nil
		}
		if !allowed[path] || !entry.Type().IsRegular() {
			return fs.ErrInvalid
		}
		info, err := entry.Info()
		if err == nil {
			total += info.Size()
		}
		return err
	})
	if err != nil {
		return 0
	}
	return total
}

func (s *Station) detachCachedImage(ctx context.Context, root *os.Root, entry os.FileInfo, origins map[string]string, unreferencedOnly bool) string {
	c := &s.flashCache
	c.mu.Lock()
	defer c.mu.Unlock()
	name := entry.Name()
	if c.images[name] != nil || (!unreferencedOnly && c.reserved != 0) {
		return ""
	}
	retired := ".evicted-" + randomID()
	ok, err := s.registry.GuardImageCache(ctx, name, func(snapshot stationtask.ImageCacheSnapshot) bool {
		if unreferencedOnly && snapshot.Referenced || imageInUse(snapshot, origins, s.imageDir(name)) {
			return false
		}
		now, err := root.Lstat(name)
		return err == nil && os.SameFile(entry, now) && now.ModTime().Equal(entry.ModTime()) &&
			ctx.Err() == nil && root.Rename(name, retired) == nil
	})
	if err != nil || !ok {
		return ""
	}
	return retired
}

// An explicit delete is limited to the exact digest of the removed upload.
// The artifact was already deleted. Report cache retention separately even
// if the client disconnects, the registry is busy or a filesystem check fails.
func (s *Station) removeDeletedImage(ctx context.Context, digest string) object {
	retained := object{"status": "retained"}
	if !stationtask.ValidDigest(digest) || !s.flashCache.reclaim.TryLock() {
		return retained
	}
	defer s.flashCache.reclaim.Unlock()
	dir := s.imageDir("")
	if _, err := os.Lstat(s.imageDir(digest)); os.IsNotExist(err) {
		return object{"status": "absent"}
	}
	if ctx.Err() != nil || s.registry.Degraded() || !stationpath.Physical(dir) {
		return retained
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return retained
	}
	defer root.Close()
	entry, err := root.Lstat(digest)
	if err != nil || !entry.IsDir() {
		return retained
	}
	origins, snapshot := s.cacheOrigins(ctx)
	if snapshot == nil {
		return retained
	}
	size := s.disposableImageBytes(ctx, digest)
	if size == 0 {
		return retained
	}
	name := s.detachCachedImage(ctx, root, entry, origins, true)
	if name == "" || root.RemoveAll(name) != nil {
		return retained
	}
	return object{"status": "removed", "released_bytes": size}
}

func (s *Station) reclaimImageCache(ctx context.Context, need int64) bool {
	c := &s.flashCache
	if need <= 0 || ctx.Err() != nil || s.registry.Degraded() || !c.reclaim.TryLock() {
		return false
	}
	defer c.reclaim.Unlock()
	dir := s.imageDir("")
	if !stationpath.Physical(dir) {
		return false
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return false
	}
	defer root.Close()
	origins, snapshot := s.cacheOrigins(ctx)
	if snapshot == nil {
		return false
	}
	candidates, err := cachedImages(root)
	if err != nil {
		return false
	}
	var removed int64
	for _, entry := range candidates {
		if ctx.Err() != nil || removed >= need {
			break
		}
		size := s.disposableImageBytes(ctx, entry.Name())
		if size > 0 {
			name := s.detachCachedImage(ctx, root, entry, origins, false)
			if name != "" && root.RemoveAll(name) == nil {
				removed += size
			}
		}
	}
	return removed > 0
}

func cachedImages(root *os.Root) ([]os.FileInfo, error) {
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return nil, err
	}
	var candidates []os.FileInfo
	for _, entry := range entries {
		if entry.IsDir() && stationtask.ValidDigest(entry.Name()) {
			if info, err := root.Lstat(entry.Name()); err == nil && info.IsDir() {
				candidates = append(candidates, info)
			}
		}
	}
	slices.SortStableFunc(candidates, func(a, b os.FileInfo) int { return a.ModTime().Compare(b.ModTime()) })
	return candidates, nil
}
