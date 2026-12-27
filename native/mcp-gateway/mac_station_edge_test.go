//go:build decklab_registry_slice && (linux || darwin)

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationowner"
)

func TestMacEdgeGuard(t *testing.T) {
	opts := MacWorkerOptions{Root: t.TempDir(), Data: t.TempDir()}
	ready := func() error { t.Error("unverified component reached readiness"); return nil }
	if err := opts.runMacEdge(t.Context(), ready); !errors.Is(err, errMacWorker) {
		t.Fatal("accepted a different installation directory", err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	opts.Root = filepath.Dir(exe)
	owner, err := stationowner.AcquireFile(filepath.Join(opts.Data, ".mac-edge.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	// A dying worker still owns this node. The replacement must wait
	// rather than starting a second Edge, and must honour cancellation.
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Millisecond)
	defer cancel()
	if err = opts.runMacEdge(ctx, ready); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("ignored the previous owner's lock", err)
	}
}
