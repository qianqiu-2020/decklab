package stationapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"decklab/mcp-gateway/internal/stationcases"
)

// Server is the control listener supplied by the parent process, never an
// address from an MCP request. A session carries only one caller's credentials.
type Server struct {
	origin string
	client *http.Client
	scans  scans
	writes writes
	cli    bool
}

type Session struct {
	server        *Server
	authorization string
	actor, caller string
	proof         Object
	// Set only by the trusted MCP bridge. HTTP still enforces the binding.
	CaseMaintainer bool
	// Only set by the authenticated in-process plan coordinator.
	PlanImage func(context.Context, Attachment) (*stationcases.PlanImage, error)
}

func (s *Session) managesCases() bool {
	return s.actor == "web" || s.actor == "decklab-mcp" && s.CaseMaintainer
}

// Local accepts only numeric addresses on this host. The browser entry point
// owns TLS termination. Do not consult proxy settings or follow redirects
// with the credential, even to a second local listener.
func Local(origin string) (*Server, error) {
	u, err := url.Parse(origin)
	invalid := errors.New("invalid station control listener")
	if err != nil || u.Scheme != "http" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Host == "" || origin != "http://"+u.Host {
		return nil, invalid
	}
	ip := net.ParseIP(u.Hostname())
	port, err := strconv.ParseUint(u.Port(), 10, 16)
	if err != nil || port == 0 || ip == nil || ip.IsUnspecified() {
		return nil, invalid
	}
	if !ip.IsLoopback() {
		addrs, err := net.InterfaceAddrs()
		if err != nil {
			return nil, invalid
		}
		local := false
		for _, addr := range addrs {
			if n, ok := addr.(*net.IPNet); ok && n.IP.Equal(ip) {
				local = true
				break
			}
		}
		if !local {
			return nil, invalid
		}
	}
	return newServer(origin, 180*time.Second), nil
}

func newServer(origin string, timeout time.Duration) *Server {
	return &Server{origin: origin, client: &http.Client{
		Timeout:       timeout,
		Transport:     &http.Transport{DisableKeepAlives: true, DisableCompression: true, MaxResponseHeaderBytes: 64 << 10},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (s *Server) Session(authorization, actor, caller string) *Session {
	return &Session{server: s, authorization: authorization, actor: actor, caller: caller}
}

type Failure struct {
	Status    int
	Message   string
	Detail    Object
	Attempted bool
	Rejected  bool
}

func (f *Failure) Error() string {
	if code := str(f.Detail, "code"); code != "" {
		return code + ": " + f.Message
	}
	return f.Message
}

func str(m Object, k string) string { v, _ := m[k].(string); return v }
func obj(m Object, k string) Object { v, _ := m[k].(Object); return v }
func list(m Object, k string) []any { v, _ := m[k].([]any); return v }
func has(m Object, k string) bool   { _, ok := m[k]; return ok }
func textOr(m Object, k, def string) string {
	v := str(m, k)
	if v == "" {
		return def
	}
	return v
}

// command adds the actor exactly once. The request is not replayable:
// a new connection for every command, no GetBody and no automatic redirect.
func (s *Session) command(ctx context.Context, path string, data Object) (Object, int, *Failure) {
	payload := make(Object, len(data)+1)
	for k, v := range data {
		payload[k] = v
	}
	if s.proof != nil {
		switch path {
		case "/api/input-claim", "/api/input-renew", "/api/input-release", "/api/agent-revoke", "/api/channels":
		default:
			payload["execution_lease"] = s.proof
		}
	}
	payload["actor"] = s.actor
	return s.exchange(ctx, path, nil, payload)
}

func (s *Session) read(ctx context.Context, path string, query url.Values) (Object, *Failure) {
	result, _, err := s.exchange(ctx, path, query, nil)
	return result, err
}

func (s *Session) exchange(ctx context.Context, path string, query url.Values, data Object) (Object, int, *Failure) {
	unavailable := func(message string) (Object, int, *Failure) {
		return nil, 0, &Failure{Rejected: true, Message: message}
	}
	if !strings.HasPrefix(path, "/api/") && !(data == nil && path == "/healthz") || strings.ContainsAny(path, "?#") || (!s.server.cli && s.authorization == "") {
		return unavailable("Invalid station request")
	}
	method := http.MethodGet
	var body io.Reader
	if data != nil {
		encoded, err := json.Marshal(data)
		limit := 65536
		if path == "/api/artifact-append" || path == "/api/settings" {
			limit = 2 << 20
		} else if path == teamAuthorPath {
			// A 60 KiB script can expand sixfold when JSON escapes its text.
			limit = 512 << 10
		}
		if err != nil || len(encoded) > limit {
			return unavailable(fmt.Sprintf("Request exceeds the service limit of %d bytes", limit))
		}
		method, body = http.MethodPost, bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.server.origin+path, body)
	if err != nil {
		return unavailable("Invalid station request")
	}
	req.GetBody = nil
	req.URL.RawQuery = query.Encode()
	req.Header.Set("Content-Type", "application/json")
	if s.authorization != "" {
		req.Header.Set("Authorization", s.authorization)
	}
	if s.caller != "" && !has(data, "client_id") && !query.Has("client_id") {
		req.Header.Set("X-DeckLab-Client-Id", s.caller)
	}
	var attempted atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { attempted.Store(true) }})
	fail := func() (Object, int, *Failure) {
		msg := "Station request failed"
		if ctx.Err() != nil {
			msg = "Station call timed out or was cancelled"
		}
		return nil, 0, &Failure{Message: msg, Attempted: attempted.Load()}
	}
	if ctx.Err() != nil {
		return fail()
	}
	resp, err := s.server.client.Do(req.WithContext(ctx))
	if err != nil {
		return fail()
	}
	defer resp.Body.Close()
	bad := resp.StatusCode < 200 || resp.StatusCode >= 300
	limit := int64(32 << 20)
	if bad {
		limit = 4096
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if ctx.Err() != nil {
		return fail()
	}
	if err != nil || int64(len(raw)) > limit {
		if !bad {
			return fail()
		}
		raw = nil
	}
	result, err := Decode(raw)
	if bad {
		message := fmt.Sprintf("HTTP %d: %s", resp.StatusCode, textOr(result, "error", "Request failed"))
		if id := str(result, "blocking_task_id"); id != "" {
			message += " (blocking task " + id + ")"
		}
		return nil, resp.StatusCode, &Failure{Status: resp.StatusCode, Message: message, Detail: result, Attempted: true,
			Rejected: resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != 408}
	}
	if err != nil {
		return fail()
	}
	if result["ok"] == false {
		return nil, resp.StatusCode, &Failure{Message: textOr(result, "error", "Service reported failure"), Detail: result, Attempted: true, Rejected: true}
	}
	return result, resp.StatusCode, nil
}
