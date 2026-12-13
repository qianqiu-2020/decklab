//go:build decklab_registry_slice

package stationweb

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type verifiedOrigin struct{}

func (s *Server) mcp(w http.ResponseWriter, r *http.Request) {
	p := s.resolve(r)
	token, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	owner := p.owner && bearer && s.admin() != "" && r.TLS != nil
	if !owner && (p.grant == nil || p.fleet || p.grant.Fleet != nil && !s.secure(r)) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		failure(w, 401, "a current agent grant or HTTPS owner Bearer is required", "unauthorized")
		return
	}
	if r.URL.RawQuery != "" || r.URL.Fragment != "" {
		failure(w, 400, "MCP credentials belong in the Authorization header", "")
		return
	}
	if !s.mcpAliasAllowed(r.Host) && !s.hostAllowed(r) {
		failure(w, 403, "MCP Host is not an allowed public service address", "")
		return
	}
	if origins := r.Header.Values("Origin"); len(origins) > 0 {
		u, e := url.Parse(origins[0])
		if len(origins) != 1 || e != nil || u.User != nil || !strings.EqualFold(u.Host, r.Host) || !one(u.Scheme, "http", "https") || !one(u.Path, "", "/") || u.RawQuery != "" || u.Fragment != "" ||
			u.Scheme != "https" && strings.EqualFold("https://"+u.Host, s.publicOrigin()) {
			failure(w, 403, "MCP Origin does not match the public service", "")
			return
		}
	}
	if s.cfg.MCP == nil {
		failure(w, 503, "服务端 MCP 尚未启用", "unavailable")
		return
	}
	if !one(r.Method, "GET", "POST", "DELETE") {
		failure(w, 405, "method not allowed", "")
		return
	}
	select {
	case s.mcpSlots <- struct{}{}:
		defer func() { <-s.mcpSlots }()
	default:
		failure(w, 429, "MCP 并发槽位已满，请稍后重试。", "busy")
		return
	}
	if r.ContentLength > 65536 {
		failure(w, 413, "MCP request body too large", "")
		return
	}
	b, e := readBody(r, 65536)
	if e != nil {
		failure(w, 400, "bad content length", "")
		return
	}
	request, _ := decode(b)
	method := str(request, "method")
	if method == "subscriptions/listen" && r.Method == "POST" {
		if !has(request, "id") {
			w.WriteHeader(202)
			return
		}
		reply(w, 200, object{"jsonrpc": "2.0", "id": request["id"], "error": object{"code": -32601, "data": object{"code": "subscriptions-unsupported"}, "message": "DeckLab 工位不提供服务端通知订阅，工具目录在网关启动后固定。请继续调用 tools/list。"}})
		return
	}
	budget := time.Minute
	if method == "tools/call" {
		budget = 3660 * time.Second
	}
	ctx, cancel := context.WithTimeout(r.Context(), budget)
	defer cancel()
	if s.secure(r) {
		ctx = context.WithValue(ctx, verifiedOrigin{}, s)
	}
	req := r.Clone(ctx)
	req.Header = http.Header{}
	for _, key := range []string{"Authorization", "Content-Type", "Accept", "MCP-Protocol-Version", "Mcp-Session-Id", "Last-Event-ID", "Mcp-Method", "Mcp-Name"} {
		if value := r.Header.Get(key); value != "" {
			req.Header.Set(key, value)
		}
	}
	req.Body = io.NopCloser(bytes.NewReader(b))
	if origin := s.publicOrigin(); origin != "" {
		req.Header.Set("X-DeckLab-MCP-Origin", origin)
	}
	caller := Caller{Owner: owner, Actor: p.actor}
	if owner {
		req.Header.Set("X-DeckLab-MCP-Owner", "1")
	} else {
		caller.Scope = p.grant.Scope
		if p.grant.Role != "" {
			caller.Scope += ":" + p.grant.Role
		}
		req.Header.Set("X-DeckLab-MCP-Grant-Scope", caller.Scope)
	}
	if method == "tools/call" {
		req.Header.Set("X-DeckLab-MCP-Caller", "mcpc-"+sign(s.marker, token)[:16])
	}
	if !s.current(r, p) {
		s.unauthorized(w, r)
		return
	}
	s.cfg.MCP(w, req, caller)
}
