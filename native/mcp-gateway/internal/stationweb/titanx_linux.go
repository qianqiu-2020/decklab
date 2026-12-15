//go:build decklab_registry_slice

package stationweb

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationsettings"
	"decklab/mcp-gateway/internal/stationtitanx"
)

func TitanXCommand(args []string) error {
	invalid := errors.New("invalid TitanX command or station environment")
	if len(args) == 3 && args[0] == "retain" {
		return stationtitanx.RetainLinux(args[1], args[2])
	}
	if len(args) == 2 && args[0] == "run" {
		worker := stationtitanx.LinuxWorker("/")
		if worker == "" {
			return errors.New("TitanX worker is missing")
		}
		return syscall.Exec(worker, []string{worker, args[1]}, os.Environ())
	}
	if len(args) != 1 || !one(args[0], "prepare", "wait-idle", "enroll") {
		return invalid
	}
	base := os.Getenv("DECKLAB_BASE")
	if base == "" {
		return invalid
	}
	settings := stationsettings.New(base, "web")
	env := settings.Environment()
	base = env["BASE"]
	if base == "" {
		return invalid
	}
	link, e := Unix(env["SOCKET"])
	if e != nil {
		return e
	}
	s := titanXStation(base, link)
	ctx := context.Background()
	var grants *stationaccess.Store
	var origin string
	if args[0] == "prepare" {
		host := env["BIND"]
		switch host {
		case "0.0.0.0", "127.0.0.1", "localhost":
			host = "127.0.0.1"
		case "::", "::1":
			host = "::1"
		default:
			return invalid
		}
		origin = "http://" + net.JoinHostPort(host, env["PORT"])
		grants, e = stationaccess.Open(ctx, filepath.Join(base, "agent-grants.sqlite3"))
		if e != nil {
			return errors.New("cannot open station grants")
		}
		defer grants.Close()
	}
	for {
		cfg, _, e := s.Read()
		if e == nil && cfg == nil && args[0] == "wait-idle" {
			// The owner disconnected the last profile. The .path unit
			// will stop the worker and its start condition now fails.
			e = os.Remove("/run/decklab-titanx-config/edge.yaml")
			if errors.Is(e, os.ErrNotExist) {
				return nil
			}
			return e
		}
		if e != nil || cfg == nil {
			return errors.New("cannot read TitanX configuration")
		}
		delay := 5 * time.Second
		switch args[0] {
		case "prepare":
			_, e = s.Prepare(ctx, cfg, origin, grants, "/run/decklab-titanx-config/edge.yaml")
			if !errors.Is(e, stationtitanx.ErrPending) {
				return e
			}
		case "wait-idle":
			if s.Idle(ctx, cfg) == nil {
				return nil
			}
		case "enroll":
			done, e := s.Enroll(ctx, cfg)
			if e != nil {
				delay = 30 * time.Second
			} else if done {
				return nil
			}
		}
		time.Sleep(delay)
	}
}
