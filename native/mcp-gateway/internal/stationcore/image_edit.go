//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"decklab/mcp-gateway/internal/stationartifact"
	"decklab/mcp-gateway/internal/stationimage"
	"decklab/mcp-gateway/internal/stationpath"
	"decklab/mcp-gateway/internal/stationtask"
)

type imageEdit struct {
	w               imageWorkspace
	action, content string
	member          stationimage.Member
	replacement     *stationartifact.Record
	choice          object
}

func (s *Station) workDir(ctx context.Context, id string, bytes int64) (string, func(), error) {
	bad := problem(503, "控制机空间不足，无法建立镜像工作副本")
	if !taskID.MatchString(id) {
		return "", nil, bad
	}
	c := &s.flashCache
	c.mu.Lock()
	defer c.mu.Unlock()
	base := filepath.Join(s.flashRoot(), "workdirs")
	if os.MkdirAll(base, 0700) != nil || !stationpath.Physical(base) {
		return "", nil, bad
	}
	_, free, ok := disk(base)
	if !ok {
		return "", nil, bad
	}
	budget, e := s.cacheBudget(ctx, flashCacheLimit, int64(free))
	if e != nil {
		return "", nil, e
	}
	if bytes > budget {
		return "", nil, bad
	}
	target := filepath.Join(base, "image-"+id)
	if os.Mkdir(target, 0770) != nil {
		return "", nil, bad
	}
	if os.Chmod(target, 0770) != nil {
		_ = os.Remove(target)
		return "", nil, bad
	}
	c.reserved += bytes
	return target, sync.OnceFunc(func() { c.mu.Lock(); c.reserved -= bytes; c.mu.Unlock() }), nil
}
func (s *Station) discardWorkDir(id string) {
	base := filepath.Join(s.flashRoot(), "workdirs")
	if !taskID.MatchString(id) || !stationpath.Physical(base) {
		return
	}
	r, e := os.OpenRoot(base)
	if e != nil {
		return
	}
	defer r.Close()
	key := "image-" + id
	if f, e := r.Lstat(key); e == nil && f.IsDir() {
		_ = r.RemoveAll(key)
	}
}
func (s *Station) recoverWorkspace(ctx context.Context, id, output string) {
	if output != "" {
		row, e := s.artifacts.Get(ctx, output, stationartifact.Owner{Actor: "web"})
		if e != nil || row.State != "failed" || s.artifacts.RemoveFailed(ctx, output) != nil {
			return
		}
	}
	s.discardWorkDir(id)
}

func (x imageEdit) run(j *job) error {
	if ok, e := j.startHostedImage(); e != nil || !ok {
		return e
	}
	result, e := x.modify(j)
	if errors.Is(e, stationimage.ErrChanged) || errors.Is(e, stationimage.ErrMember) {
		e = problem(409, "目录已变化，请刷新后重试")
	}
	return j.finishHostedImage(result, e, true)
}
func (x imageEdit) modify(j *job) (object, error) {
	s, ctx, w := j.s, j.ctx, x.w
	src := w.files
	if w.editable {
		unlock, e := s.flashCache.imageDirectoryLock(ctx, src.Root)
		if e != nil {
			return nil, e
		}
		defer unlock()
	}
	unlock, e := s.flashCache.imageLock(ctx, w.row.SHA256)
	if e != nil {
		return nil, e
	}
	defer unlock()
	if e = j.flashCheck(); e != nil {
		return nil, e
	}
	if e = s.artifacts.WithClaims([]string{w.row.ID}, true, func() error {
		return j.prepChange(stationtask.ImagePrepare{Event: "begin", Workspace: s.imageDir(w.row.SHA256)})
	}); e != nil {
		return nil, e
	}
	if e = src.Match(ctx); e != nil {
		return nil, e
	}
	dest := src
	clone := !w.editable || j.r.actor != "web" || x.action == "fork" || x.action == "select-table"
	if clone {
		target, release, e := s.workDir(ctx, j.id, src.Bytes)
		if e != nil {
			return nil, e
		}
		defer release()
		keep := false
		defer func() {
			if !keep && !s.registry.Lost() {
				s.discardWorkDir(j.id)
			}
		}()
		var last time.Time
		e = src.Fork(ctx, target, func(done int64) error {
			if time.Since(last) < 200*time.Millisecond && done != src.Bytes {
				return nil
			}
			last = time.Now()
			if e := j.flashCheck(); e != nil {
				return e
			}
			return j.prepStage("copying-image-directory", done, src.Bytes)
		})
		if errors.Is(e, os.ErrExist) {
			return nil, problem(409, "目标磁盘上有文件或目录重名，请检查大小写和 Unicode 写法。")
		}
		if e != nil {
			return nil, e
		}
		dest, e = scanImageTree(ctx, target)
		if e != nil {
			return nil, e
		}
		// The destination may normalize a name even without a collision.
		if !slices.EqualFunc(src.Files, dest.Files, func(a, b stationimage.Member) bool {
			return a.Name == b.Name && a.Size == b.Size
		}) {
			return nil, stationimage.ErrChanged
		}
		result, e := x.publish(j, dest, true)
		keep = e == nil
		return result, e
	}
	return x.publish(j, dest, false)
}
func (x imageEdit) publish(j *job, dest *stationimage.Tree, shared bool) (object, error) {
	if e := j.flashCheck(); e != nil {
		return nil, e
	}
	s := j.s
	name := filepath.Base(x.w.files.Root) + "-edited"
	switch x.action {
	case "fork":
		name = filepath.Base(x.w.files.Root) + "-work"
	case "select-table":
		base := []rune(strings.TrimSuffix(x.w.row.Name, ".directory"))
		name = string(base[:min(len(base), 155)]) + " [" + text(x.choice, "name") + "]"
	}
	name = imageDirectoryLabel(name)
	if x.action != "fork" {
		m, e := dest.Select(x.member.Name)
		if e != nil {
			return nil, e
		}
		var reader io.Reader = strings.NewReader(x.content)
		expected := fingerprint(x.content)
		if x.replacement != nil {
			row, stream, e := s.artifacts.Read(j.ctx, x.replacement.ID, x.w.owner, "")
			if e != nil {
				return nil, e
			}
			defer stream.Close()
			if row.SHA256 != x.replacement.SHA256 || row.State != "ready" || row.Direction != "upload" {
				return nil, problem(409, "替换文件 SHA-256 已变化")
			}
			reader, expected = stream, row.SHA256
		}
		if e = dest.Replace(j.ctx, m, reader, expected, shared); e != nil {
			return nil, e
		}
	}
	// Once an owner has changed a local file, publish its new seal even if
	// cancellation arrives between the atomic rename and the journal update.
	r := j.r
	if !shared {
		r.ctx = context.WithoutCancel(j.ctx)
	}
	return s.registerDirectory(r, j, dest.Root, name, x.choice, false)
}
