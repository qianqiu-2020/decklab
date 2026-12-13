//go:build decklab_registry_slice

package main

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"

	"decklab/mcp-gateway/internal/stationcore"
	"decklab/mcp-gateway/internal/stationupdate"
	"decklab/mcp-gateway/internal/stationweb"
	"decklab/mcp-gateway/internal/stationwindows"
)

type windowsInstallation struct{ stationwindows.Installation }

func (app windowsInstallation) collector() (stationcore.Options, error) {
	o := stationcore.Options{Base: app.Base, Version: app.Version,
		TerminalWorker:        filepath.Join(app.Internal, "terminal-worker", "decklab-terminal-worker.exe"),
		DesktopWorkerResolver: func() string { return stationupdate.DesktopWorker(app.Root, app.Version) },
		Loaders:               os.Getenv("DECKLAB_FLASH_LOADERS")}
	socket, flash := os.Getenv("DECKLAB_SOCKET"), os.Getenv("DECKLAB_FLASH_EXECUTOR")
	if flash == "" {
		bundled := filepath.Join(app.Internal, "decklab-flash.exe")
		if info, e := os.Lstat(bundled); e == nil && info.Mode().IsRegular() {
			flash = bundled
		}
	}
	if o.Loaders == "" {
		o.Loaders = filepath.Join(app.Internal, "flash-loaders", "manifest.json")
	}
	if e := configureCollector(&o, &socket, &flash); e != nil {
		return o, e
	}
	if o.Settings.Environment()["BACKEND_URL"] != "" {
		return o, errors.New("remote Web settings cannot open local COM ports")
	}
	return o, nil
}

// A local child takes its endpoint exclusively from the supervisor, never
// from saved BACKEND_BIND or command-line overrides. Only the explicit
// standalone backend role accepts a configured external address.
func (app windowsInstallation) backend(ctx context.Context, args []string, boot *stationwindows.Bootstrap, restart, ready func()) (err error) {
	o, e := app.collector()
	if e != nil {
		return e
	}
	var token, lease, address string
	var config *tls.Config
	if boot != nil {
		address = boot.Backend.Address()
		token = boot.Backend.Token
		lease = boot.Lease
		config, e = boot.Backend.TLS()
		if e != nil {
			return e
		}
	} else {
		env := o.Settings.Environment()
		options, e := stationwindows.Parse("backend", args, env, o.Settings.Saved)
		if e != nil {
			return e
		}
		address = net.JoinHostPort(options.Bind, strconv.Itoa(options.Port))
		o.Settings.OverrideDefaults(map[string]string{"BACKEND_BIND": options.Bind, "BACKEND_PORT": strconv.Itoa(options.Port)})
		token = env["BACKEND_TOKEN"]
		if _, e = stationweb.Remote("https://127.0.0.1", token, ""); e != nil {
			return errors.New("invalid backend token")
		}
		cert, e := tls.LoadX509KeyPair(env["BACKEND_CERT"], env["BACKEND_KEY"])
		if e != nil {
			return errors.New("invalid backend TLS certificate or key")
		}
		config = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	}
	listener, e := tls.Listen("tcp", address, config)
	if e != nil {
		return e
	}
	defer listener.Close()
	if boot == nil {
		o.Settings.OverrideDefaults(map[string]string{"BACKEND_PORT": strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)})
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	o.Settings.Restart = func() {
		if ctx.Err() == nil {
			restart()
			cancel()
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	s, e := stationcore.Open(ctx, o)
	if e != nil {
		return e
	}
	defer func() { err = errors.Join(err, s.Close()) }()
	defer context.AfterFunc(ctx, s.ReleaseWindows)()
	return s.ServeHTTPWith(ctx, listener, stationcore.WindowsBackend(s, token, lease), ready)
}

func windowsBackendLink(b stationwindows.Bootstrap) (*stationweb.Link, error) {
	roots, e := b.Backend.Roots()
	if e != nil {
		return nil, e
	}
	return stationweb.LocalHTTPS(b.Backend.Port, b.Backend.Token, roots)
}

func (app windowsInstallation) agentConfig(cfg *stationweb.Config, b stationwindows.Bootstrap) (stationweb.AgentOptions, error) {
	var o stationweb.AgentOptions
	env := cfg.Settings.Environment()
	if env["BACKEND_URL"] != "" {
		return o, errors.New("remote backend cannot join a local Windows station")
	}
	cfg.Version, cfg.PackageVersion = app.Version, app.Version
	link, e := windowsBackendLink(b)
	if e != nil {
		return o, e
	}
	cfg.Backend = link
	o.Base, o.Root = env["BASE"], app.Internal
	o.URL, o.Token = b.Agent.URL(), b.Agent.Token
	o.RootCAs, e = b.Agent.Roots()
	return o, e
}

func (app windowsInstallation) agent(ctx context.Context, b stationwindows.Bootstrap, ready func()) error {
	cfg, e := stationweb.ReadConfig(app.Base, app.Static, false)
	if e != nil {
		return e
	}
	o, e := app.agentConfig(&cfg, b)
	if e != nil {
		return e
	}
	o.TLS, e = b.Agent.TLS()
	if e != nil {
		return e
	}
	return stationweb.ServeAgent(ctx, o, cfg, ready)
}
