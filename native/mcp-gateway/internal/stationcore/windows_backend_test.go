//go:build decklab_registry_slice

package stationcore

import (
	"bufio"
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationwindows"
)

func TestWindowsBackend(t *testing.T) {
	token, lease := strings.Repeat("a", 48), strings.Repeat("b", 48)
	handler := AuthenticatedBackend(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("bearer passed on")
		}
		if (r.Context().Value(updatePeerKey{}) == true) != (r.URL.Path == "/api/local-update-lease") {
			t.Error("lease privilege")
		}
		w.WriteHeader(204)
	}), token, lease)
	for _, tc := range []struct {
		path, key            string
		local, extra, secure bool
		status               int
	}{
		{"devices", token, false, false, true, 401},
		{"devices", token, true, false, true, 204},
		{"devices", token, true, true, true, 401},
		{"devices", token, true, false, false, 401},
		{"devices", lease, true, false, true, 401},
		{"local-update-lease", token, true, false, true, 401},
		{"local-update-lease", lease, false, false, true, 401},
		{"local-update-lease", lease, true, false, true, 204},
	} {
		r := httptest.NewRequest("GET", "/api/"+tc.path, nil)
		if tc.secure {
			r.TLS = &tls.ConnectionState{}
		}
		if tc.local {
			r.RemoteAddr = "127.0.0.1:4567"
		}
		r.Header.Set("Authorization", "Bearer "+tc.key)
		if tc.extra {
			r.Header.Add("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Fatal(tc.path, w.Code)
		}
	}
}

func TestWindowsBackendLease(t *testing.T) {
	held := make(chan struct{})
	server := httptest.NewUnstartedServer(nil)
	b, e := stationwindows.NewRun("127.0.0.1", 8898, server.Listener.Addr().(*net.TCPAddr).Port, 37002)
	if e != nil {
		t.Fatal(e)
	}
	server.TLS, e = b.Backend.TLS()
	if e != nil {
		t.Fatal(e)
	}
	server.Config.Handler = AuthenticatedBackend(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Context().Value(updatePeerKey{}) != true {
			http.Error(w, "denied", 403)
			return
		}
		conn, buf, e := w.(http.Hijacker).Hijack()
		if e != nil {
			t.Error(e)
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
		_, _ = buf.WriteString("HTTP/1.0 200 OK\r\nContent-Length: 11\r\n\r\n{\"ok\":true}")
		_ = buf.Flush()
		_, _ = bufio.NewReader(conn).ReadByte()
		close(held)
	}), b.Backend.Token, b.Lease)
	server.StartTLS()
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	lease, e := b.AcquireLease(ctx)
	if e != nil {
		t.Fatal(e)
	}
	select {
	case <-held:
		t.Fatal("lock dropped before shutdown")
	case <-time.After(50 * time.Millisecond):
	}
	lease.Close()
	select {
	case <-held:
	case <-ctx.Done():
		t.Error(ctx.Err())
	}
}
