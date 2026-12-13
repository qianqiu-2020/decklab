//go:build decklab_registry_slice

package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"strconv"

	"decklab/mcp-gateway/internal/stationcore"
)

func init() {
	stationBackendCommand = func(args []string) error {
		return serveConfigured(func(restart func()) error { return serveCollector(args, restart, true) })
	}
}

type backendOptions struct {
	bind string
	port int
	demo bool
}

func (b *backendOptions) register(flags *flag.FlagSet) {
	flags.StringVar(&b.bind, "bind", "", "standalone backend listen address")
	flags.IntVar(&b.port, "port", -1, "standalone backend port")
	flags.BoolVar(&b.demo, "demo", false, "simulate boards in a temporary station")
}

func (b backendOptions) serve(ctx context.Context, o stationcore.Options) (err error) {
	env := o.Settings.Environment()
	cfg, e := backendTLS(env)
	if e != nil {
		return e
	}
	if b.bind == "" || o.Settings.Saved("BACKEND_BIND") {
		b.bind = env["BACKEND_BIND"]
	}
	if b.port == -1 || o.Settings.Saved("BACKEND_PORT") {
		b.port, e = strconv.Atoi(env["BACKEND_PORT"])
	}
	if e != nil || b.port < 0 || b.port > 65535 || b.bind == "" {
		return errors.New("invalid backend listen address")
	}
	// Reserve the endpoint first. A failed bind must never take hardware
	// ownership or consume a running collector's handoff.
	l, e := tls.Listen("tcp", net.JoinHostPort(b.bind, strconv.Itoa(b.port)), cfg)
	if e != nil {
		return e
	}
	defer l.Close()
	port := l.Addr().(*net.TCPAddr).Port
	o.Settings.OverrideDefaults(map[string]string{"BACKEND_BIND": b.bind, "BACKEND_PORT": strconv.Itoa(port)})
	var s *stationcore.Station
	if b.demo {
		base, e := os.MkdirTemp("", "decklab-backend-demo-")
		if e != nil {
			return e
		}
		defer os.RemoveAll(base)
		s, err = stationcore.OpenDemo(ctx, base, o.TerminalWorker, o.Version)
	} else {
		s, err = stationcore.Open(ctx, o)
	}
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, s.Close()) }()
	return s.ServeHTTPWith(ctx, l, stationcore.AuthenticatedBackend(s, env["BACKEND_TOKEN"], ""), func() {
		fmt.Fprintf(os.Stdout, "{\"ready\":true,\"role\":\"backend\",\"port\":%d}\n", port)
	})
}
