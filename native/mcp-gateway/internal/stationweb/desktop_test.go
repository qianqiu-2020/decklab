//go:build decklab_registry_slice

package stationweb

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestDesktopForegroundDeadline(t *testing.T) {
	for _, tc := range []struct {
		name        string
		post, owner bool
		detect      any
		timeout     time.Duration
	}{
		{"desktop/quick-open", true, true, true, 90},
		{"desktop/quick-open", true, false, true, 30},
		{"desktop/quick-open", true, true, false, 30},
		{"desktop/quick-open", true, true, "true", 30},
		{"desktop/quick-open", false, true, true, 30},
		{"desktop/login-stage", true, true, true, 30},
		{"desktop/open", true, true, true, 30},
	} {
		parent, stop := context.WithCancel(t.Context())
		r := httptest.NewRequestWithContext(parent, "POST", "/api/"+tc.name, nil)
		c := invocation{principal: principal{owner: tc.owner}, name: tc.name, post: tc.post, payload: object{"auto_detect": tc.detect}}
		ctx, cancel := c.deadline(r)
		deadline, ok := ctx.Deadline()
		wait := time.Until(deadline)
		stop()
		aborted := ctx.Err()
		cancel()
		if !ok || wait > tc.timeout*time.Second || wait < (tc.timeout-1)*time.Second || aborted != context.Canceled {
			t.Fatalf("request %+v: wait=%v, parent cancellation=%v", tc, wait, aborted)
		}
	}
}

func TestDesktopNativeWebTunnel(t *testing.T) {
	t.Run("WS", func(t *testing.T) { testDesktopNativeWebTunnel(t, "http") })
	t.Run("WSS", func(t *testing.T) { testDesktopNativeWebTunnel(t, "https") })
}

func testDesktopNativeWebTunnel(t *testing.T, scheme string) {
	const protocol = "decklab-desktop-view-v1"
	var accepted atomic.Int32
	nodeToken := strings.Repeat("x", 36)
	collector := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+nodeToken || r.Header.Get("X-DeckLab-Actor") != "web" || r.Header.Get("X-DeckLab-Owner") != "1" || r.Header.Get("Cookie") != "" || r.Header.Get("Origin") != r.Header.Get("X-DeckLab-Desktop-Origin") || r.Header.Get("Origin") != scheme+"://"+r.Host || r.URL.Query().Get("serial") != "board" {
			t.Error("collector did not receive an independently authenticated desktop selector")
			w.WriteHeader(403)
			return
		}
		up := websocket.Upgrader{Subprotocols: []string{protocol}}
		ws, e := up.Upgrade(w, r, nil)
		if e != nil {
			t.Error(e)
			return
		}
		defer ws.Close()
		ws.SetReadDeadline(time.Now().Add(3 * time.Second))
		var msg object
		if ws.ReadJSON(&msg) != nil || msg["type"] != "heartbeat" {
			t.Error("heartbeat not received")
			return
		}
		accepted.Add(1)
		ws.WriteJSON(object{"type": "heartbeat", "ok": true})
		ws.ReadMessage()
	}))
	defer collector.Close()
	link, e := loopbackHTTPS(collector.URL, nodeToken, "")
	if e != nil {
		t.Fatal(e)
	}
	pool := x509.NewCertPool()
	pool.AddCert(collector.Certificate())
	link.transport.(*http.Transport).TLSClientConfig.RootCAs = pool
	server := fixture(t, nil, func(c *Config) { c.Backend = link })
	dial := websocket.Dialer{Subprotocols: []string{"decklab-desktop-v1", protocol}, HandshakeTimeout: 3 * time.Second}
	var origin string
	if scheme == "https" {
		var cert *x509.Certificate
		origin, cert = testLocalHTTPS(t, server, t.TempDir(), testHTTPSPort(t))
		roots := x509.NewCertPool()
		roots.AddCert(cert)
		dial.TLSClientConfig = &tls.Config{RootCAs: roots, NextProtos: []string{"http/1.1"}}
	} else {
		web := httptest.NewServer(server)
		defer web.Close()
		origin = web.URL
	}
	addr := "ws" + strings.TrimPrefix(origin, "http") + "/api/desktop/stream?key=demo&serial=board&sid=active&client_id=tab"
	headers := http.Header{"Authorization": {"Bearer test password only"}, "Origin": {origin}, "Cookie": {"example=irrelevant"}, "X-Decklab-Actor": {"forged"}}
	for _, bad := range []struct {
		suffix, origin string
		status         int
	}{{"&token=synthetic", origin, 400}, {"&sid=duplicate", origin, 400}, {"", "https://example.test", 403}} {
		h := headers.Clone()
		h.Set("Origin", bad.origin)
		ws, resp, err := dial.Dial(addr+bad.suffix, h)
		if ws != nil {
			ws.Close()
		}
		if resp != nil {
			resp.Body.Close()
		}
		if err == nil || resp == nil || resp.StatusCode != bad.status {
			t.Fatalf("bad stream accepted or wrong status %v", err)
		}
	}
	ws, resp, e := dial.Dial(addr, headers)
	if e != nil {
		if resp != nil {
			resp.Body.Close()
			t.Fatal(e, resp.StatusCode)
		}
		t.Fatal(e)
	}
	defer ws.Close()
	ws.SetReadDeadline(time.Now().Add(4 * time.Second))
	if resp.ProtoMajor != 1 || ws.Subprotocol() != protocol || ws.WriteJSON(object{"type": "heartbeat"}) != nil {
		t.Fatal("view protocol not negotiated")
	}
	var reply object
	if e := ws.ReadJSON(&reply); e != nil || reply["ok"] != true || accepted.Load() != 1 {
		t.Fatal("heartbeat not returned", e)
	}
}
