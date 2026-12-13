//go:build decklab_registry_slice

package stationweb

import (
	"context"
	"net"
	"net/http"
	"sync"
	"time"
)

type demoTransport struct{ http.RoundTripper }

// demoPipe keeps the streaming HTTP transport, but does not publish a
// second listener that could bypass the access checks on the Web endpoint.
type demoPipe struct {
	peers chan net.Conn
	done  chan struct{}
	once  sync.Once
}

func (p *demoPipe) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)} }
func (p *demoPipe) Close() error   { p.once.Do(func() { close(p.done) }); return nil }
func (p *demoPipe) Accept() (net.Conn, error) {
	select {
	case c := <-p.peers:
		return c, nil
	case <-p.done:
		return nil, net.ErrClosed
	}
}
func (p *demoPipe) dial(ctx context.Context, network, address string) (net.Conn, error) {
	a, b := net.Pipe()
	select {
	case p.peers <- a:
		return b, nil
	case <-ctx.Done():
	case <-p.done:
	}
	a.Close()
	b.Close()
	return nil, net.ErrClosed
}

func DemoLink(ctx context.Context, backend http.Handler) (*Link, func()) {
	l := &demoPipe{peers: make(chan net.Conn), done: make(chan struct{})}
	t := transport()
	t.DialContext = l.dial
	srv := &http.Server{Handler: backend, BaseContext: func(net.Listener) context.Context { return ctx }, ReadHeaderTimeout: 10 * time.Second}
	go srv.Serve(l)
	return &Link{origin: "http://localhost", transport: demoTransport{t}}, func() {
		l.Close()
		deadline, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if srv.Shutdown(deadline) != nil {
			srv.Close()
		}
	}
}

func (s *Server) ServeDemo(w http.ResponseWriter, r *http.Request) {
	if !direct(r) || len(r.Header.Values("Origin")) > 1 {
		failure(w, 403, "demo requires local access", "")
		return
	}
	// A settings draft can be inspected in the browser, but never activated.
	switch r.URL.Path {
	case "/api/settings":
		if (r.Method == "GET" || r.Method == "POST") && r.URL.RawQuery == "" {
			break
		}
		fallthrough
	case "/api/access-password", "/api/fleet-node", "/fleet-maintenance", "/setup":
		failure(w, 409, "demo configuration is read-only", "")
		return
	}
	s.ServeHTTP(w, r)
}

// Check the decoded body, including internal MCP calls, before settings
// dispatch can reach an installer, a remote service or a config transaction.
func demoSettingsPreview(body object) bool {
	if body["action"] != "preview" {
		return false
	}
	config, _ := body["configuration"].(object)
	env, _ := config["environment"].(object)
	// The settings validator resolves these files even for a dry run.
	for _, key := range []string{"BACKEND_CA", "HARDWARE", "PROFILES", "DESKTOP", "FLASH", "AGENT_TOKENS_FILE"} {
		if value, ok := env[key]; ok && value != "" {
			return false
		}
	}
	return true
}
