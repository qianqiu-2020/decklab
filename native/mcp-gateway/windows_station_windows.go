//go:build decklab_registry_slice

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"decklab/mcp-gateway/internal/stationcli"
	"decklab/mcp-gateway/internal/stationcore"
	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/stationsettings"
	"decklab/mcp-gateway/internal/stationupdate"
	"decklab/mcp-gateway/internal/stationweb"
	"decklab/mcp-gateway/internal/stationwindows"
)

func init() { platformCommand = windowsStation }

func windowsStation(args []string, output io.Writer) (bool, error) {
	exe, e := os.Executable()
	if e != nil {
		return true, e
	}
	if len(args) > 0 && args[0] == "station-child" {
		return true, windowsChild(exe, args[1:], output)
	}
	if strings.EqualFold(filepath.Base(exe), "decklab-web.exe") {
		return true, errors.New("Web runtime requires a station supervisor")
	}
	command := ""
	if len(args) > 0 {
		switch args[0] {
		case "station", "web", "backend", "station-stop", "station-reload-web", "update", "update-web", "ctl", "--legacy-single-process":
			command, args = args[0], args[1:]
		default:
			name, _, _ := strings.Cut(args[0], "=")
			switch name {
			case "--no-browser", "--bind", "--port", "--help", "-h":
			default:
				return false, nil
			}
		}
	} else if strings.EqualFold(filepath.Base(exe), "decklab-mcp-gateway.exe") {
		return false, nil
	}
	p, e := stationwindows.Locate(exe)
	if e != nil {
		return true, e
	}
	if e = p.Apply(); e != nil {
		return true, e
	}
	app := windowsInstallation{p}
	ctx, done := stationwindows.Console()
	defer done()
	if command == "ctl" {
		code := stationcli.Run(ctx, args, os.Stdin, output, os.Stderr)
		if code != 0 {
			done()
			os.Exit(code)
		}
		return true, nil
	}
	if command == "station-reload-web" {
		return true, errors.New("use update-web to select a verified Web component")
	}
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") && command != "update" && command != "update-web" {
		fmt.Fprintln(output, "DeckLab [station|web|backend] [--bind IP] [--port PORT] [--no-browser]\nDeckLab station-stop | update-web | update | ctl | admin | demo")
		return true, nil
	}
	for {
		relocate, err := app.launch(ctx, command, args, output)
		if err != nil || !relocate || ctx.Err() != nil {
			return true, err
		}
	}
}

// Restart the whole service only after the old supervisor has closed every
// child and released its directory lock. A changed BASE also moves the grant
// database, publication receipts and TitanX worker to the new directory.
func (app windowsInstallation) launch(ctx context.Context, command string, args []string, output io.Writer) (bool, error) {
	settings := stationsettings.New(app.Base, "web")
	if settings.Err() != nil {
		return false, errors.New("unable to load station settings")
	}
	active := settings.Environment()
	base := active["BASE"]
	switch command {
	case "update", "update-web":
		return false, stationweb.RunUpdate(append([]string{command}, args...), app.Root, base, func(ctx context.Context) (map[string]any, error) { return stationwindows.Reload(ctx, base) })
	case "station-stop":
		if len(args) != 0 {
			return false, errors.New("station-stop takes no arguments")
		}
		return false, stationwindows.Stop(ctx, base)
	case "backend":
		return false, serveConfigured(func(restart func()) error {
			return app.backend(ctx, args, nil, restart, func() { fmt.Fprintln(output, "DeckLab backend ready") })
		})
	}
	marker := filepath.Join(base, ".windows-legacy-launch")
	if command == "" {
		if active["BACKEND_URL"] != "" {
			command = "web"
		} else if info, e := os.Lstat(marker); e == nil && info.Mode().IsRegular() {
			command = "--legacy-single-process"
		} else {
			command = "station"
		}
	}
	options, e := stationwindows.Parse(command, args, active, settings.Saved)
	if e != nil {
		return false, e
	}
	if active["AUTH_TOKEN"] == "" && !net.ParseIP(options.Bind).IsLoopback() {
		if settings.Saved("BIND") {
			return false, errors.New("initial setup requires a loopback listener")
		}
		options.Bind = "127.0.0.1"
	}
	started := func(r stationwindows.Ready) {
		fmt.Fprintln(output, "DeckLab Web listening on", net.JoinHostPort(r.Bind, strconv.Itoa(r.Port)))
		if !options.NoBrowser {
			stationwindows.OpenBrowser(r)
		}
	}
	switch command {
	case "web":
		return false, serveConfigured(func(restart func()) error {
			return app.web(ctx, options, nil, nil, restart, func(r stationwindows.Ready) error { started(r); return nil })
		})
	case "--legacy-single-process":
		var again atomic.Bool
		err := app.combined(ctx, options, base, marker, func() { again.Store(true) }, started)
		return again.Load(), err
	}
	b, e := options.Prepare()
	if e != nil {
		return false, e
	}
	b.Installation = app.Root
	link, e := windowsBackendLink(b)
	if e != nil {
		return false, e
	}
	identity, _ := stationupdate.Compatibility(app.Root, "windows")
	titan := stationweb.NewTitanXWorker(app.Root, base, app.Version, link)
	var relocate bool
	config := stationwindows.Supervisor{Base: base, Compatibility: identity, Tick: titan.Tick, Close: titan.Close,
		Relocate: func() bool {
			current := stationsettings.New(app.Base, "web")
			relocate = current.Err() == nil && !strings.EqualFold(filepath.Clean(current.Environment()["BASE"]), filepath.Clean(base))
			return relocate
		},
		Started: func(r stationwindows.Ready) { _ = os.Remove(marker); started(r) },
		CanReload: func() bool {
			current, e := stationupdate.Compatibility(app.Root, "windows")
			return e == nil && identity != nil && maps.Equal(current, identity)
		},
		Start: func(ctx context.Context, role string) (stationwindows.Child, error) {
			if role != "web" {
				return b.Start(ctx, role)
			}
			current := stationsettings.New(app.Base, "web")
			if current.Err() != nil {
				return nil, current.Err()
			}
			runtime, e := stationweb.SelectedWebRuntime(app.Root, current.Environment()["STATIC"], base, app.Version)
			if e != nil {
				return nil, e
			}
			return b.StartWeb(ctx, runtime)
		},
	}
	err := b.Supervise(ctx, config)
	return relocate, err
}

type stationRestart struct{}

func (stationRestart) Error() string         { return "station configuration restart" }
func (stationRestart) RegistryExitCode() int { return stationwindows.Restart }

func windowsChild(exe string, args []string, out io.Writer) error {
	invalid := errors.New("station child requires its supervisor")
	if len(args) != 1 {
		return invalid
	}
	role := args[0]
	pipe, e := os.Stdin.Stat()
	if e != nil || pipe.Mode()&os.ModeNamedPipe == 0 {
		return invalid
	}
	input := bufio.NewReaderSize(os.Stdin, 64<<10)
	b, e := stationwindows.ReadBootstrap(input, role)
	if e != nil {
		return e
	}
	selected := strings.EqualFold(filepath.Base(exe), "decklab-web.exe")
	if selected {
		if role != "web" || !filepath.IsAbs(b.Installation) {
			return invalid
		}
		exe = filepath.Join(b.Installation, "decklab.exe")
	}
	p, e := stationwindows.Locate(exe)
	if e != nil || !strings.EqualFold(p.Root, b.Installation) {
		return invalid
	}
	if e = p.Apply(); e != nil {
		return e
	}
	current := stationsettings.New(p.Base, "web")
	if current.Err() != nil || !b.ConfirmParent(current.Environment()["BASE"], os.Getppid()) {
		return invalid
	}
	app := windowsInstallation{p}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _, _ = input.ReadByte(); cancel() }()
	var restart atomic.Bool
	again := func() { restart.Store(true) }
	ready := func() {
		if json.NewEncoder(out).Encode(stationwindows.Ready{PID: os.Getpid()}) != nil {
			cancel()
		}
	}
	switch role {
	case "backend":
		e = app.backend(ctx, nil, &b, again, ready)
	case "agent":
		e = app.agent(ctx, b, ready)
	case "web":
		opts := stationwindows.Options{Bind: b.Bind, Port: b.Port, NoBrowser: true}
		e = app.web(ctx, opts, &b, nil, again, func(r stationwindows.Ready) error { return json.NewEncoder(out).Encode(r) })
	default:
		return invalid
	}
	if e == nil && restart.Load() && ctx.Err() == nil {
		return stationRestart{}
	}
	return e
}

func (app windowsInstallation) web(ctx context.Context, opts stationwindows.Options, b *stationwindows.Bootstrap, local *stationweb.Link, restart func(), ready func(stationwindows.Ready) error) error {
	args := []string{"--base", app.Base, "--static", app.Static, "--catalog", filepath.Join(app.Internal, "mcp-catalog.json"), "--bind", opts.Bind, "--port", strconv.Itoa(opts.Port)}
	if b == nil && local == nil {
		args = append(args, "--require-backend")
	}
	configure := func(cfg *stationweb.Config) error {
		env := cfg.Settings.Environment()
		cfg.Version, cfg.PackageVersion = app.Version, app.Version
		o := stationweb.AgentOptions{Base: env["BASE"], Root: app.Internal}
		if b != nil {
			var e error
			o, e = app.agentConfig(cfg, *b)
			if e != nil {
				return e
			}
		} else if local != nil {
			if env["BACKEND_URL"] != "" {
				return errors.New("local collector cannot use remote Web settings")
			}
			cfg.Backend = local
			cfg.Settings.Combined = true
		}
		if b != nil {
			stationweb.ConfigureUpdates(cfg, app.Root, env["BASE"])
			if e := cfg.Updates.EnsureWebRuntime(); e != nil {
				return e
			}
			exe, e := os.Executable()
			if e != nil || strings.EqualFold(filepath.Base(exe), "decklab-web.exe") != (cfg.Updates.WebRuntime() != nil) {
				return errors.New("Web runtime changed during startup")
			}
		} else {
			cfg.Updates = stationupdate.New(app.Root, env["BASE"], app.Version, nil)
			cfg.Updates.Language = cfg.Language
		}
		page, e := os.Stat(filepath.Join(cfg.StaticRoot, "index.html"))
		if e != nil || !page.Mode().IsRegular() || page.Size() == 0 || page.Size() > 2<<20 {
			return errors.New("invalid installed Web assets")
		}
		return stationweb.ConfigureAgent(cfg, o)
	}
	return serveStationWebWith(ctx, args, restart, configure, func(cfg stationweb.Config) error {
		err := ready(stationwindows.Ready{PID: os.Getpid(), Bind: cfg.Settings.Environment()["BIND"], Port: cfg.LocalPort,
			Root: cfg.StaticRoot, Component: cfg.Updates.WebComponent(), Runtime: cfg.Updates.WebRuntime()})
		if err == nil {
			cfg.Updates.FinishSetup()
		}
		return err
	})
}

func (app windowsInstallation) combined(parent context.Context, opts stationwindows.Options, base, marker string, restart func(), ready func(stationwindows.Ready)) (err error) {
	lock, e := stationowner.Acquire(filepath.Join(base, ".station"))
	if e != nil {
		return e
	}
	defer lock.Close()
	o, e := app.collector()
	if e != nil {
		return e
	}
	o.Settings.Combined = true
	o.Settings.Restart = restart
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	s, e := stationcore.Open(ctx, o)
	if e != nil {
		return e
	}
	defer func() { err = errors.Join(err, s.Close()) }()
	defer context.AfterFunc(ctx, s.ReleaseWindows)()
	link, listener := stationweb.InProcessCollector()
	defer listener.Close()
	result := make(chan error, 1)
	serving := make(chan struct{})
	go func() { result <- s.Serve(ctx, listener, func() { close(serving) }); cancel() }()
	select {
	case <-serving:
	case e = <-result:
		return e
	}
	titan := stationweb.NewTitanXWorker(app.Root, base, app.Version, link)
	done := make(chan struct{})
	var ticking bool
	err = app.web(ctx, opts, nil, link, restart, func(r stationwindows.Ready) error {
		if e := stationowner.ReplacePrivate(marker, []byte("1\n"), nil); e != nil {
			return e
		}
		ready(r)
		ticking = true
		go func() {
			defer close(done)
			defer titan.Close()
			tick := time.NewTicker(2 * time.Second)
			defer tick.Stop()
			for {
				titan.Tick(r.Origin())
				select {
				case <-ctx.Done():
					return
				case <-tick.C:
				}
			}
		}()
		return nil
	})
	cancel()
	if ticking {
		<-done
	}
	return errors.Join(err, <-result)
}
