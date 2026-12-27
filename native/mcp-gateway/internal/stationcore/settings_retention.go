//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"decklab/mcp-gateway/internal/stationlog"
	"decklab/mcp-gateway/internal/stationtask"
)

type retentionState struct {
	once    sync.Once
	aliases sync.Mutex
	changed atomic.Uint64
	last    atomic.Pointer[retentionResult]
}

type retentionResult struct {
	at              float64
	removed, errors int
	bytes           int64
}

func (s *Station) retentionPolicy() (int, bool) {
	if s.config.Settings == nil {
		return 0, true
	}
	env := s.config.Settings.Environment()
	days, e := strconv.ParseUint(env["LOG_RETENTION_DAYS"], 10, 16)
	if e != nil || days > 36500 {
		days = 0
	}
	return int(days), env["LOG_RETENTION_KEEP_MARKED"] != "0"
}

func (s *Station) retentionStatus() object {
	days, keep := s.retentionPolicy()
	last := s.retention.last.Load()
	if last == nil {
		last = &retentionResult{}
	}
	return object{"retention_days": days, "keep_marked": keep, "removed": last.removed, "errors": last.errors, "bytes": last.bytes, "last_run": last.at}
}

// Called under the scan lock after successful discovery. Never schedule a
// sweep before the collector has reattached any handed-off log writers.
func (s *Station) startRetention() {
	days, keep := s.retentionPolicy()
	if days == 0 {
		return
	}
	s.workers.Go(func() {
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for {
			if !s.degrading() {
				s.pruneLogs(s.ctx, time.Now(), days, keep)
			}
			select {
			case <-s.ctx.Done():
				return
			case <-ticker.C:
			}
		}
	})
}

var dailyLog = regexp.MustCompile(`^(?:serial(?:-[^/]*)?|(?:ssh|adb)-[^/]+)-([0-9]{8})\.log$`)

type archiveProtection struct {
	target      view
	generation  uint64
	files       map[string]bool
	unknownBoot bool
}

func (s *Station) archiveView(dir string) (view, error) {
	rows, _ := s.views()
	var result view
	for _, v := range rows {
		location := ""
		if v.b != nil {
			location = v.b.archive
		} else if v.a != nil {
			location = filepath.Join("_unprovisioned", v.a.temporary, v.a.id)
		}
		if location == "" {
			return view{}, stationlog.ErrMissing
		}
		if location != dir {
			// The spelling returned by WalkDir can differ from the board's
			// serial on a case-insensitive volume. A case-only match on a
			// case-sensitive volume may instead be another board's archive.
			if !strings.EqualFold(location, dir) {
				continue
			}
			registered, err := s.logs.Lstat(location)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil || !registered.IsDir() {
				return view{}, stationlog.ErrMissing
			}
			walked, err := s.logs.Lstat(dir)
			if err != nil || !walked.IsDir() {
				return view{}, stationlog.ErrMissing
			}
			if !os.SameFile(registered, walked) {
				continue
			}
		}
		if result != (view{}) {
			return view{}, stationlog.ErrMissing
		}
		result = v
	}
	return result, nil
}

// Boot spans are indexed outside the device and writer locks. A later
// rebind or alias edit invalidates this snapshot before deletion.
func (s *Station) protectArchive(ctx context.Context, dir string, keep bool) (archiveProtection, error) {
	p := archiveProtection{generation: s.retention.changed.Load(), files: map[string]bool{}}
	v, e := s.archiveView(dir)
	if e != nil {
		return p, e
	}
	p.target = v
	marked := map[string]bool{}
	if keep && v.b != nil {
		aliases, e := s.registry.Directory(ctx, stationtask.DirectoryRequest{Action: "archive-aliases", Serial: optional(v.serial())})
		if e != nil || aliases.Aliases == nil {
			return p, stationlog.ErrMissing
		}
		for _, item := range *aliases.Aliases {
			if item.Kind == "file" {
				p.files[item.Name] = true
			} else if item.Kind == "boot" {
				marked[item.Name] = true
			}
		}
	}
	if v.a == nil && len(marked) == 0 {
		return p, nil
	}
	r := request{ctx: ctx}
	logs, e := s.logsFor(v, r)
	if e != nil {
		return p, e
	}
	defer logs.close()
	boots, _, e := logs.snapshot(r, false)
	if e != nil {
		return p, e
	}
	p.unknownBoot = v.a != nil && len(boots) == 0
	for i, boot := range boots {
		if i == 0 && v.a != nil || marked[boot.ID] || slices.ContainsFunc(boot.Legacy, func(p stationlog.LegacyStart) bool { return marked[p.ID] }) {
			for _, part := range boot.Parts {
				p.files[part.File] = true
			}
		}
	}
	return p, nil
}

func (s *Station) removeExpired(ctx context.Context, dir, name string, prior fs.FileInfo, p archiveProtection, cutoff time.Time) (bool, error) {
	if p.files[name] || p.unknownBoot && stationlog.Kind(name) == "serial" {
		return false, nil
	}
	if err := s.lockScan(ctx); err != nil {
		return false, err
	}
	defer s.scan.Unlock()
	if ctx.Err() != nil || s.degrading() {
		return false, stationlog.ErrMissing
	}
	if !s.retention.aliases.TryLock() {
		return false, stationlog.ErrMissing
	}
	defer s.retention.aliases.Unlock()
	current, e := s.archiveView(dir)
	if e != nil || current != p.target || s.retention.changed.Load() != p.generation {
		return false, stationlog.ErrMissing
	}
	if a := current.a; a != nil {
		a.shells.mu.Lock()
		defer a.shells.mu.Unlock()
		writers := []*serialLog{&a.log}
		for _, session := range a.shells.active {
			writers = append(writers, &session.log)
		}
		for _, writer := range writers {
			writer.mu.Lock()
			defer writer.mu.Unlock()
			if writer.file != nil && filepath.Base(writer.name) == name {
				return false, nil
			}
		}
	}
	root := s.logs
	if dir != "." {
		root, e = stationlog.Directory(s.logs, dir)
		if e != nil {
			return false, e
		}
		defer root.Close()
	}
	info, e := root.Lstat(name)
	if e != nil {
		return false, e
	}
	if !info.Mode().IsRegular() || !os.SameFile(prior, info) || !info.ModTime().Equal(prior.ModTime()) || info.Size() != prior.Size() || !info.ModTime().Before(cutoff) {
		return false, nil
	}
	if e = root.Remove(name); e != nil {
		return false, e
	}
	return true, nil
}

func (s *Station) pruneLogs(ctx context.Context, now time.Time, days int, keep bool) retentionResult {
	result := retentionResult{}
	if days <= 0 || days > 36500 {
		return result
	}
	cutoff := now.Add(-time.Duration(days) * 24 * time.Hour)
	cutoffDay := cutoff.Format("20060102")
	protected := map[string]archiveProtection{}
	_ = fs.WalkDir(s.logs.FS(), ".", func(path string, entry fs.DirEntry, walkErr error) error {
		if ctx.Err() != nil {
			return fs.SkipAll
		}
		if walkErr != nil {
			if !errors.Is(walkErr, os.ErrNotExist) {
				result.errors++
			}
			return nil
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		name := entry.Name()
		match := dailyLog.FindStringSubmatch(name)
		if match == nil || match[1] >= cutoffDay {
			return nil
		}
		if _, e := time.Parse("20060102", match[1]); e != nil {
			return nil
		}
		prior, e := entry.Info()
		if e != nil {
			if !errors.Is(e, os.ErrNotExist) {
				result.errors++
			}
			return nil
		}
		if !prior.Mode().IsRegular() || !prior.ModTime().Before(cutoff) {
			return nil
		}
		dir := filepath.Dir(filepath.FromSlash(path))
		p, ok := protected[dir]
		if !ok {
			p, e = s.protectArchive(ctx, dir, keep)
			if e != nil {
				result.errors++
				return nil
			}
			protected[dir] = p
		}
		removed, e := s.removeExpired(ctx, dir, name, prior, p, cutoff)
		if e != nil && !errors.Is(e, os.ErrNotExist) {
			result.errors++
		}
		if removed {
			result.removed++
			result.bytes += prior.Size()
		}
		return nil
	})
	result.at = float64(now.UnixNano()) / 1e9
	s.retention.last.Store(&result)
	return result
}
