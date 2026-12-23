//go:build decklab_registry_slice

package stationwindows

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"time"

	"decklab/mcp-gateway/internal/stationupdate"
)

func (b Bootstrap) agentIdle(ctx context.Context, agent Child) bool {
	roots, err := b.Agent.Roots()
	if err != nil || agent == nil || len(b.Agent.Token) != 96 {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.Agent.URL()+"/healthz", nil)
	if err != nil {
		return false
	}
	req.Header.Set("X-DeckLab-Runner-Token", b.Agent.Token)
	tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
		DisableKeepAlives: true, DisableCompression: true, MaxResponseHeaderBytes: 4096}
	resp, err := tr.RoundTrip(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if !stationupdate.AgentIdleReply(resp, agent.Ready().PID) {
		return false
	}
	_, exited := agent.Exit()
	return !exited
}

func (b Bootstrap) stopLease(ctx context.Context, agent Child) (io.Closer, error) {
	lease, err := b.AcquireLease(ctx)
	if err != nil {
		return nil, err
	}
	if !b.agentIdle(ctx, agent) {
		lease.Close()
		return nil, errors.New("设备助手或图形用例仍在运行，或无法确认空闲")
	}
	return lease, nil
}
