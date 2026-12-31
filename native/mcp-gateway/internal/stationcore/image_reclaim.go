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

// The preparation receipt covers one extraction, not its parent. Flash and
// preview also store loaders and NOR snapshots beside it. They must never be
// counted, moved or removed with the extracted files.
type idleImage struct {
	entry os.FileInfo
	parts []os.FileInfo
	size  int64
}

func (s *Station) disposableImage(ctx context.Context, entry os.FileInfo) (idleImage, bool) {
	digest := entry.Name()
	dir := s.imageDir(digest)
	if !stationflash.OwnedWorkspace(s.flashRoot(), dir) {
		return idleImage{}, false
	}
	seal := "prepared-" + digest + ".json"
	receipt, err := os.Lstat(filepath.Join(dir, seal))
	if err != nil || !receipt.Mode().IsRegular() {
		return idleImage{}, false
	}
	doc, err := stationflash.ReadReceipt(dir, seal, 16<<20)
	if err != nil || usbNumber(doc, "version") != 1 || doc["artifact_sha256"] != digest {
		return idleImage{}, false
	}
	root := text(doc, "root_path")
	rel, err := filepath.Rel(dir, root)
	first, _, _ := strings.Cut(rel, string(filepath.Separator))
	if err != nil || !filepath.IsLocal(rel) || !strings.HasPrefix(first, "image-") ||
		filepath.Clean(root) != root || !stationpath.Physical(root) || !preparedMembersValid(doc) {
		return idleImage{}, false
	}
	// Check the entire outer directory, even if the package is nested.
	outer := filepath.Join(dir, first)
	extraction, err := os.Lstat(outer)
	if err != nil || !extraction.IsDir() {
		return idleImage{}, false
	}
	item := idleImage{entry: entry, parts: []os.FileInfo{receipt}, size: receipt.Size()}
	if meta, err := os.Lstat(filepath.Join(dir, "image-metadata.json")); err == nil && meta.Mode().IsRegular() {
		item.parts = append(item.parts, meta)
		item.size += meta.Size()
	} else if !errors.Is(err, fs.ErrNotExist) {
		return idleImage{}, false
	}
	item.parts = append(item.parts, extraction)
	files, _ := doc["files"].([]any)
	allowed := make(map[string]bool, len(files))
	for _, v := range files {
		m, _ := v.(object)
		allowed[filepath.Join(root, text(m, "name"))] = true
	}
	err = filepath.WalkDir(outer, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() && imagePathsOverlap(root, path) {
			return nil
		}
		if !allowed[path] || !d.Type().IsRegular() {
			return fs.ErrInvalid
		}
		info, err := d.Info()
		if err == nil {
			item.size += info.Size()
			delete(allowed, path)
		}
		return err
	})
	if err != nil || len(allowed) != 0 {
		return idleImage{}, false
	}
	return item, true
}

func sameCacheEntry(root *os.Root, path string, entry os.FileInfo) bool {
	now, err := root.Lstat(path)
	return err == nil && os.SameFile(entry, now) && now.ModTime().Equal(entry.ModTime()) && now.Size() == entry.Size()
}

func (s *Station) detachCachedImage(ctx context.Context, root *os.Root, item idleImage, origins map[string]string, unreferencedOnly bool) string {
	c := &s.flashCache
	c.mu.Lock()
	defer c.mu.Unlock()
	name := item.entry.Name()
	if c.images[name] != nil || (!unreferencedOnly && c.reserved != 0) {
		return ""
	}
	retired := ".evicted-" + randomID()
	ok, err := s.registry.GuardImageCache(ctx, name, func(snapshot stationtask.ImageCacheSnapshot) bool {
		if unreferencedOnly && snapshot.Referenced || imageInUse(snapshot, origins, s.imageDir(name)) ||
			!sameCacheEntry(root, name, item.entry) {
			return false
		}
		for _, part := range item.parts {
			if !sameCacheEntry(root, filepath.Join(name, part.Name()), part) {
				return false
			}
		}
		if ctx.Err() != nil || root.Mkdir(retired, 0700) != nil {
			return false
		}
		// Detach the receipt first. A partially moved image must not be
		// reused. Restore it last if any subsequent rename fails.
		for i, part := range item.parts {
			base := part.Name()
			if root.Rename(filepath.Join(name, base), filepath.Join(retired, base)) != nil {
				for j := i - 1; j >= 0; j-- {
					base = item.parts[j].Name()
					if root.Rename(filepath.Join(retired, base), filepath.Join(name, base)) != nil {
						return false
					}
				}
				root.Remove(retired)
				return false
			}
		}
		// Only remove an empty parent. Never recursively remove the digest.
		root.Remove(name)
		return true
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
	item, ok := s.disposableImage(ctx, entry)
	if !ok {
		return retained
	}
	name := s.detachCachedImage(ctx, root, item, origins, true)
	if name == "" || root.RemoveAll(name) != nil {
		return retained
	}
	return object{"status": "removed", "released_bytes": item.size}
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
		if item, ok := s.disposableImage(ctx, entry); ok {
			name := s.detachCachedImage(ctx, root, item, origins, false)
			if name != "" && root.RemoveAll(name) == nil {
				removed += item.size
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
