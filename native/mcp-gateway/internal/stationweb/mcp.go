//go:build decklab_registry_slice

package stationweb

import (
	"bytes"
	"context"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"decklab/mcp-gateway/internal/mcptasks"
	"decklab/mcp-gateway/internal/stationaccess"
)

type verifiedOrigin struct{}

const mcpBodyLimit = 65536

// A complete 60 KiB script can grow by a factor of six in JSON.
const teamAuthorLimit = 512 << 10

// Both listeners share one fixed set of windows. Neither a new credential
// nor a different client-supplied method creates a new logging allowance.
type mcpWindow struct {
	next    time.Time
	skipped uint64
}

type mcpDiagnostics struct {
	mu                     sync.Mutex
	busy, listen, rejected mcpWindow
	now                    func() time.Time
	logger                 *log.Logger
}

var mcpLog = mcpDiagnostics{now: time.Now, logger: log.Default()}

func (d *mcpDiagnostics) note(status int, method string, owner, grant bool, started time.Time) {
	event, window := "rejected", &d.rejected
	switch status {
	case 429:
		event, window = "busy", &d.busy
	case 200, 202, 404:
		event, window = "listen-rejected", &d.listen
	}
	d.mu.Lock()
	now := d.now()
	if now.Before(window.next) {
		window.skipped++
		d.mu.Unlock()
		return
	}
	skipped := window.skipped
	*window = mcpWindow{next: now.Add(10 * time.Second)}
	d.mu.Unlock()

	// Never log arbitrary headers, request IDs, tool names or arguments.
	if !one(method, "initialize", "server/discover", "notifications/initialized", "subscriptions/listen", "ping",
		"tools/list", "tools/call", "tasks/get", "tasks/cancel", "tasks/update", "prompts/list", "prompts/get", "resources/list", "resources/templates/list", "resources/read") {
		method = "other"
	}
	caller := "unknown"
	if owner {
		caller = "owner"
	} else if grant {
		caller = "grant"
	}
	d.logger.Printf("MCP proxy %s method=%s caller=%s status=%d seconds=%.3f skipped=%d",
		event, method, caller, status, now.Sub(started).Seconds(), skipped)
}

func (s *Server) mcp(w http.ResponseWriter, r *http.Request) {
	s.handleMCP(w, r, &mcpLog)
}

// With Connection: close, net/http skips draining the request. A TCP reset
// while the client is still writing can mask the rejection (including an
// expired upload ticket). Send the response first, then drain bounded input.
func finishRejectedBody(w http.ResponseWriter, r *http.Request, limit int64) {
	if r.ProtoMajor == 1 && r.Close && r.ContentLength > 0 && r.ContentLength <= limit && r.Header.Get("Expect") == "" {
		rc := http.NewResponseController(w)
		if rc.Flush() == nil && rc.SetReadDeadline(time.Now().Add(250*time.Millisecond)) == nil {
			_, _ = io.CopyN(io.Discard, r.Body, r.ContentLength)
		}
	}
}

func (s *Server) handleMCP(w http.ResponseWriter, r *http.Request, d *mcpDiagnostics) {
	started := d.now()
	p := s.resolve(r)
	token, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	owner := p.owner && bearer && s.admin() != "" && r.TLS != nil
	method := r.Header.Get("Mcp-Method")
	reject := func(status int, message, code string) {
		d.note(status, method, owner, p.grant != nil, started)
		failure(w, status, message, code)
		finishRejectedBody(w, r, mcpBodyLimit)
	}
	if !owner && (p.grant == nil || p.fleet || p.grant.Fleet != nil && !s.secure(r)) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		reject(401, "a current agent grant or HTTPS owner Bearer is required", "unauthorized")
		return
	}
	if r.URL.RawQuery != "" || r.URL.Fragment != "" {
		reject(400, "MCP credentials belong in the Authorization header", "")
		return
	}
	if !s.mcpAliasAllowed(r.Host) && !s.hostAllowed(r) {
		reject(403, "MCP Host is not an allowed public service address", "")
		return
	}
	if origins := r.Header.Values("Origin"); len(origins) > 0 {
		u, e := url.Parse(origins[0])
		if len(origins) != 1 || e != nil || u.User != nil || !strings.EqualFold(u.Host, r.Host) || !one(u.Scheme, "http", "https") || !one(u.Path, "", "/") || u.RawQuery != "" || u.Fragment != "" ||
			u.Scheme != "https" && strings.EqualFold("https://"+u.Host, s.publicOrigin()) {
			reject(403, "MCP Origin does not match the public service", "")
			return
		}
	}
	if s.cfg.MCP == nil {
		reject(503, "服务端 MCP 尚未启用", "unavailable")
		return
	}
	if !one(r.Method, "GET", "POST", "DELETE") {
		reject(405, "method not allowed", "")
		return
	}
	select {
	case s.mcpSlots <- struct{}{}:
		defer func() { <-s.mcpSlots }()
	default:
		reject(429, "MCP 并发槽位已满，请稍后重试。", "busy")
		return
	}
	limit := int64(mcpBodyLimit)
	if (owner || p.managesCases() || p.grant != nil && p.grant.Scope == stationaccess.CaseScope) && r.Method == "POST" {
		limit = teamAuthorLimit
	}
	if r.ContentLength > limit {
		reject(413, "MCP request body too large", "")
		return
	}
	b, e := readBody(r, limit)
	if e != nil {
		reject(400, "bad content length", "")
		return
	}
	request, _ := decode(b)
	method = str(request, "method")
	if len(b) > mcpBodyLimit {
		params, _ := request["params"].(object)
		if method != "tools/call" || !one(str(params, "name"), "create_team_test_case", "update_team_test_case", "submit_team_test_case_script") {
			reject(413, "MCP request body too large", "")
			return
		}
	}
	if !mcptasks.CheckHeaders(w, r, request) {
		d.note(http.StatusBadRequest, method, owner, p.grant != nil, started)
		return
	}
	if method == "subscriptions/listen" && r.Method == "POST" {
		if !has(request, "id") {
			d.note(202, method, owner, p.grant != nil, started)
			w.WriteHeader(202)
			return
		}
		status := http.StatusOK
		params, _ := request["params"].(object)
		notifications, _ := params["notifications"].(object)
		if has(notifications, "taskIds") && r.Header.Get("Mcp-Protocol-Version") == "2026-07-28" {
			status = http.StatusNotFound
		}
		d.note(status, method, owner, p.grant != nil, started)
		reply(w, status, object{"jsonrpc": "2.0", "id": request["id"], "error": object{"code": -32601, "data": object{"code": "subscriptions-unsupported"}, "message": "DeckLab 工位不提供服务端通知订阅，工具目录在网关启动后固定。请继续调用 tools/list。"}})
		return
	}
	budget := time.Minute
	if method == "tools/call" {
		budget = 3660 * time.Second
	}
	ctx, cancel := context.WithTimeout(r.Context(), budget)
	defer cancel()
	ctx = context.WithValue(ctx, channelMCPOrigin{}, s)
	if s.secure(r) {
		ctx = context.WithValue(ctx, verifiedOrigin{}, s)
	}
	req := r.Clone(ctx)
	req.Header = http.Header{}
	for _, key := range []string{"Authorization", "Content-Type", "Accept", "MCP-Protocol-Version", "Mcp-Session-Id", "Last-Event-ID", "Mcp-Method", "Mcp-Name"} {
		// The SDK must see duplicate protocol headers to reject ambiguity.
		for _, value := range r.Header.Values(key) {
			req.Header.Add(key, value)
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
		if p.grant.Fleet != nil {
			req.Header.Set("X-DeckLab-MCP-Fleet", "1")
		}
	}
	if one(method, "tools/call", "tasks/get", "tasks/cancel", "tasks/update") {
		// Rebuild the stable task principal from this request's grant.
		// The connection marker below rotates at every Web restart.
		subject := p.actor
		if owner {
			subject = "web"
		}
		req.Header.Set("X-DeckLab-MCP-Principal", subject)
		req.Header.Set("X-DeckLab-MCP-Caller", "mcpc-"+sign(s.marker, token)[:16])
	}
	if !s.current(r, p) {
		s.unauthorized(w, r)
		return
	}
	s.cfg.MCP(w, req, caller)
}
