//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestMacCalloutUpdates(t *testing.T) {
	dir := t.TempDir()
	source := t.TempDir()
	p := virtualPort(t, source, "source")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if calloutUpdates(ctx, filepath.Join(dir, "missing")) != nil {
		t.Fatal("missing directory supplied a watcher")
	}
	updates := calloutUpdates(ctx, dir)
	if updates == nil {
		t.Fatal("no directory notifications")
	}
	for range 2 {
		if err := os.Symlink(p.port.Device, filepath.Join(dir, "slot")); err != nil {
			t.Fatal(err)
		}
		select {
		case _, ok := <-updates:
			if !ok {
				t.Fatal("watch ended before replug")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("no replug notification")
		}
		if err := os.Remove(filepath.Join(dir, "slot")); err != nil {
			t.Fatal(err)
		}
		select {
		case _, ok := <-updates:
			if !ok {
				t.Fatal("watch ended before removal")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("no removal notification")
		}
	}
	cancel()
	select {
	case _, open := <-updates:
		if open {
			t.Fatal("update survived cancellation")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancel left the directory watched")
	}
}
