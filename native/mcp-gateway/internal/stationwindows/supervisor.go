//go:build decklab_registry_slice

package stationwindows

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"decklab/mcp-gateway/internal/stationowner"
)

type Supervisor struct {
	Base     string
	Start    func(context.Context, string) (Child, error)
	Lease    func(context.Context) (io.Closer, error)
	Relocate func() bool
	Started  func(Ready)
	Tick     func(string) string
	Close    func()
}

func (r Ready) Origin() string {
	ip := net.ParseIP(r.Bind)
	if ip == nil || r.Port <= 0 || r.Port > 65535 {
		return ""
	}
	if ip.IsUnspecified() {
		if ip.To4() != nil {
			ip = net.IPv4(127, 0, 0, 1)
		} else {
			ip = net.IPv6loopback
		}
	}
	if !ip.IsLoopback() {
		return ""
	}
	return "http://" + net.JoinHostPort(ip.String(), strconv.Itoa(r.Port))
}

func (r Ready) BrowserURL(setup bool) string {
	origin := r.Origin()
	if origin == "" {
		return ""
	}
	if setup {
		return origin + "/setup"
	}
	return origin + "/"
}

func (b Bootstrap) Supervise(ctx context.Context, config Supervisor) (err error) {
	lock, e := stationowner.Acquire(filepath.Join(config.Base, ".station"))
	if e != nil {
		return e
	}
	defer lock.Close()
	if config.Start == nil {
		config.Start = b.Start
	}
	j, e := b.Begin(config.Base, os.Getpid())
	if e != nil {
		return e
	}
	var lease io.Closer
	var backend, agent, web Child
	if config.Lease == nil {
		config.Lease = func(ctx context.Context) (io.Closer, error) { return b.stopLease(ctx, agent) }
	}
	defer func() {
		if config.Close != nil {
			config.Close()
		}
		var stopped error
		for _, p := range []Child{web, agent, backend} {
			if p != nil {
				stopped = errors.Join(stopped, p.Close())
			}
		}
		if lease != nil {
			lease.Close()
		}
		state := "stopped"
		if stopped != nil {
			state = "stop-failed"
		}
		err = errors.Join(err, stopped, j.Publish(record{"state": state}))
	}()
	// Keep only a fixed role and timeout flag in the final receipt. Child
	// errors can contain local paths and belong in the launcher's console.
	start := func(role string) (Child, error) {
		child, err := config.Start(ctx, role)
		if err != nil && ctx.Err() == nil {
			j.current["startup_failed_role"] = role
			j.current["startup_timed_out"] = errors.Is(err, errStartupTimeout)
		}
		return child, err
	}
	if backend, e = start("backend"); e != nil {
		return e
	}
	if e = j.Publish(record{"backend_pid": backend.Ready().PID}); e != nil {
		return e
	}
	if agent, e = start("agent"); e != nil {
		return e
	}
	if e = j.Publish(record{"agent_pid": agent.Ready().PID}); e != nil {
		return e
	}
	if web, e = start("web"); e != nil {
		return e
	}
	publishWeb := func(fields record) error {
		if web == nil {
			fields["state"] = "web-exited"
			fields["web_pid"] = nil
		} else {
			r := web.Ready()
			maps := record{"state": "running", "web_pid": r.PID, "bind": r.Bind, "web_port": r.Port, "web_root": r.Root}
			for k, v := range maps {
				fields[k] = v
			}
		}
		return j.Publish(fields)
	}
	if e = publishWeb(record{"preferred_launch": "split"}); e != nil {
		return e
	}
	if config.Started != nil {
		config.Started(web.Ready())
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	var nextAgent, nextTick time.Time
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		if code, done := backend.Exit(); done {
			if code != Restart {
				return errors.New("station backend exited unexpectedly")
			}
			_ = backend.Close()
			backend = nil
			if config.Relocate != nil && config.Relocate() {
				return j.Publish(record{"state": "relocating"})
			}
			if e = j.Publish(record{"state": "backend-restarting"}); e != nil {
				return e
			}
			if backend, e = config.Start(ctx, "backend"); e != nil {
				return e
			}
			if e = publishWeb(record{"backend_pid": backend.Ready().PID}); e != nil {
				return e
			}
		}
		if id := j.Shutdown(); id != "" {
			lease, e = config.Lease(ctx)
			if e == nil && lease != nil {
				return j.Publish(record{"state": "stopping", "shutdown_id": id, "shutdown_result": "accepted", "shutdown_error": nil})
			}
			if e = j.Publish(record{"shutdown_id": id, "shutdown_result": "denied", "shutdown_error": shutdownDenied}); e != nil {
				return e
			}
			continue
		}
		if agent != nil {
			if _, done := agent.Exit(); done {
				_ = agent.Close()
				agent = nil
				if e = j.Publish(record{"agent_pid": nil}); e != nil {
					return e
				}
				nextAgent = time.Now().Add(time.Second)
			}
		} else if time.Now().After(nextAgent) {
			agent, e = config.Start(ctx, "agent")
			if e != nil {
				nextAgent = time.Now().Add(10 * time.Second)
			} else if e = j.Publish(record{"agent_pid": agent.Ready().PID}); e != nil {
				return e
			}
		}
		if web != nil {
			if code, done := web.Exit(); done {
				_ = web.Close()
				web = nil
				if code == Restart {
					web, _ = config.Start(ctx, "web")
				}
				if e = publishWeb(record{}); e != nil {
					return e
				}
			}
		}
		if config.Tick != nil && web != nil && time.Now().After(nextTick) {
			state := config.Tick(web.Ready().Origin())
			if j.current["titanx_state"] != state {
				if e = j.Publish(record{"titanx_state": state}); e != nil {
					return e
				}
			}
			nextTick = time.Now().Add(2 * time.Second)
		}
	}
}
