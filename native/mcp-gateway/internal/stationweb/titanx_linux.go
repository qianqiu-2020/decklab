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
	"decklab/mcp-gateway/internal/stationcases"
	"decklab/mcp-gateway/internal/stationsettings"
	"decklab/mcp-gateway/internal/stationtitanx"
)

const titanXConfig = "/run/decklab-titanx-config/edge.yaml"

func removeTitanXConfig(path string) error {
	if err := os.Remove(path); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func TitanXCommand(args []string) error {
	invalid := errors.New("invalid TitanX command or station environment")
	if len(args) == 3 && args[0] == "retain" {
		return stationtitanx.RetainLinux(args[1], args[2])
	}
	if len(args) == 2 && args[0] == "run" {
		worker := stationtitanx.LinuxWorker("/")
		if worker == "" || !stationtitanx.SupportsPersonal(worker) || !stationtitanx.PersonalConfig(args[1]) {
			return errors.New("TitanX personal worker is missing or incompatible")
		}
		return syscall.Exec(worker, []string{worker, args[1]}, os.Environ())
	}
	if len(args) != 1 || !one(args[0], "prepare", "wait-idle") {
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
	// The base stored in station settings takes precedence over the unit
	// environment. An unconfigured installation needs no grant database.
	_, profileErr := os.Lstat(stationcases.Paths(base).PersonalPath())
	if errors.Is(profileErr, os.ErrNotExist) {
		if _, err := os.Lstat(filepath.Join(base, "titanx-worker.json")); errors.Is(err, os.ErrNotExist) {
			return removeTitanXConfig(titanXConfig)
		}
	} else if profileErr != nil {
		return errors.New("cannot check TitanX configuration")
	}
	link, e := Unix(env["SOCKET"])
	if e != nil {
		return e
	}
	s := titanXStation(base, link)
	ctx := context.Background()
	var origin string
	if args[0] == "prepare" && profileErr == nil {
		origin = titanXLoopback(env["BIND"], env["PORT"])
	}
	grants, e := stationaccess.Open(ctx, filepath.Join(base, "agent-grants.sqlite3"))
	if e != nil {
		return errors.New("cannot open station grants")
	}
	defer grants.Close()
	return applyTitanX(ctx, s, grants, args[0], origin, titanXConfig, stationtitanx.LinuxWorker("/"))
}

func titanXLoopback(host, port string) string {
	switch host {
	case "0.0.0.0", "127.0.0.1", "localhost":
		host = "127.0.0.1"
	case "::", "::1":
		host = "::1"
	default:
		return ""
	}
	return "http://" + net.JoinHostPort(host, port)
}

func applyTitanX(ctx context.Context, s stationtitanx.Station, grants *stationaccess.Store, action, origin, config, worker string) error {
	// Never apply a surviving lab configuration, even if its worker is
	// still installed. Only the original idle board grants may be retired.
	for ctx.Err() == nil {
		err := s.RetireLab(ctx, grants)
		switch {
		case errors.Is(err, stationtitanx.ErrWorkerBusy):
			// Recheck the exact original assignments on the next poll.
		case err != nil:
			return err
		default:
			cfg, err := s.Read()
			if err != nil {
				return errors.New("cannot read TitanX configuration")
			}
			if cfg == nil {
				// On disconnect or upgrade without a personal profile, no
				// previously prepared worker credential may remain usable.
				return removeTitanXConfig(config)
			}
			if action == "prepare" {
				// Retirement uses the local collector and grant store. Only
				// launching a new personal worker requires loopback HTTP.
				if origin == "" {
					return errors.Join(errors.New("TitanX personal worker requires a loopback listener"), removeTitanXConfig(config))
				}
				if worker == "" || !stationtitanx.SupportsPersonal(worker) {
					return errors.Join(errors.New("TitanX personal worker is missing or incompatible"), removeTitanXConfig(config))
				}
				_, err = s.Prepare(ctx, cfg, origin, grants, config)
				return err
			}
			if s.Idle(ctx, cfg) == nil {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}
	return ctx.Err()
}
