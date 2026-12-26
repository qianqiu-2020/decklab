//go:build decklab_registry_slice

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationcore"
	"decklab/mcp-gateway/internal/stationweb"
)

func init() { stationDemoCommand = runStationDemo }

func runStationDemo(args []string) error {
	flags := flag.NewFlagSet("demo", flag.ContinueOnError)
	port := flags.Int("port", 8899, "loopback port (0 selects a free port)")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 || *port < 0 || *port > 65535 {
		return errors.New("invalid demo port")
	}
	exe, e := os.Executable()
	if e != nil {
		return e
	}
	root := filepath.Dir(exe)
	if runtime.GOOS == "windows" {
		root = filepath.Join(root, "_internal")
	}
	// An installed demo is a separate process. No station path, token,
	// executable override, model URL or password may reach the simulation.
	mcpEnabled := os.Getenv("DECKLAB_MCP_ENABLED") != "0"
	if e = clearDemoEnvironment(); e != nil {
		return e
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return serveDemo(ctx, root, *port, mcpEnabled, os.Stdout)
}

func serveDemo(parent context.Context, root string, port int, mcpEnabled bool, output io.Writer) (err error) {
	if st, e := os.Stat(filepath.Join(root, "index.html")); e != nil || !st.Mode().IsRegular() {
		return errors.New("missing demo web assets")
	}
	var catalogData catalog
	if mcpEnabled {
		catalogData, err = nativeCatalog(filepath.Join(root, "mcp-catalog.json"))
		if err != nil {
			return err
		}
	}
	listener, e := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if e != nil {
		return e
	}
	defer listener.Close()
	base, e := os.MkdirTemp("", "decklab-demo-")
	if e != nil {
		return e
	}
	defer func() { err = errors.Join(err, os.RemoveAll(base)) }()
	worker := filepath.Join(root, "terminal-worker", "decklab-terminal-worker")
	if runtime.GOOS == "windows" {
		worker += ".exe"
	}
	if _, e = os.Stat(worker); os.IsNotExist(e) {
		worker = ""
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	station, e := stationcore.OpenDemo(ctx, base, worker, "demo")
	if e != nil {
		return e
	}
	defer func() { err = errors.Join(err, station.Close()) }()
	grants, e := stationaccess.Open(ctx, filepath.Join(base, "agent-grants.sqlite3"))
	if e != nil {
		return e
	}
	defer grants.Close()
	backend, closeBackend := stationweb.DemoLink(ctx, station)
	defer closeBackend()
	cfg := stationweb.Config{Backend: backend, Store: grants, StaticRoot: root, Settings: stationcore.NewSettings(base, "web"), Version: "demo", Language: "auto", LocalPort: listener.Addr().(*net.TCPAddr).Port}
	web, e := nativeWeb(cfg, catalogData)
	if e != nil {
		return e
	}
	defer web.CloseAgent()
	server := &http.Server{Handler: http.HandlerFunc(web.ServeDemo), BaseContext: func(net.Listener) context.Context { return ctx }, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: time.Minute, MaxHeaderBytes: 65536}
	done := make(chan struct{})
	go func() { web.Reconcile(ctx); close(done) }()
	defer func() {
		cancel()
		deadline, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		if server.Shutdown(deadline) != nil {
			server.Close()
		}
		<-done
	}()
	go func() { <-ctx.Done(); listener.Close() }()
	fmt.Fprintf(output, "DeckLab DEMO: http://127.0.0.1:%d/ (simulated boards; temporary data)\n", cfg.LocalPort)
	if e = server.Serve(listener); ctx.Err() == nil {
		return e
	}
	return nil
}

// Do not inherit station documents or credentials in the simulated process.
func clearDemoEnvironment() error {
	for _, pair := range os.Environ() {
		key, _, _ := strings.Cut(pair, "=")
		name := strings.ToUpper(key)
		if strings.HasPrefix(name, "DECKLAB_") || strings.HasPrefix(name, "SERIALD_") {
			if e := os.Unsetenv(key); e != nil {
				return e
			}
		}
	}
	return nil
}
