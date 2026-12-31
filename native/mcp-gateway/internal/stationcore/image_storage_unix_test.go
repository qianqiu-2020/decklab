//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationflash"
)

// Both importers preserve a package's outer directories under image-<id>.
func nestedExtraction(t *testing.T, s *Station, key string, size int64) string {
	t.Helper()
	dir := cachedExtraction(t, s, key, size)
	root := filepath.Join(dir, "image-123")
	child := filepath.Join(root, "bundle", "release")
	if err := os.MkdirAll(child, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"disk.img", "fastboot.yaml"} {
		if err := os.Rename(filepath.Join(root, name), filepath.Join(child, name)); err != nil {
			t.Fatal(err)
		}
	}
	seal := filepath.Join(dir, "prepared-"+filepath.Base(dir)+".json")
	b, err := os.ReadFile(seal)
	if err != nil {
		t.Fatal(err)
	}
	b = []byte(strings.Replace(string(b), root, child, 1))
	if err = os.WriteFile(seal, b, 0600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestReclaimNestedExtraction(t *testing.T) {
	s := apiStation(t, false).s
	nested := nestedExtraction(t, s, "bundle", 4096)
	other := nestedExtraction(t, s, "unlisted", 512)
	sparseCacheFile(t, filepath.Join(other, "image-123", "original.img"), 1)
	if !s.reclaimImageCache(t.Context(), 1) {
		t.Fatal("verified nested image was not reclaimed")
	}
	if _, err := os.Stat(nested); !os.IsNotExist(err) {
		t.Fatal("nested extraction retained", err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatal("unlisted sibling was removed", err)
	}
}

func TestImageStorageSummaryAndReclaim(t *testing.T) {
	f := apiStation(t, false)
	s := f.s
	file := f.stageNamed(t, "sample.zip", []byte("new"))
	dir := nestedExtraction(t, s, "new", 5<<20)
	edited := cachedExtraction(t, s, "edited", 8192)
	sparseCacheFile(t, filepath.Join(edited, "image-123", "unsealed.txt"), 8)
	temp := filepath.Join(s.flashRoot(), "cache", "scratch")
	work := filepath.Join(s.flashRoot(), "workdirs", "edited", "saved.bin")
	sparseCacheFile(t, temp, 2<<20)
	sparseCacheFile(t, work, 3<<20)
	usage := func() object { return f.call(t, "image-workspace", object{"action": "usage"}, 200) }
	view := usage()
	flash := child(view, "flash")
	if flash["temporary"] != float64(2<<20) || flash["workdirs"] != float64(3<<20) || flash["images"].(float64) < 5<<20 ||
		flash["limit"] != float64(flashCacheLimit) || flash["reserved"] != float64(0) ||
		flash["used"].(float64) != flash["images"].(float64)+5*(1<<20) ||
		flash["remaining"].(float64)+flash["used"].(float64) != float64(flashCacheLimit) ||
		flash["available"].(float64) > flash["remaining"].(float64) {
		t.Fatal(view)
	}
	if child(view, "disk")["available"] != true || child(view, "transfers")["used"] != float64(3) || child(view, "transfers")["count"] != float64(1) {
		t.Fatal(view)
	}
	if b, _ := json.Marshal(view); strings.Contains(string(b), s.config.Base) || strings.Contains(string(b), "sample.zip") || strings.Contains(string(b), fingerprint("new")) {
		t.Fatal("storage leaked a name, path or digest")
	}
	reclaim := child(view, "reclaim")
	if reclaim["unverified"] != float64(1) || reclaim["count"] != float64(1) || reclaim["bytes"].(float64) < 5<<20 || text(reclaim, "revision") == "" {
		t.Fatal(reclaim)
	}
	clear := object{"action": "clear-cache", "revision": reclaim["revision"]}
	f.call(t, "image-workspace", object{"action": "clear-cache"}, 400)
	f.call(t, "image-workspace", object{"action": "clear-cache", "revision": reclaim["revision"], "path": work}, 400)
	unlock, err := s.flashCache.imageLock(t.Context(), filepath.Base(dir))
	if err != nil {
		t.Fatal(err)
	}
	if held := child(usage(), "reclaim"); held["in_use"] != float64(1) || held["unverified"] != float64(1) {
		t.Fatal(held)
	}
	f.call(t, "image-workspace", clear, 409)
	unlock()
	_, _, release, err := s.reserveWorkspace(t.Context(), 1<<20, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	busy := usage()
	if child(busy, "reclaim")["status"] != "busy" || child(busy, "flash")["reserved"] != float64(1<<20) {
		t.Fatal(busy)
	}
	f.call(t, "image-workspace", clear, 409)
	release()
	extra := cachedExtraction(t, s, "recent", 1024)
	f.call(t, "image-workspace", clear, 409)
	for _, p := range []string{dir, extra} {
		if _, err := os.Stat(p); err != nil {
			t.Fatal(err)
		}
	}
	now := child(usage(), "reclaim")
	clear["revision"] = now["revision"]
	result := f.call(t, "image-workspace", clear, 200)
	if result["released_bytes"] != now["bytes"] || result["removed"] != float64(2) {
		t.Fatal(result)
	}
	f.call(t, "image-workspace", clear, 409)
	for _, p := range []string{edited, temp, work} {
		if _, err := os.Stat(p); err != nil {
			t.Fatal(err)
		}
	}
	if child(usage(), "reclaim")["count"] != float64(0) {
		t.Fatal("unexpected idle cache")
	}
	if row := child(f.call(t, "artifact?id="+text(file, "id"), nil, 200), "artifact"); row["state"] != "ready" {
		t.Fatal(row)
	}
}

func TestImageStorageFreshAndChanged(t *testing.T) {
	f := apiStation(t, false)
	view := f.call(t, "image-workspace", object{"action": "usage"}, 200)
	if child(view, "reclaim")["status"] != "empty" || child(view, "flash")["used"] != float64(0) {
		t.Fatal(view)
	}
	dir := nestedExtraction(t, f.s, "nested", 32)
	plan := f.s.idleImages(t.Context())
	if plan.status != "ready" {
		t.Fatal(plan)
	}
	path := filepath.Join(dir, "image-123", "bundle", "release", "disk.img")
	if err := os.Truncate(path, 24); err != nil {
		t.Fatal(err)
	}
	f.call(t, "image-workspace", object{"action": "clear-cache", "revision": plan.revision}, 409)
	if info, err := os.Stat(path); err != nil || info.Size() != 24 {
		t.Fatal("changed file not preserved", err)
	}
}

func TestImageStorageBudgetDiagnostics(t *testing.T) {
	const gib = 1 << 30
	for _, tt := range []struct {
		name, reason string
		p            flashSpace
		available    int64
	}{
		{"quota", "刷机缓存额度不足", flashSpace{images: 42 * gib, workdirs: 12 * gib, free: 100 * gib}, 10 * gib},
		{"disk", "磁盘可用空间不足", flashSpace{free: 9*gib + flashDiskMargin}, 9 * gib},
		{"reserved", "其他任务已预留", flashSpace{images: 42 * gib, reserved: 3 * gib, free: 100 * gib}, 19 * gib},
		{"full", "展开上限", flashSpace{free: 100 * gib}, flashCacheLimit},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if tt.p.available() != tt.available {
				t.Fatal(tt.p.available())
			}
			const input = 2 * gib
			total := min(tt.p.available(), input+imageExpansionLimit)
			failure := &stationflash.Failure{Code: "image-cache-quota", Message: "opaque driver message", DiagnosticID: "aabbccddeeff"}
			err := imageShortfall(input, imageAllowance{total: total, space: tt.p}, failure)
			for _, msg := range []string{hostedImageFailure(err), flashFailure(err)} {
				if !strings.Contains(msg, tt.reason) || !strings.Contains(msg, "aabbccddeeff") ||
					!strings.Contains(msg, "原包 2.00 GiB") || strings.Contains(msg, "opaque") {
					t.Errorf("unsafe or incomplete error: %q", msg)
				}
			}
		})
	}
}

func TestImageStorageRequiresStationOwner(t *testing.T) {
	s := apiStation(t, false).s
	for _, r := range []request{
		{actor: "web"}, {actor: "web", flashMaintainer: true},
		{actor: "web", owner: true, connection: "desk"}, {actor: "agent", owner: true},
		{actor: "shared-agent/0011223344556677", maintainerScope: "all", allFlash: true, flashMaintainer: true},
	} {
		for _, action := range []string{"usage", "clear-cache"} {
			r.ctx = context.Background()
			r.data = object{"action": action}
			if code, _, _ := s.imageWorkspace(r); code != 403 {
				t.Fatalf("scope allowed %s: %d", action, code)
			}
		}
	}
}

func TestControllerDirectoryGuidance(t *testing.T) {
	f := apiStation(t, false)
	for _, p := range []string{"~/Downloads", "relative/dir", "/tmp/../private"} {
		got := f.call(t, "image-workspace", object{"action": "directories", "directory": p}, 400)
		if !strings.Contains(text(got, "error"), "绝对路径") {
			t.Fatal(got)
		}
	}
	if runtime.GOOS == "linux" {
		for _, action := range []string{"directories", "import", "import-archive"} {
			got := f.call(t, "image-workspace", object{"action": action, "directory": "/home/" + randomID() + "/not-available"}, 400)
			if !strings.Contains(text(got, "error"), "上传镜像文件") || !strings.Contains(text(got, "error"), "家目录") {
				t.Fatal(got)
			}
		}
	}
	root := stationTestBase(t)
	symlink := filepath.Join(root, "link")
	if err := os.Symlink(root, symlink); err != nil {
		t.Fatal(err)
	}
	if got := f.call(t, "image-workspace", object{"action": "directories", "directory": symlink}, 400); !strings.Contains(text(got, "error"), "链接") {
		t.Fatal(got)
	}
	if got := f.call(t, "image-workspace", object{"action": "directories", "directory": filepath.Join(root, "missing")}, 400); !strings.Contains(text(got, "error"), "不存在") {
		t.Fatal(got)
	}
	f.call(t, "image-workspace", object{"action": "directories", "directory": root}, 200)
}

func TestControllerImportPermission(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission checks require an unprivileged user")
	}
	f := apiStation(t, false)
	base := stationTestBase(t)
	hidden := filepath.Join(base, "private")
	file := filepath.Join(base, "private.tar.gz")
	if err := os.Mkdir(hidden, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(hidden, 0700) })
	if err := os.WriteFile(file, []byte("private"), 0); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{hidden, file} {
		requestID := randomID()
		got := f.call(t, "image-workspace", object{"action": "import", "path": path, "request_id": requestID}, 202)
		job := f.waitJob(t, text(child(got, "task"), "id"))
		msg := text(job, "error")
		if job["state"] != "failed" || !strings.Contains(msg, "读取权限") || strings.Contains(msg, base) {
			t.Errorf("unexpected private path diagnostic: %q", msg)
		}
		status := f.call(t, "image-workspace", object{"action": "import-status", "path": path, "request_id": requestID}, 200)
		if child(status, "task")["id"] != job["id"] {
			t.Fatal("lost failed import")
		}
	}
}

// A preview can stage loaders and a write can leave NOR snapshots next to
// the extraction. Neither belongs to the prepared image's file manifest.
func TestImageStorageSeparateExtractionFromFlashFiles(t *testing.T) {
	for _, mode := range []string{"owner", "quota", "delete"} {
		t.Run(mode, func(t *testing.T) {
			f := apiStation(t, false)
			s := f.s
			ctx := t.Context()
			file := f.stageNamed(t, "archive.tar.gz", []byte("mixed"))
			dir := nestedExtraction(t, s, "mixed", 4096)
			digest := filepath.Base(dir)
			seal := filepath.Join(dir, "prepared-"+digest+".json")
			metadata := filepath.Join(dir, "image-metadata.json")
			st, err := os.Stat(seal)
			if err != nil {
				t.Fatal(err)
			}
			sparseCacheFile(t, metadata, 109)
			expected := st.Size() + 4096 + 2 + 109
			loaders := filepath.Join(dir, "ram-loaders", fingerprint("materials"), "k3")
			paths := []string{
				filepath.Join(dir, "nor-"+randomID()+"-"+randomID()+"-before.bin"),
				filepath.Join(dir, "nor-"+randomID()+"-"+randomID()+"-after.bin"),
				filepath.Join(loaders, "factory", "FSBL.bin"), filepath.Join(loaders, "u-boot.itb"),
				filepath.Join(dir, "unrelated.txt"),
			}
			for _, p := range paths {
				sparseCacheFile(t, p, 2048)
			}
			plan := s.idleImages(ctx)
			if plan.status != "ready" || plan.total != expected {
				t.Fatalf("mixed cache, got %s / %d, want %d", plan.status, plan.total, expected)
			}
			switch mode {
			case "owner":
				q := object{"action": "clear-cache", "revision": plan.revision}
				reply := f.call(t, "image-workspace", q, 200)
				if reply["released_bytes"] != float64(expected) {
					t.Fatal(reply)
				}
				f.call(t, "image-workspace", q, 409)
			case "quota":
				if !s.reclaimImageCache(ctx, 1) {
					t.Fatal("quota retry failed to recover space")
				}
			case "delete":
				result := f.call(t, "artifact-delete", object{"id": file["id"]}, 200)
				if child(result, "image_cache")["released_bytes"] != float64(expected) {
					t.Fatal(result)
				}
			}
			for _, p := range []string{seal, metadata, filepath.Join(dir, "image-123")} {
				if _, err := os.Lstat(p); !os.IsNotExist(err) {
					t.Fatalf("retained %q: %v", p, err)
				}
			}
			if s.reclaimImageCache(ctx, 1) {
				t.Fatal("auxiliary files became disposable")
			}
			view := child(f.call(t, "image-workspace", object{"action": "usage"}, 200), "reclaim")
			if view["unverified"] != float64(0) || view["count"] != float64(0) || view["status"] != "empty" {
				t.Fatal("auxiliary files are not unverified extractions", view)
			}
			if _, _, err := s.openPreparation(digest); err != nil {
				t.Fatal(err)
			}
			for _, p := range paths {
				if st, err := os.Lstat(p); err != nil || st.Size() != 2048 {
					t.Fatalf("lost %q: %v", p, err)
				}
			}
		})
	}
}

func TestImageStorageFailedReprepareKeepsPriorFiles(t *testing.T) {
	f := apiStation(t, false)
	file := f.stageNamed(t, "source.tar.gz", []byte("source"))
	dir := f.s.imageDir(text(file, "sha256"))
	loader := filepath.Join(dir, "ram-loaders", fingerprint("kit"), "k1", "u-boot.itb")
	previous := filepath.Join(dir, "image-unsealed", "valuable.bin")
	for _, p := range []string{previous, loader} {
		sparseCacheFile(t, p, 111)
	}
	f.s.config.Flash = func(_ context.Context, op string, q object, _ stationflash.EventSink) (object, error) {
		if op != "prepare-image" || text(q, "workspace") != dir {
			t.Error("unexpected operation", op)
			return nil, context.Canceled
		}
		if err := os.Mkdir(filepath.Join(dir, "image-partial"), 0700); err != nil {
			return nil, err
		}
		return nil, &stationflash.Failure{Code: "image-invalid", Message: "bad archive"}
	}
	task := child(f.call(t, "image-prepare", object{"id": file["id"], "request_id": randomID()}, 202), "task")
	if result := f.waitJob(t, text(task, "id")); result["state"] != "failed" {
		t.Fatal(result)
	}
	if _, err := os.Lstat(filepath.Join(dir, "image-partial")); !os.IsNotExist(err) {
		t.Fatal("failed attempt not removed", err)
	}
	for _, p := range []string{previous, loader} {
		if st, err := os.Stat(p); err != nil || st.Size() != 111 {
			t.Fatal("earlier file was removed", err)
		}
	}
}

func TestImageStorageStaleExtractionWithSiblings(t *testing.T) {
	f := apiStation(t, false)
	dir := cachedExtraction(t, f.s, "modified", 123)
	outside := filepath.Join(dir, "before.bin")
	sparseCacheFile(t, outside, 18)
	plan := f.s.idleImages(t.Context())
	if len(plan.images) != 1 {
		t.Fatal(plan)
	}
	p := filepath.Join(dir, "image-123", "untracked")
	if err := os.Symlink(outside, p); err != nil {
		t.Fatal(err)
	}
	f.call(t, "image-workspace", object{"action": "clear-cache", "revision": plan.revision}, 409)
	if f.s.reclaimImageCache(t.Context(), 1) {
		t.Fatal("removed an extraction containing a link")
	}
	if _, err := os.Lstat(p); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(outside); err != nil {
		t.Fatal(err)
	}
}

func TestImageStorageWithoutPreparation(t *testing.T) {
	f := apiStation(t, false)
	s := f.s
	sparseCacheFile(t, filepath.Join(s.imageDir(fingerprint("preview")), "ram-loaders", "k3", "u-boot.itb"), 50)
	if err := os.Mkdir(s.imageDir(fingerprint("empty")), 0700); err != nil {
		t.Fatal(err)
	}
	if view := s.idleImages(t.Context()); view.status != "empty" || view.total != 0 || view.unverified != 0 {
		t.Fatal(view)
	}
	dir := s.imageDir(fingerprint("invalid"))
	meta := filepath.Join(dir, "image-metadata.json")
	sparseCacheFile(t, meta, 12)
	sparseCacheFile(t, filepath.Join(dir, "image-unsealed", "boot.img"), 123)
	if view := s.idleImages(t.Context()); view.status != "protected" || view.total != 0 || view.unverified != 1 {
		t.Fatal(view)
	}
	if _, _, err := s.openPreparation(filepath.Base(dir)); err == nil {
		t.Fatal("overwrote unknown metadata")
	}
	if st, err := os.Stat(meta); err != nil || st.Size() != 12 {
		t.Fatal("lost unknown metadata", err)
	}
}
