//go:build decklab_registry_slice

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"decklab/mcp-gateway/internal/stationcli"
	"decklab/mcp-gateway/internal/stationcore"
	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/stationsettings"
	"decklab/mcp-gateway/internal/stationtray"
	"decklab/mcp-gateway/internal/stationweb"
	"decklab/mcp-gateway/internal/stationwindows"
)

func init() { platformCommand = windowsStation }

func windowsStation(args []string, output io.Writer) (bool, error) {
	exe, e := os.Executable()
	if e != nil {
		return true, e
	}
	if strings.EqualFold(filepath.Base(exe), "decklab-web.exe") {
		return true, errors.New("start the station from decklab.exe")
	}
	if len(args) > 0 && args[0] == "station-child" {
		return true, windowsChild(exe, args[1:], output)
	}
	command := ""
	if len(args) > 0 {
		switch args[0] {
		case "station", "station-stop", "update", "ctl", "--legacy-single-process":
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
	if command == "" && len(args) == 0 && strings.EqualFold(filepath.Base(exe), "decklab.exe") {
		if handled, err := stationtray.ExplorerLaunch(exe); handled {
			return true, err
		}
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
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") && command != "update" {
		fmt.Fprintln(output, "DeckLab [station] [--bind IP] [--port PORT] [--no-browser]\nDeckLab station-stop | update | ctl | admin | demo")
		return true, nil
	}
	var tray *stationtray.Tray
	quiet := slices.Contains(args, "--no-browser")
	if command == "station" && len(args) > 0 && args[0] == "--tray" {
		args = args[1:]
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		defer cancel()
		tray, e = stationtray.Open(app.Root, app.Base, app.Version, quiet, cancel)
		if e != nil || tray == nil {
			if e != nil && !quiet {
				stationtray.Alert("无法创建 DeckLab 托盘。请检查当前 Windows 桌面会话。")
			}
			return true, e
		}
		defer tray.Close()
	}
	for {
		relocate, err := app.launch(ctx, command, args, output, tray)
		if err != nil || !relocate || ctx.Err() != nil {
			if tray != nil && err != nil && !quiet && ctx.Err() == nil {
				stationtray.Alert("DeckLab 已退出。请检查工位是否已经启动、监听端口和数据目录。\n\n可在安装目录中运行 Start-decklab-LAN.cmd 查看详细信息。")
			}
			return true, err
		}
		if tray != nil {
			tray.Ready(nil)
		}
		// Moving the data directory restarts the supervisor, not the UI.
		if !slices.Contains(args, "--no-browser") {
			args = append(args, "--no-browser")
		}
	}
}

// Restart the whole service only after the old supervisor has closed every
// child and released its directory lock. A changed BASE also moves the grant
// database, publication receipts and TitanX worker to the new directory.
func (app windowsInstallation) launch(ctx context.Context, command string, args []string, output io.Writer, tray *stationtray.Tray) (bool, error) {
	settings := stationsettings.New(app.Base, "web")
	if settings.Err() != nil {
		return false, errors.New("unable to load station settings. Check web-settings.json and its referenced files in the station data directory")
	}
	active := settings.Environment()
	base := active["BASE"]
	switch command {
	case "update":
		return false, stationweb.RunUpdate(append([]string{command}, args...), app.Root, base)
	case "station-stop":
		if len(args) != 0 {
			return false, errors.New("station-stop takes no arguments")
		}
		if !filepath.IsAbs(base) {
			return false, errors.New("invalid station data directory")
		}
		return false, stationwindows.Stop(ctx, base)
	}
	marker := filepath.Join(base, ".windows-legacy-launch")
	if command == "" {
		if info, e := os.Lstat(marker); e == nil && info.Mode().IsRegular() {
			command = "--legacy-single-process"
		} else {
			command = "station"
		}
	}
	options, e := stationwindows.Parse(command, args, active, settings.Saved)
	if e != nil {
		return false, e
	}
	started := func(r stationwindows.Ready) {
		fmt.Fprintln(output, "DeckLab Web listening on", net.JoinHostPort(r.Bind, strconv.Itoa(r.Port)))
		setup := active["AUTH_TOKEN"] == ""
		if target := r.BrowserURL(setup); target != "" {
			if setup {
				fmt.Fprintln(output, "Open", target, "on this computer to set the administrator password. Configured HTTPS starts after setup.")
			} else {
				fmt.Fprintln(output, "Open", target, "on this computer to sign in.")
			}
		}
		if !options.NoBrowser {
			stationwindows.OpenBrowser(r, setup)
		}
	}
	switch command {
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
	titan := stationweb.NewTitanXWorker(app.Root, base, app.Version, link)
	var relocate bool
	config := stationwindows.Supervisor{Base: base, Tick: titan.Tick, Close: titan.Close,
		Relocate: func() bool {
			current := stationsettings.New(app.Base, "web")
			relocate = current.Err() == nil && !strings.EqualFold(filepath.Clean(current.Environment()["BASE"]), filepath.Clean(base))
			return relocate
		},
		Started: func(r stationwindows.Ready) {
			_ = os.Remove(marker)
			if tray != nil {
				tray.Ready(&stationtray.Station{
					Base: base,
					Status: func() (string, string) {
						state, current := b.Status(base)
						// Open the stable root. The live Web worker redirects
						// to setup or login without reading credentials here.
						return state, current.BrowserURL(false)
					},
					Stop: func() error { return b.Stop(ctx, base) },
				})
				if len(args) >= 2 && args[0] == "--bind" && args[1] == "0.0.0.0" {
					if err := stationtray.WatchFirewall(app.Root, r.Port); err != nil {
						fmt.Fprintln(output, "Could not start the optional DeckLab firewall watcher")
					}
				}
			}
			started(r)
		},
		Start: b.Start,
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
		e = app.backend(ctx, b, again, ready)
	case "agent":
		e = app.agent(ctx, b, ready)
	case "web":
		opts := stationwindows.Options{Bind: b.Bind, SetupBind: b.SetupBind, Port: b.Port, NoBrowser: true}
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
	if opts.SetupBind != "" {
		opts.Bind = opts.SetupBind
	}
	args := []string{"--base", app.Base, "--static", app.Static, "--catalog", filepath.Join(app.Internal, "mcp-catalog.json"), "--bind", opts.Bind, "--port", strconv.Itoa(opts.Port)}
	if b == nil && local == nil {
		return errors.New("local collector required")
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
			cfg.Backend = local
			cfg.Settings.Combined = true
		}
		stationweb.ConfigureUpdates(cfg, app.Root, env["BASE"])
		page, e := os.Stat(filepath.Join(cfg.StaticRoot, "index.html"))
		if e != nil || !page.Mode().IsRegular() || page.Size() == 0 || page.Size() > 2<<20 {
			return errors.New("invalid installed Web assets")
		}
		return stationweb.ConfigureAgent(cfg, o)
	}
	return serveStationWebWith(ctx, args, restart, configure, func(cfg stationweb.Config, bind string) error {
		err := ready(stationwindows.Ready{PID: os.Getpid(), Bind: bind, Port: cfg.LocalPort,
			Root: cfg.StaticRoot})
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
