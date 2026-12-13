//go:build decklab_registry_slice

package main

import (
	"crypto/tls"
	"errors"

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
