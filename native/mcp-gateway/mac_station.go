//go:build decklab_registry_slice && (linux || darwin)

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"

	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/stationsettings"
	"decklab/mcp-gateway/internal/stationweb"
)

// A serial-only ZIP and a USB preview share the launcher. Keep the optional
// executor out of the search path. An incomplete extraction must not enable it.
func macFlashProgram(root string) string {
	dir := filepath.Join(root, "flash")
	loaders := filepath.Join(root, "flash-loaders")
	for _, path := range []string{dir, loaders} {
		if st, err := os.Lstat(path); err != nil || !st.IsDir() {
			return ""
		}
	}
	program := filepath.Join(dir, "decklab-flash")
	for _, name := range []string{program, filepath.Join(dir, "libusb-1.0.dylib"), filepath.Join(loaders, "manifest.json")} {
		st, err := os.Lstat(name)
		if err != nil || !st.Mode().IsRegular() || st.Size() == 0 || name == program && st.Mode().Perm()&0111 == 0 {
			return ""
		}
	}
	return program
}

// Run the three station services in the foreground for the current user.
// Keep the private Unix links and independent Web/collector restart loops.
// On an error or terminal close, wait for every service to release its locks.
func serveMacStation(parent context.Context, root, base string, webArgs []string, managed bool, ready func(string, string)) error {
	if !filepath.IsAbs(base) || !filepath.IsAbs(root) {
		return errors.New("absolute station data and installation paths required")
	}
	terminal := filepath.Join(root, "terminal-worker", "decklab-terminal-worker")
	catalog := filepath.Join(root, "mcp-catalog.json")
	for _, path := range []string{terminal, catalog, filepath.Join(root, "index.html")} {
		st, err := os.Stat(path)
		if err != nil || !st.Mode().IsRegular() {
			return fmt.Errorf("missing station component: %s", filepath.Base(path))
		}
		if path == terminal && st.Mode().Perm()&0111 == 0 {
			return errors.New("terminal worker is not executable. Extract the complete ZIP with Archive Utility")
		}
	}
	// BASE may have been saved but not applied. The directory that owns
	// the settings must be reserved before reading them or starting any
	// collector, even when the proposed directory is currently unused.
	station, err := stationowner.AcquireMac(base)
	if err != nil {
		return err
	}
	defer station.Close()
	paths := stationsettings.MacServicePaths{Base: base, Managed: managed}
	if err = paths.PrepareListener(); err != nil {
		return err
	}
	cfg, err := stationweb.ReadConfig(base, root)
	if err != nil {
		return err
	}
	if err = paths.Validate(cfg.Settings.Environment()); err != nil {
		return err
	}
	collectorArgs := []string{"--base", base, "--terminal-worker", terminal, "--version", cfg.Version, "--per-board-audit"}
	if flash := macFlashProgram(root); flash != "" {
		collectorArgs = append(collectorArgs, "--bundled-flash-executor", flash)
	}
	webArgs = append(webArgs, "--base", base, "--static", root, "--agent-socket", paths.AgentSocket(), "--catalog", catalog)
	var active macCollectors
	return withMacService(parent, "collector", func(ctx context.Context, up func()) error {
		return serveConfigured(func(restart func()) error {
			return serveCollector(ctx, collectorArgs, restart, func(data, socket string) {
				active.publish(ctx, data, socket)
				up()
			})
		})
	}, func(ctx context.Context) error {
		return serveMacWorkers(ctx, root, webArgs, paths, ready, active.current.Load)
	})
}

type macCollector struct {
	data, socket string
	ctx          context.Context
	cancel       context.CancelFunc
}

type macCollectors struct {
	current atomic.Pointer[macCollector]
}

// The collector restart loop is the only publisher. Replace the paths
// before cancelling their old users, including workers still starting
// or waiting to retry after a crash. Do not restart them for a same-path
// collector reload.
func (c *macCollectors) publish(ctx context.Context, data, socket string) {
	old := c.current.Load()
	if old != nil && old.data == data && old.socket == socket {
		return
	}
	work, cancel := context.WithCancel(ctx)
	c.current.Store(&macCollector{data, socket, work, cancel})
	if old != nil {
		old.cancel()
	}
}

// Failure of either service cancels its peer. Always wait for the listener
// and its lock to be released before another generation starts.
func withMacService(parent context.Context, role string, serve func(context.Context, func()) error, run func(context.Context) error) error {
	ctx, stop := context.WithCancel(parent)
	defer stop()
	up := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		defer stop()
		done <- serve(ctx, sync.OnceFunc(func() { close(up) }))
	}()
	var err error
	select {
	case <-up:
		if ctx.Err() == nil {
			err = run(ctx)
		}
	case <-ctx.Done():
	}
	stop()
	if e := <-done; e != nil {
		err = errors.Join(err, fmt.Errorf("%s: %w", role, e))
	}
	return err
}
