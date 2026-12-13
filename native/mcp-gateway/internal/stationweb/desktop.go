//go:build decklab_registry_slice

package stationweb

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

var desktopSlots = make(chan struct{}, 4)

// Terminate two independent WebSocket connections so both authentication
// domains stay separate. The local transport and its TLS roots come exclusively
// from the fixed collector Link, never from a browser header or query.
func (s *Server) desktopStream(w http.ResponseWriter, r *http.Request, c *invocation) {
	if !s.sameOrigin(r) || !s.hostAllowed(r) {
		failure(w, 403, "desktop Origin or Host does not match this service", "forbidden")
		return
	}
	if !websocket.IsWebSocketUpgrade(r) || r.ContentLength != 0 || len(r.TransferEncoding) > 0 || len(r.Header.Values("Sec-WebSocket-Protocol")) != 1 {
		failure(w, 400, "a WebSocket upgrade without a body is required", "")
		return
	}
	protocol := ""
	for _, p := range websocket.Subprotocols(r) {
		if p == "decklab-desktop-view-v1" {
			protocol = p
			break
		}
		if p == "decklab-desktop-v1" {
			protocol = p
		}
	}
	if protocol == "" {
		failure(w, 400, "desktop protocol required", "")
		return
	}
	if protocol != "decklab-desktop-view-v1" {
		if c.member != nil && c.member.Role == "observer" || c.grant != nil && c.grant.Role == "observer" {
			failure(w, 403, "当前邀请仅允许旁观桌面", "collaboration-permission-required")
			return
		}
		if c.grant != nil && c.grant.Fleet != nil && c.grant.Fleet.Allocation != "" {
			failure(w, 409, "请通过桌面操作接口提交输入，实时连接可继续旁观。", "maintenance-lease-route-unavailable")
			return
		}
	}
	query, e := url.ParseQuery(r.URL.RawQuery)
	if e != nil || query.Get("key") == "" || query.Get("sid") == "" {
		failure(w, 400, "invalid desktop stream selector", "")
		return
	}
	for name, values := range query {
		if !one(name, "key", "serial", "sid", "client_id") || len(values) != 1 {
			failure(w, 400, "invalid desktop stream selector", "")
			return
		}
	}
	select {
	case desktopSlots <- struct{}{}:
		defer func() { <-desktopSlots }()
	default:
		failure(w, 429, "too many live desktop connections", "busy")
		return
	}
	link := s.cfg.Backend
	if link == nil {
		backendError(w)
		return
	}
	tr, ok := link.transport.(*http.Transport)
	if !ok {
		backendError(w)
		return
	}
	h := c.headers.Clone()
	h.Set("Host", r.Host)
	h.Set("Origin", r.Header.Get("Origin"))
	h.Set("X-DeckLab-Desktop-Origin", r.Header.Get("Origin"))
	if link.token != "" {
		for _, suffix := range []string{"Actor", "Connection", "Grant-Generation", "Desktop-Origin"} {
			if v := h.Get("X-DeckLab-" + suffix); v != "" {
				h.Set("X-Seriald-"+suffix, v)
			}
		}
		h.Set("Authorization", "Bearer "+link.token)
	}
	if !s.current(r, c.principal) {
		s.unauthorized(w, r)
		return
	}
	dial := websocket.Dialer{HandshakeTimeout: 8 * time.Second, NetDialContext: tr.DialContext, TLSClientConfig: tr.TLSClientConfig, Subprotocols: []string{protocol}}
	upstream, resp, e := dial.DialContext(r.Context(), "ws"+strings.TrimPrefix(link.origin, "http")+"/api/desktop/stream?"+c.q.Encode(), h)
	if resp != nil {
		defer resp.Body.Close()
	}
	if e != nil {
		if resp != nil && resp.StatusCode >= 400 {
			if doc, err := readObject(resp.Body, 65536); err == nil {
				reply(w, resp.StatusCode, doc)
				return
			}
		}
		backendError(w)
		return
	}
	defer upstream.Close()
	if upstream.Subprotocol() != protocol {
		backendError(w)
		return
	}
	if !s.current(r, c.principal) {
		s.unauthorized(w, r)
		return
	}
	up := websocket.Upgrader{HandshakeTimeout: 4 * time.Second, Subprotocols: []string{protocol}, CheckOrigin: s.sameOrigin}
	browser, e := up.Upgrade(w, r, nil)
	if e != nil {
		return
	}
	defer browser.Close()
	ctx, cancel := context.WithTimeout(r.Context(), 24*time.Hour)
	defer cancel()
	relay := func(dst, src *websocket.Conn, limit int64) {
		defer cancel()
		src.SetReadLimit(limit)
		for {
			kind, in, e := src.NextReader()
			if e != nil || kind != websocket.TextMessage || ctx.Err() != nil || !s.current(r, c.principal) {
				return
			}
			dst.SetWriteDeadline(time.Now().Add(4 * time.Second))
			out, e := dst.NextWriter(kind)
			if e != nil {
				return
			}
			if _, e = io.Copy(out, in); e != nil || out.Close() != nil {
				return
			}
		}
	}
	done := make(chan struct{}, 2)
	go func() { relay(browser, upstream, 12<<20); done <- struct{}{} }()
	go func() { relay(upstream, browser, 65536); done <- struct{}{} }()
	watch := time.NewTicker(time.Second)
	defer watch.Stop()
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
		case <-watch.C:
			if !s.current(r, c.principal) {
				cancel()
			}
		}
	}
	browser.Close()
	upstream.Close()
	<-done
	<-done
}
