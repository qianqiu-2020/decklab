//go:build decklab_registry_slice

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
	"syscall"
	"time"

	"decklab/mcp-gateway/internal/stationcore"
	"decklab/mcp-gateway/internal/stationflash"
)

func init() { stationCollectorCommand = runStationCollector }

// Called only while holding the same exclusive station lock as the previous
// collector. Never unlink a live listener, a symlink, or another file that has
// replaced the socket since it was created.
func listenCollector(path string) (*net.UnixListener, func(), error) {
	if !filepath.IsAbs(path) {
		return nil, nil, errors.New("an absolute collector socket path is required")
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
	return serveConfigured(func(restart func()) error { return serveCollector(args, restart) })
}
func serveCollector(args []string, restart func()) (err error) {
	flags := flag.NewFlagSet("station-collector", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var o stationcore.Options
	flags.StringVar(&o.Loaders, "flash-loaders", os.Getenv("DECKLAB_FLASH_LOADERS"), "installed RAM loader manifest")
	flash := flags.String("flash-executor", os.Getenv("DECKLAB_FLASH_EXECUTOR"), "absolute path to the bundled flashing executor")
	flags.StringVar(&o.Base, "base", os.Getenv("DECKLAB_BASE"), "station data directory")
	flags.StringVar(&o.Directory, "by-path", "", "serial port link directory")
	flags.StringVar(&o.TerminalWorker, "terminal-worker", "", "terminal worker executable")
	flags.StringVar(&o.Version, "version", "", "installed version")
	flags.BoolVar(&o.AuditPolicy.FreshDefault, "per-board-audit", false, "per-board audits on first install")
	socket := flags.String("socket", os.Getenv("DECKLAB_SOCKET"), "local Web service socket")
	if flags.Parse(args) != nil || flags.NArg() != 0 || !filepath.IsAbs(o.Base) {
		return errors.New("invalid station-collector options")
	}
	o.Settings = stationcore.NewSettings(o.Base, "backend")
	defaults := map[string]string{"BY_PATH": o.Directory, "SOCKET": *socket, "FLASH_EXECUTOR": *flash, "FLASH_LOADERS": o.Loaders}
	for k, v := range defaults {
		if v == "" {
			delete(defaults, k)
		}
	}
	o.Settings.OverrideDefaults(defaults)
	if err = o.LoadSettings(); err != nil {
		return err
	}
	env := o.Settings.Environment()
	if o.Settings.Saved("SOCKET") {
		*socket = env["SOCKET"]
	}
	if o.Settings.Saved("FLASH_EXECUTOR") {
		*flash = env["FLASH_EXECUTOR"]
	}
	if o.Settings.Saved("FLASH_LOADERS") {
		o.Loaders = env["FLASH_LOADERS"]
	}
	if *flash != "" {
		if !filepath.IsAbs(*flash) {
			return errors.New("invalid flash executor path")
		}
		if o.Loaders == "" {
			root := os.Getenv("DECKLAB_STATIC")
			if root == "" {
				root = "/usr/lib/decklab"
			}
			o.Loaders = filepath.Join(root, "flash-loaders", "manifest.json")
		}
		o.FlashProgram = *flash
		o.Flash = stationflash.Executor(*flash, filepath.Join(o.Base, "flashing"))
		o.FlashFlags = stationflash.Features(*flash)
	}
	if *socket == "" {
		*socket = filepath.Join(o.Base, "decklab.sock")
	}
	// No listeners or workers have been started yet.
	syscall.Umask(0007)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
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
	return s.Serve(ctx, l, func() { fmt.Fprintln(os.Stdout, `{"ready":true,"role":"collector"}`) })
}
