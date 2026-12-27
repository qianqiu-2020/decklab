//go:build decklab_registry_slice && (linux || darwin)

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"decklab/mcp-gateway/internal/stationcore"
)

func init() { stationCollectorCommand = runStationCollector }

// Called only while holding the same exclusive station lock as the previous
// collector. Never unlink a live listener, a symlink, or another file that has
// replaced the socket since it was created.
func listenCollector(path string) (*net.UnixListener, func(), error) {
	if !filepath.IsAbs(path) {
		return nil, nil, errors.New("an absolute collector socket path is required")
	}
	if e := os.MkdirAll(filepath.Dir(path), 0770); e != nil {
		return nil, nil, e
	}
	remove := func(fi os.FileInfo) {
		if current, e := os.Lstat(path); e == nil && os.SameFile(fi, current) {
			_ = os.Remove(path)
		}
	}
	if old, e := os.Lstat(path); e == nil {
		if old.Mode()&os.ModeSocket == 0 {
			return nil, nil, errors.New("collector path is not a socket")
		}
		conn, err := net.DialTimeout("unix", path, time.Second)
		if err == nil {
			conn.Close()
			return nil, nil, errors.New("collector socket is already active")
		}
		if !errors.Is(err, syscall.ECONNREFUSED) && !errors.Is(err, os.ErrNotExist) {
			return nil, nil, err
		}
		remove(old)
	} else if !errors.Is(e, os.ErrNotExist) {
		return nil, nil, e
	}
	l, e := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if e != nil {
		return nil, nil, e
	}
	l.SetUnlinkOnClose(false)
	fi, e := os.Lstat(path)
	if e != nil || fi.Mode()&os.ModeSocket == 0 {
		l.Close()
		return nil, nil, errors.New("collector socket replaced")
	}
	cleanup := func() { l.Close(); remove(fi) }
	if e = os.Chmod(path, 0660); e != nil {
		cleanup()
		return nil, nil, e
	}
	return l, cleanup, nil
}

func runStationCollector(args []string) error {
	syscall.Umask(0007)
	return serveConfigured(func(restart func()) error {
		return serveCollector(context.Background(), args, restart, func(_, _ string) {
			fmt.Fprintln(os.Stdout, `{"ready":true,"role":"collector"}`)
		})
	})
}
func serveCollector(parent context.Context, args []string, restart func(), ready func(string, string)) (err error) {
	name := "station-collector"
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var o stationcore.Options
	overrides := make(map[string]string)
	flags.Func("flash-loaders", "RAM loader manifest", func(v string) error { overrides["FLASH_LOADERS"] = v; return nil })
	flags.Func("flash-executor", "absolute path to the flashing executor", func(v string) error { overrides["FLASH_EXECUTOR"] = v; return nil })
	flags.StringVar(&o.FlashProgram, "bundled-flash-executor", "", "flashing executor included with this installation")
	flags.StringVar(&o.Base, "base", os.Getenv("DECKLAB_BASE"), "station data directory")
	flags.StringVar(&o.Directory, "by-path", "", "serial port link directory")
	flags.StringVar(&o.TerminalWorker, "terminal-worker", "", "terminal worker executable")
	flags.StringVar(&o.Version, "version", "", "installed version")
	flags.BoolVar(&o.AuditPolicy.FreshDefault, "per-board-audit", false, "per-board audits on first install")
	socket := flags.String("socket", os.Getenv("DECKLAB_SOCKET"), "local Web service socket")
	if flags.Parse(args) != nil || flags.NArg() != 0 || !filepath.IsAbs(o.Base) {
		return errors.New("invalid " + name + " options")
	}
	if err = configureCollector(&o, socket, overrides); err != nil {
		return err
	}
	if *socket == "" {
		*socket = filepath.Join(o.Base, "decklab.sock")
	}
	dir := os.Getenv("RUNTIME_DIRECTORY")
	if runtime.GOOS == "darwin" {
		dir = o.Base
	}
	o.Checkpoint = collectorCheckpoint(dir)
	ctx, stop := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
	defer stop()
	o.Settings.Restart = func() {
		if ctx.Err() == nil {
			restart()
			stop()
		}
	}
	s, e := stationcore.Open(ctx, o)
	if e != nil {
		return e
	}
	defer func() { err = errors.Join(err, s.Close()) }()
	l, cleanup, e := listenCollector(*socket)
	if e != nil {
		return e
	}
	defer cleanup()
	return s.Serve(ctx, l, func() { ready(o.Base, *socket) })
}
