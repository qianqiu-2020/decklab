//go:build decklab_registry_slice

package main

import (
	"context"
	"crypto/tls"
	"errors"
	"os"
	"path/filepath"

	"decklab/mcp-gateway/internal/stationcore"
	"decklab/mcp-gateway/internal/stationupdate"
	"decklab/mcp-gateway/internal/stationweb"
	"decklab/mcp-gateway/internal/stationwindows"
)

type windowsInstallation struct{ stationwindows.Installation }

func (app windowsInstallation) collector() (stationcore.Options, error) {
	o := stationcore.Options{Base: app.Base, Version: app.Version,
		BundleRoot:            app.Internal,
		TerminalWorker:        filepath.Join(app.Internal, "terminal-worker", "decklab-terminal-worker.exe"),
		DesktopWorkerResolver: func() string { return stationupdate.DesktopWorker(app.Root, app.Version) },
		Loaders:               filepath.Join(app.Internal, "flash-loaders", "manifest.json")}
	o.AuditPolicy.FreshDefault = app.PerBoardAudit()
	socket := os.Getenv("DECKLAB_SOCKET")
	bundled := filepath.Join(app.Internal, "decklab-flash.exe")
	if info, e := os.Lstat(bundled); e == nil && info.Mode().IsRegular() {
		o.FlashProgram = bundled
	}
	if e := configureCollector(&o, &socket, nil); e != nil {
		return o, e
	}
	return o, nil
}

// Only the supervisor supplies the loopback address and temporary credentials.
func (app windowsInstallation) backend(ctx context.Context, boot stationwindows.Bootstrap, restart, ready func()) (err error) {
	o, e := app.collector()
	if e != nil {
		return e
	}
	config, e := boot.Backend.TLS()
	if e != nil {
		return e
	}
	listener, e := tls.Listen("tcp", boot.Backend.Address(), config)
	if e != nil {
		return e
	}
	defer listener.Close()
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
	return s.ServeHTTPWith(ctx, listener, stationcore.AuthenticatedBackend(s, boot.Backend.Token, boot.Lease), ready)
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
	cfg, e := stationweb.ReadConfig(app.Base, app.Static)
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
