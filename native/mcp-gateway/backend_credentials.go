//go:build decklab_registry_slice

package main

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"os"
	"strings"

	"decklab/mcp-gateway/internal/stationcore"
	"decklab/mcp-gateway/internal/stationweb"
)

// Both standalone backends authenticate the Web service identically. The
// local Windows supervisor supplies its own short-lived credentials.
func backendTLS(env map[string]string) (*tls.Config, error) {
	if env["BACKEND_URL"] != "" {
		return nil, errors.New("a backend cannot forward to another backend")
	}
	if _, err := stationweb.Remote("https://127.0.0.1", env["BACKEND_TOKEN"], ""); err != nil {
		return nil, errors.New("invalid backend token")
	}
	cert, err := tls.LoadX509KeyPair(env["BACKEND_CERT"], env["BACKEND_KEY"])
	if err != nil {
		return nil, errors.New("invalid backend TLS certificate or key")
	}
	return &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}, nil
}

// Both demo commands own their entire process. Once the listener and token
// are ready, avoid implicit fallbacks to station documents in environment
// lookups and prevent the terminal child from inheriting credentials.
func clearDemoEnvironment() error {
	for _, pair := range os.Environ() {
		key, _, _ := strings.Cut(pair, "=")
		name := strings.ToUpper(key)
		if strings.HasPrefix(name, "DECKLAB_") || strings.HasPrefix(name, "SERIALD_") {
			if e := os.Unsetenv(key); e != nil {
				return e
			}
		}
	}
	return nil
}

// The listener and token are the only transport details shared with the
// installed backend. The simulated station never inherits its registry,
// hardware configuration, credential documents or external executors.
func serveBackendDemo(ctx context.Context, l net.Listener, worker, version, token string, ready func()) (err error) {
	if e := clearDemoEnvironment(); e != nil {
		return e
	}
	base, e := os.MkdirTemp("", "decklab-backend-demo-")
	if e != nil {
		return e
	}
	defer func() { err = errors.Join(err, os.RemoveAll(base)) }()
	s, e := stationcore.OpenDemo(ctx, base, worker, version)
	if e != nil {
		return e
	}
	defer func() { err = errors.Join(err, s.Close()) }()
	return s.ServeHTTPWith(ctx, l, stationcore.AuthenticatedBackend(s, token, ""), ready)
}
