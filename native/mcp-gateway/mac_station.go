//go:build decklab_registry_slice && (linux || darwin)

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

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
func serveMacStation(parent context.Context, root, base string, webArgs []string, managed bool, ready func(string)) error {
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
	cfg, err := stationweb.ReadConfig(base, root)
	if err != nil {
		return err
	}
	paths := stationsettings.MacServicePaths{Base: base, Managed: managed}
	if err = paths.Validate(cfg.Settings.Environment()); err != nil {
		return err
	}
	collectorArgs := []string{"--base", base, "--terminal-worker", terminal, "--version", cfg.Version, "--per-board-audit"}
	if flash := macFlashProgram(root); flash != "" {
		collectorArgs = append(collectorArgs, "--bundled-flash-executor", flash)
	}
	webArgs = append(webArgs, "--base", base, "--static", root, "--agent-socket", paths.AgentSocket(), "--catalog", catalog)
	return withMacService(parent, "collector", func(ctx context.Context, up func()) error {
		return serveConfigured(func(restart func()) error { return serveCollector(ctx, collectorArgs, restart, up) })
	}, func(ctx context.Context) error {
		// The collector switches first. Keep the Agent and TitanX alive on
		// ordinary Web restarts, and replace both only after the collector
		// has acknowledged the new service paths.
		return serveConfigured(func(restartWorkers func()) error {
			env := cfg.Settings.Environment()
			stationweb.ConfigureUpdates(&cfg, root, env["BASE"])
			cfg.LocalAgent = new(stationweb.LocalAgent)
			opts := stationweb.AgentOptions{Base: env["BASE"], Root: root, Socket: paths.AgentSocket()}
			err := withMacService(ctx, "agent", func(work context.Context, up func()) error {
				return stationweb.ServeAgent(work, opts, cfg, up)
			}, func(work context.Context) error {
				return serveMacStationWeb(work, root, env["BASE"], cfg, webArgs, paths, restartWorkers, ready)
			})
			if err == nil && ctx.Err() == nil && cfg.LocalAgent.Restarting() {
				cfg, err = stationweb.ReadConfig(base, root)
				if err == nil {
					err = paths.Validate(cfg.Settings.Environment())
				}
			}
			return err
		})
	})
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
