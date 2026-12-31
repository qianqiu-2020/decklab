//go:build decklab_registry_slice

package stationweb

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"decklab/mcp-gateway/internal/stationvisual"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"decklab/mcp-gateway/internal/hostnetwork"
	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationfleet"
	"decklab/mcp-gateway/internal/stationsettings"
	"decklab/mcp-gateway/internal/stationupdate"
)

type Config struct {
	LocalAgent                          *LocalAgent
	Updates                             *stationupdate.Service
	Agent                               AgentOptions
	TitanXWorker                        *TitanXWorker
	Fleet                               *stationfleet.Node
	Settings                            *stationsettings.Service
	Store                               *stationaccess.Store
	Backend                             *Link
	Version, PackageVersion, StaticRoot string
	Password, PublicOrigin              string
	ServiceTokens                       map[string]string
	RequireLogin                        bool
	ShareSeconds                        int64
	MCP                                 func(http.ResponseWriter, *http.Request, Caller)
	CloseMCP                            func()
	Language                            string
	internalImageCatalog                bool
	HTTPS                               map[string]any
	ManagedOrigins                      []string
	LocalBind                           net.IP
	LocalPort                           int
	CAPath                              string
	SavePassword                        func(string) error
	Allowed                             func(node, serial string) bool
	Lease                               func(context.Context, stationaccess.Grant) (object, error)
}

type Server struct {
	agentRequests sync.RWMutex
	visual        stationvisual.Service
	httpsMu       sync.RWMutex
	https         *webTLS
	afterSetup    func()
	setupSessions setupSessions
	support       supportLinks
	cfg           Config
	passwordMu    sync.RWMutex
	password      string
	wake          chan struct{}
	streams       chan struct{}
	assets        assetCache
	firewall      firewallChecks
	mcpSlots      chan struct{}
	mcpAliases    map[mcpAuthority]bool
	marker        string
	tickets       artifactTickets
}

func New(cfg Config) (*Server, error) {
	if cfg.Backend == nil || cfg.Store == nil {
		return nil, errors.New("missing station link or access store")
	}
	u, e := hostnetwork.HTTPSOrigin(cfg.PublicOrigin)
	if e != nil {
		return nil, e
	}
	cfg.PublicOrigin = u
	if cfg.Fleet != nil {
		cfg.Allowed, cfg.Lease = cfg.Fleet.Allowed, cfg.Fleet.Lease
	}
	if cfg.ShareSeconds == 0 {
		cfg.ShareSeconds = 86400
	}
	if cfg.ShareSeconds < 60 || cfg.ShareSeconds > 30*86400 {
		return nil, errors.New("invalid share lifetime")
	}
	s := &Server{cfg: cfg, password: cfg.Password, wake: make(chan struct{}, 1), streams: make(chan struct{}, 128)}
	// Mac requires the bundled worker. Other platforms can use a per-board helper.
	if pkg := cfg.Updates; pkg != nil && pkg.Platform == "darwin" {
		s.visual.DesktopAvailable = func() bool { return pkg.Installed("desktop") }
	}
	s.cfg.Password = ""
	s.assets.init(cfg.StaticRoot)
	s.mcpSlots = make(chan struct{}, 16)
	if cfg.Settings != nil && cfg.MCP != nil {
		s.mcpAliases = mcpAliases(cfg.Settings.Environment()["MCP_ALLOWED_HOSTS"])
	}
	var key [32]byte
	rand.Read(key[:])
	s.marker = string(key[:])
	return s, nil
}

func (s *Server) Reconcile(ctx context.Context) {
	s.cfg.Store.Reconcile(ctx, s.cfg.Backend.Stop, s.wake)
}

func (s *Server) notify() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Server) admin() string {
	s.passwordMu.RLock()
	defer s.passwordMu.RUnlock()
	return s.password
}

func loopback(r *http.Request) bool {
	remote, e := netip.ParseAddrPort(r.RemoteAddr)
	local, _ := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr)
	return e == nil && remote.Addr().Unmap().IsLoopback() && local != nil && local.IP.IsLoopback()
}

func direct(r *http.Request) bool {
	if r.Context().Value(dedicatedTLS{}) == true || !loopback(r) || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		return false
	}
	for k := range r.Header {
		h := strings.ToLower(k)
		if h == "forwarded" || strings.HasPrefix(h, "x-forwarded-") {
			return false
		}
	}
	scheme, port := "http", "80"
	if r.TLS != nil {
		scheme, port = "https", "443"
	}
	origin := scheme + "://" + r.Host
	u, e := url.Parse(origin)
	if e != nil || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	switch strings.ToLower(u.Hostname()) {
	case "localhost", "127.0.0.1", "::1":
	default:
		return false
	}
	if u.Port() != "" {
		port = u.Port()
	}
	address := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr)
	return port == strconv.Itoa(address.Port) && (len(r.Header.Values("Origin")) == 0 || r.Header.Get("Origin") == origin)
}

func (s *Server) secure(r *http.Request) bool {
	if r.TLS != nil || r.Context().Value(verifiedOrigin{}) == s {
		return true
	}
	if !loopback(r) || s.cfg.PublicOrigin == "" || len(r.Header.Values("X-Forwarded-Proto")) != 1 || r.Header.Get("X-Forwarded-Proto") != "https" {
		return false
	}
	origin, e := hostnetwork.HTTPSOrigin("https://" + r.Host)
	return e == nil && origin == s.cfg.PublicOrigin
}

func (s *Server) sameOrigin(r *http.Request) bool {
	site := r.Header.Get("Sec-Fetch-Site")
	scheme := "http"
	if s.secure(r) {
		scheme = "https"
	}
	return r.Host != "" && site != "cross-site" && site != "same-site" && len(r.Header.Values("Origin")) == 1 && r.Header.Get("Origin") == scheme+"://"+r.Host
}

const fleetCookie = "__Host-decklab_fleet"

func cookie(r *http.Request, name string) string {
	if c, e := r.Cookie(name); e == nil {
		return c.Value
	}
	return ""
}
func (s *Server) cookieName(r *http.Request, kind string) string {
	if s.secure(r) {
		return "decklab_tls_" + kind
	}
	return "decklab_" + kind
}
func (s *Server) shareCookie(r *http.Request) string {
	name := s.cookieName(r, "share")
	if v := cookie(r, name); v != "" {
		return v
	}
	return cookie(r, strings.Replace(name, "decklab_", "seriald_", 1))
}

func sign(secret, msg string) string {
	h := hmac.New(sha256.New, []byte(secret))
	h.Write([]byte(msg))
	return hex.EncodeToString(h.Sum(nil))
}

func newShare(password string, seconds int64) string {
	b := make([]byte, 12)
	rand.Read(b)
	body := strconv.FormatInt(time.Now().Unix()+seconds, 10) + "." + base64.RawURLEncoding.EncodeToString(b)
	return body + "." + sign(password, body)
}

func validShare(password, value string) int64 {
	if password == "" || len(value) > 160 {
		return 0
	}
	stamp, rest, _ := strings.Cut(value, ".")
	nonce, sig, _ := strings.Cut(rest, ".")
	expires, e := strconv.ParseInt(stamp, 10, 64)
	if e != nil || nonce == "" || expires <= time.Now().Unix() || !hmac.Equal([]byte(sig), []byte(sign(password, stamp+"."+nonce))) {
		return 0
	}
	return expires
}

type principal struct {
	owner, session, fleet bool
	actor, share          string
	member                *stationaccess.Member
	grant                 *stationaccess.Grant
	ticket                *artifactTicket
}

func (p principal) valid() bool { return p.owner || p.actor != "" || p.member != nil || p.share != "" }
func (p principal) maintainer() bool {
	return p.grant != nil && p.grant.Role == "maintainer" && p.grant.Scope == "device"
}

// Keep single-board binding separate from privileges that also apply to
// a station-wide grant. A connection never acquires a board's permissions.
func (p principal) allMaintainer() bool {
	return p.grant != nil && p.grant.Role == "maintainer" && p.grant.Scope == "all" && p.grant.Fleet == nil
}
func (p principal) boardMaintainer() bool {
	return p.maintainer() || p.allMaintainer()
}
func (p principal) portMaintainer() bool {
	return p.allMaintainer() || p.grant != nil && p.grant.Role == "maintainer" && p.grant.Scope == "connection" && p.grant.Fleet == nil
}

// Case management is independent of station administration and delegation.
// A board maintainer can edit shared definitions but only dispatch on the
// granted board. A center allocation is a task lease, not this permission.
func (p principal) managesCases() bool {
	return p.owner || p.allMaintainer() || p.member != nil && p.member.Role == "maintainer" && p.member.Revoked == nil ||
		p.maintainer() && p.grant.Serial != "" && (p.grant.Fleet == nil || p.grant.Fleet.Allocation == "")
}

func (p principal) recovery() bool {
	return p.member != nil && p.member.Role == "maintainer" || p.grant != nil && p.grant.Role == "maintainer" && p.grant.Scope != "connection"
}
func caseEndpoint(g *stationaccess.Grant, method, path string) bool {
	if g.Role == stationaccess.CaseRole {
		return path == "/api/team-test-cases" && one(method, "GET", "POST")
	}
	if g.Role != stationaccess.CaseDebugRole {
		return false
	}
	return method == "GET" && one(path, "/api/devices", "/api/capabilities", "/api/team-test-cases", "/api/task") ||
		method == "POST" && one(path, "/api/team-test-cases", "/api/task-start")
}

func (p principal) allows(method, path string, data object) bool {
	if path == "/api/channels" {
		return method == "POST" && p.ticket == nil && !p.fleet && (p.owner ||
			p.allMaintainer() || p.maintainer() && p.grant.Fleet == nil && p.grant.Serial != "")
	}
	if path == "/api/case-plans" {
		return method == "POST" && p.managesCases() && !p.fleet && p.share == "" && p.ticket == nil
	}
	if !p.owner && p.managesCases() {
		switch path {
		case "/api/board-test-cases", "/api/team-test-cases", "/api/visual-case-run", "/api/visual-login-account":
			return method == "GET" || method == "POST"
		case "/api/visual-case-definition", "/api/device-agent/check":
			return method == "POST"
		case "/api/visual-case-catalog", "/api/visual-case-replay", "/api/visual-case-screenshot":
			return method == "GET"
		case "/api/task-start":
			if data["kind"] == "board-test" {
				return method == "POST" && (data["source"] == nil || data["source"] == "titanx") &&
					!has(data, "retry")
			}
			if data["kind"] == "serial-command" && has(data, "serial_case") {
				return method == "POST" && !p.maintainer()
			}
		}
	}
	if p.member != nil {
		return p.member.Allows(method, path, data, false)
	}
	if g := p.grant; g != nil && g.Role != "" {
		if g.Scope == stationaccess.CaseScope {
			return caseEndpoint(g, method, path)
		}
		// Shared library and port configuration changes require a specific
		// grant scope. A role alone must not authorize them.
		switch path {
		case "/api/settings":
			return method == "POST" && p.allMaintainer() && (data == nil || titanxBoardAction(data))
		case "/api/probe-settings":
			return method == "GET" && p.boardMaintainer() || method == "POST" && p.allMaintainer()
		case "/api/switch-mode":
			if method == "POST" {
				return p.allMaintainer()
			}
		}
		return (stationaccess.Member{Role: g.Role}).Allows(method, path, data, true)
	}
	return p.valid()
}

func (s *Server) resolve(r *http.Request) principal {
	password := s.admin()
	if s.cfg.RequireLogin && password == "" || len(r.Header.Values("Authorization")) > 1 {
		return principal{}
	}
	store := s.cfg.Store
	ctx := r.Context()
	auth := r.Header.Get("Authorization")
	supplied, bearer := strings.CutPrefix(auth, "Bearer ")
	if bearer && (strings.HasPrefix(supplied, uploadPrefix) || strings.HasPrefix(supplied, downloadPrefix)) {
		return s.resolveTransfer(r, supplied)
	}
	if bearer && stationaccess.IsAgent(supplied) {
		g, e := store.Lookup(ctx, supplied, "mcp", s.cfg.Allowed)
		if e != nil || g.Fleet != nil && !s.secure(r) && !direct(r) {
			return principal{}
		}
		if g.Scope == stationaccess.CaseScope {
			// Only MCP may use this grant. Re-check the bearer when the
			// in-process MCP handler calls back into the shared API.
			mcp := r.URL.Path == "/mcp" && s.secure(r)
			api := caseEndpoint(&g, r.Method, r.URL.Path) && ctx.Value(verifiedOrigin{}) == s
			if password == "" || !one(g.Role, stationaccess.CaseRole, stationaccess.CaseDebugRole) || !mcp && !api {
				return principal{}
			}
		}
		return principal{actor: g.Actor, grant: &g}
	}
	if password == "" {
		return principal{owner: true}
	}
	if bearer {
		if hmac.Equal([]byte(supplied), []byte(password)) {
			return principal{owner: true}
		}
		for actor, key := range s.cfg.ServiceTokens {
			if key != "" && hmac.Equal([]byte(supplied), []byte(key)) {
				return principal{actor: actor}
			}
		}
		if validShare(password, supplied) > 0 {
			return principal{share: supplied}
		}
		return principal{}
	}
	if auth != "" {
		user, v, ok := r.BasicAuth()
		return principal{owner: ok && (user == "seriald" || user == "decklab") && hmac.Equal([]byte(password), []byte(v))}
	}
	if store.Admin(ctx, cookie(r, s.cookieName(r, "admin")), password) {
		return principal{owner: true, session: true}
	}
	if token := cookie(r, fleetCookie); s.secure(r) && token != "" {
		if g, e := store.Lookup(ctx, token, "web", s.cfg.Allowed); e == nil {
			return principal{actor: g.Actor, grant: &g, fleet: true}
		}
	}
	token := s.shareCookie(r)
	if strings.HasPrefix(token, "member-") {
		if m, e := store.Member(ctx, token); e == nil {
			return principal{member: &m}
		}
	} else if validShare(password, token) > 0 {
		return principal{share: token}
	}
	return principal{}
}

// A revoked grant, downgraded invitation or changed administrator password
// cannot be carried past a blocking read, task lookup or stream boundary.
func (s *Server) current(r *http.Request, p principal) bool {
	if !p.valid() || s.retiredRequest(r) {
		return false
	}
	q := s.resolve(r)
	if q.ticket != p.ticket || q.owner != p.owner || q.actor != p.actor || q.share != p.share || p.session != q.session || q.fleet != p.fleet {
		return false
	}
	if p.member != nil {
		return q.member != nil && p.member.ID == q.member.ID && p.member.Delegate == q.member.Delegate && p.member.Role == q.member.Role
	}
	if p.grant != nil {
		return q.grant != nil && q.grant.ID == p.grant.ID && q.grant.Generation == p.grant.Generation
	}
	return q.member == nil && q.grant == nil
}
