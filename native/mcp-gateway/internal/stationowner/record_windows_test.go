//go:build decklab_registry_slice

package stationowner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestReplaceRecordWithReader(t *testing.T) {
	for _, mode := range []string{"released", "superseded", "cancelled"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "run.json")
			if err := os.WriteFile(path, []byte("previous"), 0600); err != nil {
				t.Fatal(err)
			}
			reader, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer reader.Close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			checks := 0
			data := []byte("completed")
			err = ReplaceRecord(ctx, path, data, func() bool {
				checks++
				if err := reader.Close(); err != nil {
					t.Fatal(err)
				}
				// A retry must publish the already staged bytes.
				copy(data, "modified!")
				if mode == "cancelled" {
					cancel()
				}
				return mode != "superseded"
			})
			if checks != 1 {
				t.Fatalf("expected one recheck after the blocked rename, got %d", checks)
			}
			want := "previous"
			switch mode {
			case "released":
				if err != nil {
					t.Fatal(err)
				}
				want = "completed"
			case "superseded":
				if !RecordBusy(path, err) {
					t.Fatal("lost the original publication failure", err)
				}
			case "cancelled":
				if !errors.Is(err, context.Canceled) {
					t.Fatal("lost cancellation", err)
				}
			}
			if b, e := os.ReadFile(path); e != nil || string(b) != want {
				t.Fatalf("published %q, want %q: %v", b, want, e)
			}
			if files, e := os.ReadDir(dir); e != nil || len(files) != 1 {
				t.Fatal("unexpected temporary file", e)
			}
		})
	}
}
