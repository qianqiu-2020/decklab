//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationtask"
)

func sparseCacheFile(t *testing.T, path string, size int64) os.FileInfo {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, size); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info
}

func cachedExtraction(t *testing.T, s *Station, key string, size int64) string {
	t.Helper()
	sha := fingerprint(key)
	dir := s.imageDir(sha)
	root := filepath.Join(dir, "image-123")
	info := sparseCacheFile(t, filepath.Join(root, "disk.img"), size)
	member := object{"name": info.Name(), "size": size, "modified_ns": info.ModTime().UnixNano()}
	manifest := sparseCacheFile(t, filepath.Join(root, "fastboot.yaml"), 2)
	marker := object{"name": manifest.Name(), "size": manifest.Size(), "modified_ns": manifest.ModTime().UnixNano()}
	b, err := json.Marshal(object{"version": 1, "artifact_sha256": sha, "root_path": root, "files": []any{member, marker}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "prepared-"+sha+".json"), b, 0600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestImageQuotaPreparation(t *testing.T) {
	for _, scenario := range []string{"retry", "preflight", "twice", "no-candidate", "unknown-cleanup", "other-error", "full-budget"} {
		t.Run(scenario, func(t *testing.T) {
			f := apiStation(t, false)
			file := f.stageNamed(t, "system.tar.gz", []byte("sealed"))
			work := filepath.Join(f.s.flashRoot(), "workdirs", "edited", "disk.img")
			size := int64(44 << 30)
			if scenario == "preflight" {
				size = flashCacheLimit - (10 << 30)
			} else if scenario == "full-budget" {
				size = 1
			}
			sparseCacheFile(t, work, size)
			var idle string
			if scenario != "no-candidate" {
				idle = cachedExtraction(t, f.s, "old", 10<<30)
			}
			var attempts atomic.Int32
			var first atomic.Int64
			f.s.config.Flash = func(ctx context.Context, op string, q object, event stationflash.EventSink) (object, error) {
				if op != "prepare-image" || child(q, "artifact")["sha256"] != file["sha256"] || q["max_expanded_bytes"] != imageExpansionLimit {
					t.Errorf("unexpected operation or source: %s", op)
					return nil, errors.New("unapproved")
				}
				n := attempts.Add(1)
				budget := q["max_cache_bytes"].(int64)
				if n == 1 {
					first.Store(budget)
				}
				if scenario == "preflight" || scenario == "retry" && n == 2 {
					if scenario == "retry" && budget <= first.Load() {
						t.Error("retry did not recompute budget")
					}
					return imageFixture(t, op, q)
				}
				if scenario == "other-error" {
					return nil, &stationflash.Failure{Code: "capacity-mismatch", Message: "unrelated error"}
				}
				return nil, &stationflash.Failure{Code: "image-cache-quota", Message: "quota exceeded", CleanupUnknown: scenario == "unknown-cleanup"}
			}
			id := text(child(f.call(t, "image-prepare", object{"id": file["id"], "request_id": randomID()}, 202), "task"), "id")
			task := f.waitJob(t, id)
			retry := scenario == "retry" || scenario == "twice"
			success := scenario == "retry" || scenario == "preflight"
			if (attempts.Load() == 2) != retry || attempts.Load() < 1 || attempts.Load() > 2 || (task["state"] == "completed") != success {
				t.Fatalf("attempts=%d state=%v error=%v", attempts.Load(), task["state"], task["error"])
			}
			if idle != "" {
				if _, err := os.Stat(idle); os.IsNotExist(err) != (retry || scenario == "preflight") {
					t.Fatalf("unexpected cache removal: %v", err)
				}
			}
			if st, err := os.Stat(work); err != nil || st.Size() != size {
				t.Fatal("edited workspace lost")
			}
			if scenario == "no-candidate" || scenario == "twice" {
				if !strings.Contains(text(task, "error"), "GiB") {
					t.Fatalf("missing quota detail: %v", task["error"])
				}
			}
			if scenario == "unknown-cleanup" {
				if child(task, "flash")["recovery_required"] != true {
					t.Fatal("unknown cleanup lost its recovery hold")
				}
			} else if row := child(f.call(t, "artifact?id="+text(file, "id"), nil, 200), "artifact"); row["state"] != "ready" {
				t.Fatal("sealed input was not released")
			}
		})
	}
}

func TestImageReclaimProtectsActiveAndUnownedData(t *testing.T) {
	f := apiStation(t, false)
	s := f.s
	ctx := t.Context()
	locked := cachedExtraction(t, s, "locked", 1)
	unlock, err := s.flashCache.imageLock(ctx, filepath.Base(locked))
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	edited := cachedExtraction(t, s, "edited", 1)
	sparseCacheFile(t, filepath.Join(edited, "image-123", "disk.img"), 2)
	foreign := cachedExtraction(t, s, "foreign", 1)
	sparseCacheFile(t, filepath.Join(foreign, "notes.txt"), 1)
	unsealed := s.imageDir(fingerprint("unsealed"))
	sparseCacheFile(t, filepath.Join(unsealed, "file"), 1)
	link := s.imageDir(fingerprint("link"))
	if err := os.Symlink(foreign, link); err != nil {
		t.Fatal(err)
	}
	recent := cachedExtraction(t, s, "recent", 10)
	old := cachedExtraction(t, s, "old", 10)
	then := time.Now().Add(-time.Hour)
	if err := os.Chtimes(old, then, then); err != nil {
		t.Fatal(err)
	}
	cancelled, stop := context.WithCancel(ctx)
	stop()
	if s.reclaimImageCache(cancelled, 1) {
		t.Fatal("reclaimed after cancellation")
	}
	s.flashCache.reserved = 1
	if s.reclaimImageCache(ctx, 1) {
		t.Fatal("reclaimed during another reservation")
	}
	s.flashCache.reserved = 0
	if !s.reclaimImageCache(ctx, 1) {
		t.Fatal("no removal")
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("oldest still present: %v", err)
	}
	for _, path := range []string{recent, locked, edited, foreign, unsealed, link} {
		if _, err := os.Lstat(path); err != nil {
			t.Fatalf("unexpected removal: %s", path)
		}
	}
	if !s.reclaimImageCache(ctx, flashCacheLimit) || s.reclaimImageCache(ctx, 1) {
		t.Fatal("invalid candidate selection")
	}
	for _, path := range []string{locked, edited, foreign, unsealed, link} {
		if _, err := os.Lstat(path); err != nil {
			t.Fatalf("unexpected removal: %s", path)
		}
	}
}

func TestImageReclaimGuardsSourcePaths(t *testing.T) {
	f := apiStation(t, false)
	dir := cachedExtraction(t, f.s, "source", 4)
	path := filepath.Join(dir, "image-123")
	for _, snapshot := range []stationtask.ImageCacheSnapshot{
		{Digests: []string{filepath.Base(dir)}},
		{Workspaces: []string{dir}},
		{Workspaces: []string{path}},
		{Directories: []string{"new-import"}},
	} {
		if !imageInUse(snapshot, nil, dir) {
			t.Fatalf("unprotected source: %+v", snapshot)
		}
	}
	workspaceJob(t, f, object{"action": "import", "path": path, "request_id": randomID()})
	if f.s.reclaimImageCache(t.Context(), 1) {
		t.Fatal("removed the source of a live directory import")
	}
}

func TestDeleteImageReleasesOnlyLastUnclaimedExtraction(t *testing.T) {
	f := apiStation(t, false)
	first := f.stageNamed(t, "first.tar.gz", []byte("same"))
	second := f.stageNamed(t, "second.tar.gz", []byte("same"))
	dir := cachedExtraction(t, f.s, "same", 512)
	other := cachedExtraction(t, f.s, "other", 512)
	remove := func(file object, want string) {
		t.Helper()
		reply := f.call(t, "artifact-delete", object{"id": file["id"]}, 200)
		cache := child(reply, "image_cache")
		if child(reply, "artifact")["state"] != "deleted" || cache["status"] != want {
			t.Fatalf("deletion receipt: %v", reply)
		}
		if want == "removed" && cache["released_bytes"].(float64) < 512 {
			t.Fatalf("missing released bytes: %v", cache)
		}
	}
	remove(first, "retained")
	if _, err := os.Stat(dir); err != nil {
		t.Fatal("shared cache was removed", err)
	}
	remove(second, "removed")
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("orphan still present: %v", err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatal("unrelated cache was removed", err)
	}
	third := f.stageNamed(t, "third.tar.gz", []byte("other"))
	unlock, err := f.s.flashCache.imageLock(t.Context(), filepath.Base(other))
	if err != nil {
		t.Fatal(err)
	}
	remove(third, "retained")
	unlock()
	if _, err := os.Stat(other); err != nil {
		t.Fatal("locked cache was removed", err)
	}
	remove(f.stageNamed(t, "pending.zip", []byte("not prepared")), "absent")
}
