//go:build decklab_registry_slice

package stationweb

import (
	"crypto/tls"
	"crypto/x509"
	"decklab/mcp-gateway/internal/stationagent"
)

// AgentOptions holds private transport material only in process memory.
type AgentOptions struct {
	worker                                        bool
	link                                          *Link
	turns                                         *stationagent.BrowserTurns
	Base, Root, Socket, URL, Token, CA, Cert, Key string
	TLS                                           *tls.Config
	RootCAs                                       *x509.CertPool
}
