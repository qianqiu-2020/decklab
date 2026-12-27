//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"decklab/mcp-gateway/internal/stationimage"
)

func TestImageDirectoryLock(t *testing.T) {
	base := stationTestBase(t)
	dir := filepath.Join(base, "Image-Café")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	original, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		var cache flashCache
		lock, err := cache.imageDirectoryLock(t.Context(), dir)
		if err != nil {
			t.Fatal(err)
		}
		defer lock()
		check := func(path string, busy bool) {
			t.Helper()
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			release, err := cache.imageDirectoryLock(ctx, path)
			if release != nil {
				release()
			}
			if busy && !errors.Is(err, context.DeadlineExceeded) || !busy && err != nil {
				t.Fatalf("directory %q, want busy=%t: %v", path, busy, err)
			}
		}
		for _, name := range []string{"image-café", "Image-Cafe\u0301", "other"} {
			path := filepath.Join(base, name)
			if err := os.Mkdir(path, 0700); err != nil && !os.IsExist(err) {
				t.Fatal(err)
			}
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			check(path, os.SameFile(original, info))
		}
		// A waiter on the old path must not inherit a replacement directory.
		waited := make(chan error, 1)
		go func() {
			release, err := cache.imageDirectoryLock(t.Context(), dir)
			if release != nil {
				release()
			}
			waited <- err
		}()
		synctest.Wait()
		moved := filepath.Join(base, "moved")
		if err := os.Rename(dir, moved); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		check(moved, true)
		check(dir, true)
		lock()
		if err := <-waited; !errors.Is(err, stationimage.ErrChanged) {
			t.Fatalf("directory replaced while waiting: %v", err)
		}
		check(moved, false)
		check(dir, false)
		if len(cache.images) != 0 {
			t.Fatal("leaked workspace lock")
		}
	})
}
