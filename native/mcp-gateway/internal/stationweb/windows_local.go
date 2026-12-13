//go:build decklab_registry_slice

package stationweb

import (
	"context"
	"net"
	"sync"
)

// inProcessListener keeps the ordinary collector HTTP and WebSocket paths,
// including streaming, request cancellation and hijacking, without creating
// a socket on the host.
type inProcessListener struct {
	pending chan net.Conn
	done    chan struct{}
	once    sync.Once
}
type localAddress struct{}

func (localAddress) Network() string        { return "pipe" }
func (localAddress) String() string         { return "decklab" }
func (l *inProcessListener) Addr() net.Addr { return localAddress{} }
func (l *inProcessListener) Close() error   { l.once.Do(func() { close(l.done) }); return nil }
func (l *inProcessListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.pending:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}
func (l *inProcessListener) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	client, service := net.Pipe()
	select {
	case l.pending <- service:
		return client, nil
	case <-ctx.Done():
	case <-l.done:
	}
	client.Close()
	service.Close()
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	return nil, net.ErrClosed
}

func InProcessCollector() (*Link, net.Listener) {
	l := &inProcessListener{pending: make(chan net.Conn), done: make(chan struct{})}
	t := transport()
	t.DialContext = l.dial
	return &Link{origin: "http://localhost", transport: t}, l
}
