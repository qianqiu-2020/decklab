//go:build decklab_registry_slice

package stationweb

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"testing"
	"time"
)

func TestWindowsLocalLink(t *testing.T) {
	link, l := InProcessCollector()
	defer l.Close()
	ctx, stop := context.WithTimeout(t.Context(), 2*time.Second)
	defer stop()
	tr := link.transport.(*http.Transport)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, e := tr.DialContext(canceled, "tcp", "localhost:80"); !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/upgrade" {
			c, b, e := w.(http.Hijacker).Hijack()
			if e != nil {
				t.Error(e)
				return
			}
			defer c.Close()
			b.WriteString("upgraded")
			b.Flush()
			return
		}
		if r.RemoteAddr != "pipe" || r.Header.Get("Authorization") != "" {
			t.Error("unexpected external client")
		}
		w.Write([]byte(`{"ok":true}`))
	})}
	done := make(chan error, 1)
	go func() { done <- server.Serve(l) }()
	result, status, e := link.query(ctx, "/api/devices", nil, nil)
	if e != nil || status != 200 || result["ok"] != true {
		t.Fatal(status, e)
	}
	conn, e := tr.DialContext(ctx, "tcp", "localhost:80")
	if e != nil {
		t.Fatal(e)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(time.Second))
	io.WriteString(conn, "GET /api/upgrade HTTP/1.1\r\nHost: localhost\r\n\r\n")
	response, e := io.ReadAll(conn)
	if e != nil || string(response) != "upgraded" {
		t.Fatal(e, string(response))
	}
	if e := server.Close(); e != nil {
		t.Fatal(e)
	}
	if e := <-done; !errors.Is(e, http.ErrServerClosed) {
		t.Fatal(e)
	}
	if _, e := tr.DialContext(ctx, "tcp", "localhost:80"); !errors.Is(e, net.ErrClosed) {
		t.Fatal(e)
	}
}
