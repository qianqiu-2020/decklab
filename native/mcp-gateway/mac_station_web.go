//go:build decklab_registry_slice && (linux || darwin)

package main

import (
	"context"
	"net"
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

func serveMacStationWeb(parent context.Context, root, base string, cfg stationweb.Config, args []string, paths stationsettings.MacServicePaths, restartWorkers func(), ready func(string)) error {
	ctx, cancel := context.WithCancel(parent)
	worker := stationweb.NewMacTitanXWorker(root, base, cfg.Version, cfg.Backend)
	origins := make(chan string)
	done := make(chan struct{})
	if worker != nil {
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
	return serveConfigured(func(restart func()) error {
		configure := func(c *stationweb.Config) error {
			c.TitanXWorker = worker
			c.LocalAgent = cfg.LocalAgent
			c.Settings.MacPaths = &paths
			return nil
		}
		onRestart := func() {
			if cfg.LocalAgent.Restarting() {
				restartWorkers()
			} else {
				restart()
			}
		}
		return serveStationWebWith(ctx, args, onRestart, configure, func(web stationweb.Config, bind string) error {
			browser, personal := macWebOrigins(bind, web.LocalPort)
			if worker != nil {
				select {
				case origins <- personal:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			ready(browser)
			return nil
		})
	})
}
