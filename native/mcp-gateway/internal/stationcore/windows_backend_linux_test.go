//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"crypto/tls"
	"net"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationwindows"
)

func TestWindowsBackendLiveGate(t *testing.T) {
	s := newTestStation(t, Options{Base: t.TempDir(), Directory: t.TempDir()})
	ln, e := net.Listen("tcp4", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	defer ln.Close()
	b, e := stationwindows.NewRun("127.0.0.1", 8898, ln.Addr().(*net.TCPAddr).Port, 37002)
	if e != nil {
		t.Fatal(e)
	}
	cfg, e := b.Backend.TLS()
	if e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done, ready := make(chan error, 1), make(chan struct{})
	go func() {
		done <- s.ServeHTTPWith(ctx, tls.NewListener(ln, cfg), AuthenticatedBackend(s, b.Backend.Token, b.Lease), func() { close(ready) })
	}()
	select {
	case <-ready:
	case e := <-done:
		t.Fatal(e)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	defer func() {
		cancel()
		if e := <-done; e != nil {
			t.Error(e)
		}
	}()
	if !s.config.Settings.BeginWrite() {
		t.Fatal("gate unavailable")
	}
	if _, e = b.AcquireLease(ctx); e == nil {
		t.Fatal("active POST admitted")
	}
	s.config.Settings.EndWrite()
	lease, e := b.AcquireLease(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if s.config.Settings.BeginWrite() {
		t.Fatal("write during shutdown")
	}
	lease.Close()
	for !s.config.Settings.BeginWrite() {
		select {
		case <-time.After(5 * time.Millisecond):
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	s.config.Settings.EndWrite()
}
