//go:build decklab_registry_slice && (linux || darwin)

package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"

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
func serveMacStation(parent context.Context, root, base string, webArgs []string, ready func(string)) error {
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
	env := cfg.Settings.Environment()
	agentSocket := filepath.Join(base, "agent.sock")
	// Darwin sockaddr_un has 104 bytes including the terminating NUL.
	// Validate both services before starting a collector or opening a UART.
	for _, socket := range []string{agentSocket, env["SOCKET"]} {
		if !filepath.IsAbs(socket) || len(socket) >= 104 {
			return errors.New("macOS requires absolute socket paths up to 103 bytes. Use a shorter --base or socket path")
		}
	}
	opts := stationweb.AgentOptions{Base: env["BASE"], Root: root, Socket: agentSocket}
	collectorArgs := []string{"--base", base, "--terminal-worker", terminal, "--version", cfg.Version, "--per-board-audit"}
	if flash := macFlashProgram(root); flash != "" {
		collectorArgs = append(collectorArgs, "--bundled-flash-executor", flash)
	}
	webArgs = append(webArgs, "--base", base, "--static", root, "--agent-socket", agentSocket, "--catalog", catalog)
	ctx, stop := context.WithCancel(parent)
	defer stop()
	var wg sync.WaitGroup
	failures := make(chan error, 2)
	start := func(role string, serve func(func()) error) bool {
		up := make(chan struct{})
		wg.Go(func() {
			defer stop()
			if e := serve(sync.OnceFunc(func() { close(up) })); e != nil {
				failures <- fmt.Errorf("%s: %w", role, e)
			}
		})
		select {
		case <-up:
			return ctx.Err() == nil
		case <-ctx.Done():
			return false
		}
	}
	if start("collector", func(up func()) error {
		return serveConfigured(func(restart func()) error { return serveCollector(ctx, collectorArgs, restart, up) })
	}) && start("agent", func(up func()) error {
		return stationweb.ServeAgent(ctx, opts, cfg, up)
	}) {
		err = serveConfigured(func(restart func()) error {
			return serveStationWebWith(ctx, webArgs, restart, nil, func(web stationweb.Config, bind string) error {
				if net.ParseIP(bind).IsUnspecified() {
					bind = "127.0.0.1"
				}
				ready("http://" + net.JoinHostPort(bind, strconv.Itoa(web.LocalPort)) + "/")
				return nil
			})
		})
		stop()
	}
	wg.Wait()
	close(failures)
	for failure := range failures {
		err = errors.Join(err, failure)
	}
	return err
}
