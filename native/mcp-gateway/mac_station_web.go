//go:build decklab_registry_slice && (linux || darwin)

package main

import (
	"context"
	"errors"
	"net"
	"net/rpc"
	"os"
	"strconv"
	"time"

	"decklab/mcp-gateway/internal/stationsettings"
	"decklab/mcp-gateway/internal/stationweb"
)

// TitanX may call only a local station listener. A deliberately non-loopback
// bind remains a valid browser destination but cannot receive a worker grant.
func macWebOrigins(bind string, port int) (browser, personal string) {
	ip := net.ParseIP(bind)
	if ip.IsUnspecified() {
		if ip.To4() != nil {
			ip = net.IPv4(127, 0, 0, 1)
		} else {
			ip = net.IPv6loopback
		}
	}
	origin := "http://" + net.JoinHostPort(ip.String(), strconv.Itoa(port))
	if ip.IsLoopback() {
		personal = origin
	}
	return origin + "/", personal
}

// An ordinary Web restart keeps the Agent and personal node alive. A
// confirmed change to the collector paths replaces all three links together.
func serveMacWorkers(ctx context.Context, root string, args []string, paths stationsettings.MacServicePaths, ready func(string, string), current func() *macCollector) error {
	for ctx.Err() == nil {
		active := current()
		cfg, err := stationweb.ReadMacConfig(paths.Base, root, active.data, active.socket, nil)
		if err != nil {
			return err
		}
		if err = paths.Validate(cfg.Settings.Environment()); err != nil {
			return err
		}
		opts := MacWorkerOptions{
			Parent: os.Getpid(), Root: root, Paths: paths, WebArgs: args,
			Data: active.data, Collector: active.socket, Version: cfg.Version,
			Language: cfg.Language, PackageVersion: cfg.PackageVersion,
		}
		stationweb.ConfigureUpdates(&cfg, root, opts.Data)
		work, cancel := context.WithCancel(ctx)
		// The current Web must be able to confirm the collector revision
		// and finish its HTTP receipt. A lost activation reply may prevent
		// that Web from exiting itself. Bound the grace period by the same
		// timeout used to confirm the collector.
		stop := context.AfterFunc(active.ctx, func() {
			select {
			case <-time.After(30 * time.Second):
				cancel()
			case <-work.Done():
			}
		})
		err = withMacService(work, "agent", func(work context.Context, up func()) error {
			agent := &macControl{role: "agent", ctx: work, paths: active.ctx, opts: opts, notify: func(MacListener) { up() }}
			return agent.supervise()
		}, func(work context.Context) error {
			return opts.superviseWeb(work, cfg, ready, active.ctx)
		})
		stop()
		cancel()
		if current() == active && !errors.Is(err, errMacPathsChanged) {
			return err
		}
	}
	return nil
}

func (opts MacWorkerOptions) superviseWeb(parent context.Context, cfg stationweb.Config, ready func(string, string), paths context.Context) error {
	ctx, cancel := context.WithCancel(parent)
	worker := stationweb.NewMacTitanXWorker(opts.Root, opts.Data, cfg.Version, cfg.Backend)
	origins := make(chan string)
	done := make(chan struct{})
	if worker != nil {
		worker.GuardEdge = func(parent context.Context, up func()) {
			guard := &macControl{role: "edge", ctx: parent, paths: paths, opts: opts, notify: func(MacListener) { up() }}
			_ = guard.run()
		}
		go func() {
			defer close(done)
			defer worker.Close()
			// A database can be unavailable at startup. Keep the same retry
			// behavior as the Windows supervisor, independent of Web restarts.
			tick := time.NewTicker(5 * time.Second)
			defer tick.Stop()
			var origin string
			for {
				select {
				case <-ctx.Done():
					return
				case origin = <-origins:
				case <-tick.C:
					if origin == "" {
						continue
					}
				}
				worker.Tick(origin)
			}
		}()
	}
	defer func() {
		cancel()
		if worker != nil {
			<-done
		}
	}()

	web := &macControl{role: "web", ctx: ctx, paths: paths, opts: opts, titan: worker, updates: cfg.Updates}
	web.notify = func(r MacListener) {
		var browser, personal string
		if r.Port == 0 {
			// Preserve the collector and Agent while withholding a stale
			// listener from service status and update readiness.
			if opts.Paths.Managed {
				ready("", "")
			}
		} else {
			browser, personal = macWebOrigins(r.Bind, r.Port)
		}
		if worker != nil {
			select {
			case origins <- personal:
			case <-ctx.Done():
				return
			}
		}
		if r.Port != 0 && ctx.Err() == nil {
			ready(browser, opts.Collector)
		}
	}
	return web.supervise()
}

func (opts MacWorkerOptions) serveWeb(ctx context.Context, client *rpc.Client, ready func(MacListener) error) error {
	local := stationweb.NewPeerAgent(opts.Paths.AgentSocket())
	err := serveConfigured(func(restart func()) error {
		configure := func(c *stationweb.Config) error {
			env := c.Settings.Environment()
			if err := opts.Paths.Validate(env); err != nil {
				return err
			}
			if env["BASE"] != opts.Data || env["SOCKET"] != opts.Collector {
				return errMacPathsChanged
			}
			c.LocalAgent = local
			c.Settings.MacPaths = &opts.Paths
			stationweb.ConfigureUpdates(c, opts.Root, opts.Data)
			if opts.Paths.Managed {
				c.Updates.MacSubmit = macSubmit(client)
			}
			c.TitanXWorker = stationweb.NewMacTitanXWorker(opts.Root, opts.Data, c.Version, c.Backend)
			if c.TitanXWorker != nil {
				c.TitanXWorker.SupervisorState = func(ctx context.Context) string {
					var state string
					call := client.Go("Station.State", true, &state, nil)
					select {
					case result := <-call.Done:
						if result.Error == nil {
							return state
						}
					case <-ctx.Done():
					}
					return "unavailable"
				}
			}
			return nil
		}
		return serveStationWebFrom(ctx, opts.WebArgs, func() {
			if !local.Restarting() {
				restart()
			}
		}, configure, func(web stationweb.Config, bind string) error {
			return ready(MacListener{Bind: bind, Port: web.LocalPort, Settings: web.Settings.MacListenerSettings()})
		}, func(base, static string) (stationweb.Config, error) {
			previous := opts.Previous
			opts.Previous = nil // A later explicit Apply must use the new settings.
			return stationweb.ReadMacConfig(base, static, opts.Data, opts.Collector, previous)
		})
	})
	if err == nil && ctx.Err() == nil && local.Restarting() {
		return errMacPathsChanged
	}
	return err
}
