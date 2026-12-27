//go:build decklab_registry_slice

package stationweb

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationagent"
	"decklab/mcp-gateway/internal/stationcases"
	"decklab/mcp-gateway/internal/stationfleet"
	"decklab/mcp-gateway/internal/stationowner"
)

var invalidAgent = errors.New("invalid private agent configuration")

func ConfigureAgent(cfg *Config, o AgentOptions) error {
	if o.Base == "" || o.Root == "" || o.Socket != "" && o.URL != "" {
		return invalidAgent
	}
	var e error
	if o.Socket != "" {
		if !filepath.IsAbs(o.Socket) {
			return invalidAgent
		}
		o.link, e = Unix(o.Socket)
	} else if o.URL != "" {
		u, err := url.Parse(o.URL)
		if err != nil || !net.ParseIP(u.Hostname()).IsLoopback() || u.Port() == "" {
			return invalidAgent
		}
		o.link, e = loopbackHTTPS(o.URL, o.Token, o.CA)
		if e == nil && o.RootCAs != nil {
			o.link.transport.(*http.Transport).TLSClientConfig.RootCAs = o.RootCAs.Clone()
		}
	}
	if e != nil {
		return invalidAgent
	}
	o.turns = &stationagent.BrowserTurns{}
	cfg.Agent = o
	return nil
}
func (s *Server) CloseAgent() {
	if s.cfg.CloseMCP != nil {
		s.cfg.CloseMCP()
	}
	if s.cfg.Agent.turns != nil {
		s.cfg.Agent.turns.Close()
	}
}

func agentListen(o AgentOptions) (net.Listener, error) {
	if o.Socket != "" {
		if err := os.MkdirAll(filepath.Dir(o.Socket), 0700); err != nil {
			return nil, err
		}
		lock, e := stationowner.AcquireFile(o.Socket + ".lock")
		if e != nil {
			return nil, e
		}
		ok := false
		defer func() {
			if !ok {
				lock.Close()
			}
		}()
		if fi, e := os.Lstat(o.Socket); e == nil {
			if fi.Mode()&os.ModeSocket == 0 {
				return nil, invalidAgent
			}
			conn, e := net.DialTimeout("unix", o.Socket, time.Second)
			if e == nil {
				conn.Close()
				return nil, errors.New("another agent is already listening")
			}
			if !errors.Is(e, syscall.ECONNREFUSED) {
				return nil, invalidAgent
			}
			if e = os.Remove(o.Socket); e != nil {
				return nil, e
			}
		} else if !errors.Is(e, os.ErrNotExist) {
			return nil, e
		}
		ln, e := net.Listen("unix", o.Socket)
		if e != nil {
			return nil, e
		}
		if e = os.Chmod(o.Socket, 0600); e != nil {
			ln.Close()
			return nil, e
		}
		ok = true
		return &agentListener{Listener: ln, lock: lock}, nil
	}
	if o.URL == "" || o.Token == "" {
		return nil, invalidAgent
	}
	u, e := url.Parse(o.URL)
	if e != nil || !net.ParseIP(u.Hostname()).IsLoopback() {
		return nil, invalidAgent
	}
	var cfg *tls.Config
	if o.TLS != nil {
		cfg = o.TLS.Clone()
	} else {
		pair, e := tls.LoadX509KeyPair(o.Cert, o.Key)
		if e != nil {
			return nil, invalidAgent
		}
		cfg = &tls.Config{Certificates: []tls.Certificate{pair}}
	}
	if cfg.MinVersion < tls.VersionTLS12 {
		cfg.MinVersion = tls.VersionTLS12
	}
	return tls.Listen("tcp", u.Host, cfg)
}

type agentListener struct {
	net.Listener
	lock *stationowner.Lock
	once sync.Once
}

func (l *agentListener) Close() error {
	err := l.Listener.Close()
	l.once.Do(func() { _ = l.lock.Close() })
	return err
}

func ServeAgent(ctx context.Context, o AgentOptions, cfg Config, ready func()) error {
	if e := ConfigureAgent(&cfg, o); e != nil {
		return e
	}
	if cfg.Backend == nil {
		return invalidAgent
	}
	cfg.Agent.worker = true
	cfg.Agent.link = nil
	cfg.Password = ""
	cfg.ServiceTokens = nil
	cfg.SavePassword = nil
	cfg.MCP = nil
	store, e := stationaccess.Open(ctx, filepath.Join(o.Base, "agent-grants.sqlite3"))
	if e != nil {
		return e
	}
	defer store.Close()
	cfg.Store = store
	fleet := stationfleet.Reader(o.Base, cfg.Backend.fleet)
	defer fleet.Close()
	cfg.Fleet = fleet
	server, e := New(cfg)
	if e != nil {
		return e
	}
	defer server.CloseAgent()
	if cfg.LocalAgent != nil {
		cfg.LocalAgent.server = server
	}
	ln, e := agentListen(o)
	if e != nil {
		return e
	}
	defer ln.Close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// A Web restart can close the caller socket while a turn is underway.
	// Its original worker must still record the result. Worker shutdown and
	// the turn's own deadline remain authoritative.
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Only the restart hold belongs to the lifetime of its socket.
		if r.URL.Path != agentHoldPath {
			r = r.WithContext(ctx)
		}
		server.agentPrivate(w, r)
	})
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, MaxHeaderBytes: 65536, IdleTimeout: 15 * time.Second, ErrorLog: log.New(io.Discard, "", 0), BaseContext: func(net.Listener) context.Context { return ctx }}
	done := make(chan struct{})
	go func() {
		defer close(done)
		<-ctx.Done()
		stop, end := context.WithTimeout(context.Background(), 10*time.Second)
		defer end()
		if srv.Shutdown(stop) != nil {
			_ = srv.Close()
		}
	}()
	if ready != nil {
		ready()
	}
	err := srv.Serve(ln)
	cancel()
	<-done
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

const (
	runnerOwner  = "X-DeckLab-Runner-Owner"
	runnerMember = "X-DeckLab-Runner-Member"
	runnerFleet  = "X-DeckLab-Runner-Fleet-Web"
	runnerToken  = "X-DeckLab-Runner-Token"
)

func (s *Server) agentPrincipal(ctx context.Context, r *http.Request) principal {
	count := 0
	for _, name := range []string{runnerOwner, runnerMember, runnerFleet, "Authorization"} {
		count += len(r.Header.Values(name))
	}
	if count != 1 {
		return principal{}
	}
	if r.Header.Get(runnerOwner) == "1" {
		return principal{owner: true}
	}
	if token := r.Header.Get(runnerMember); token != "" {
		if m, e := s.cfg.Store.Member(ctx, token); e == nil && m.Role == "maintainer" {
			return principal{member: &m}
		}
		return principal{}
	}
	token, purpose := r.Header.Get(runnerFleet), "web"
	if token == "" {
		token, purpose = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), "mcp"
	}
	if !stationaccess.IsAgent(token) {
		return principal{}
	}
	g, e := s.cfg.Store.Lookup(ctx, token, purpose, s.cfg.Allowed)
	if e != nil {
		return principal{}
	}
	return principal{grant: &g, actor: g.Actor, fleet: purpose == "web"}
}
func (s *Server) agentCurrent(ctx context.Context, r *http.Request, p principal) bool {
	if !s.cfg.Agent.worker {
		return s.current(r.WithContext(ctx), p)
	}
	q := s.agentPrincipal(ctx, r)
	if !q.valid() || q.owner != p.owner || q.actor != p.actor || q.fleet != p.fleet {
		return false
	}
	if p.member != nil {
		return q.member != nil && q.member.ID == p.member.ID && q.member.Role == p.member.Role && q.member.Delegate == p.member.Delegate
	}
	if p.grant != nil {
		return q.grant != nil && q.grant.ID == p.grant.ID && q.grant.Generation == p.grant.Generation && q.grant.Scope == p.grant.Scope && q.grant.Serial == p.grant.Serial && q.grant.Role == p.grant.Role
	}
	return p.owner
}

// LocalAgent links the local Agent to the Web configuration lifecycle.
// The zero value is shared in-process. A separate Web process holds its
// worker over the same private Unix transport used for turns.
type LocalAgent struct {
	server *Server
	held   atomic.Bool
	peer   *agentPeer
}

type agentPeer struct {
	socket string
	// Only the settings activation that acquired held may release it.
	close func()
}

// NewPeerAgent requires an acknowledgement on the configured Unix socket.
// An empty or mismatched socket must not select the in-process branch.
func NewPeerAgent(socket string) *LocalAgent {
	return &LocalAgent{peer: &agentPeer{socket: socket}}
}

func (a *LocalAgent) Restarting() bool { return a != nil && a.held.Load() }
func (a *LocalAgent) hold(web *Server) bool {
	// Case authoring turns run on Web even with a private Agent.
	if a.peer != nil {
		if !a.holdIdle(web) {
			return false
		}
		// Admission is closed locally. Never wait on I/O with the lock.
		if !a.peer.hold(web.cfg.Agent) {
			a.release()
			return false
		}
		return true
	}
	if !web.agentRequests.TryLock() {
		return false
	}
	defer web.agentRequests.Unlock()
	return web.agentIdleLocked() && a.holdIdle(a.server)
}
func (a *LocalAgent) holdIdle(s *Server) bool {
	if s == nil || !s.agentRequests.TryLock() {
		return false
	}
	defer s.agentRequests.Unlock()
	return s.agentIdleLocked() && a.held.CompareAndSwap(false, true)
}
func (a *LocalAgent) release() {
	if p := a.peer; p != nil && p.close != nil {
		p.close()
		p.close = nil
	}
	a.held.Store(false)
}

const agentHoldPath = "/internal/agent-restart-hold"
const agentHoldHeader = "X-DeckLab-Agent-Hold"

// A health check alone would leave a race before the collector restart.
// Bound only the handshake. On success the open response holds admission
// until activation fails or Web exits, independent of the browser request.
func (p *agentPeer) hold(o AgentOptions) bool {
	if o.worker || o.link == nil || o.URL != "" || !filepath.IsAbs(p.socket) || o.Socket != p.socket {
		return false
	}
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.link.origin+agentHoldPath, nil)
	if err != nil {
		cancel()
		return false
	}
	nonce := rand.Text()
	req.Header.Set(runnerOwner, "1")
	req.Header.Set(agentHoldHeader, nonce)
	timer := time.AfterFunc(2*time.Second, cancel)
	res, err := o.link.transport.RoundTrip(req)
	if !timer.Stop() || err != nil || res == nil || res.Body == nil || res.StatusCode != 200 || res.ContentLength != -1 ||
		len(res.Header.Values(agentHoldHeader)) != 1 || res.Header.Get(agentHoldHeader) != "held:"+nonce {
		cancel()
		if res != nil && res.Body != nil {
			res.Body.Close()
		}
		return false
	}
	p.close = func() {
		cancel()
		res.Body.Close()
	}
	return true
}

func (s *Server) serveAgentHold(w http.ResponseWriter, r *http.Request) {
	a := s.cfg.LocalAgent
	nonce := r.Header.Get(agentHoldHeader)
	if a == nil || a.peer != nil || a.server != s || s.cfg.Agent.Socket == "" || s.cfg.Agent.URL != "" ||
		r.Method != http.MethodPost || r.ContentLength != 0 || r.URL.RawQuery != "" ||
		r.Header.Get(runnerOwner) != "1" || !s.agentPrincipal(r.Context(), r).owner ||
		len(r.Header.Values(agentHoldHeader)) != 1 || nonce == "" || len(nonce) > 64 {
		failure(w, 403, "执行服务认证失败", "")
		return
	}
	if !a.holdIdle(s) {
		failure(w, 423, "设备助手或图形用例仍在运行", "")
		return
	}
	defer a.release()
	w.Header().Set(agentHoldHeader, "held:"+nonce)
	if http.NewResponseController(w).Flush() == nil {
		<-r.Context().Done()
	}
}

func (s *Server) agentIdle() bool {
	if !s.agentRequests.TryLock() {
		return false
	}
	defer s.agentRequests.Unlock()
	return !s.cfg.LocalAgent.Restarting() && s.agentIdleLocked()
}
func (s *Server) agentIdleLocked() bool {
	return s.cfg.Agent.turns != nil && s.cfg.Agent.turns.Idle() && s.visualService().Idle()
}

// Older workers accept extra JSON properties on a run. Use a private path
// they reject so a rolling upgrade cannot silently use the saved network.
// Older workers must not silently drop the private first-user link.
const initialLoginRun = "/internal/visual-case-run-initial-login"
const usbVisualRun = "/internal/visual-case-run-usb"

// Fail closed on an old worker which would otherwise ignore the new
// private board and release fields on an ordinary login sequence.
const releaseLoginRun = "/internal/visual-case-run-release-login"
const sequenceVisualRun = "/internal/visual-case-run-sequence"
const sequenceHeader = "X-DeckLab-Plan-Login"
const setupVisualRun = "/internal/visual-case-run-setup"
const setupHeader = "X-DeckLab-Plan-Setup"

func (s *Server) agentPrivate(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	o := s.cfg.Agent
	if !o.worker || o.URL != "" && (r.TLS == nil || len(r.Header.Values(runnerToken)) != 1 || subtle.ConstantTimeCompare([]byte(r.Header.Get(runnerToken)), []byte(o.Token)) != 1) {
		failure(w, 403, "执行服务认证失败", "")
		return
	}
	if r.Method == "GET" && r.URL.Path == "/healthz" {
		reply(w, 200, object{"ok": true, "role": "agent", "pid": os.Getpid(), "idle": s.agentIdle()})
		return
	}
	if r.URL.Path == agentHoldPath {
		s.serveAgentHold(w, r)
		return
	}
	s.agentRequests.RLock()
	defer s.agentRequests.RUnlock()
	if s.cfg.LocalAgent.Restarting() {
		failure(w, 423, "正在应用工位配置，请稍后重试", "")
		return
	}
	if r.Method == http.MethodPost && r.URL.Path == setupVisualRun {
		var link stationcases.SetupBinding
		if len(r.Header.Values(setupHeader)) != 1 || len(r.Header.Values(sequenceHeader)) != 0 ||
			json.Unmarshal([]byte(r.Header.Get(setupHeader)), &link) != nil || !link.Valid() {
			failure(w, 400, "缺少计划首次设置核对信息", "")
			return
		}
		r = r.WithContext(stationcases.WithSetupBinding(r.Context(), link))
		r.URL.Path = "/api/visual-case-run"
	} else if r.Method == http.MethodPost && (r.URL.Path == sequenceVisualRun || r.URL.Path == releaseLoginRun || r.URL.Path == initialLoginRun) {
		var link stationcases.LoginSequence
		if len(r.Header.Values(sequenceHeader)) != 1 || len(r.Header.Values(setupHeader)) != 0 ||
			json.Unmarshal([]byte(r.Header.Get(sequenceHeader)), &link) != nil ||
			(link.InitialUserRunID != "") != (r.URL.Path == initialLoginRun) ||
			r.URL.Path != initialLoginRun && (link.Release != nil) != (r.URL.Path == releaseLoginRun) || link.Release != nil && !link.ValidRelease() {
			failure(w, 400, "缺少计划桌面交接信息", "")
			return
		}
		r = r.WithContext(stationcases.WithLoginSequence(r.Context(), link))
		r.URL.Path = "/api/visual-case-run"
	} else if r.Method == http.MethodPost && r.URL.Path == usbVisualRun {
		r.URL.Path = "/api/visual-case-run"
	}
	p := s.agentPrincipal(r.Context(), r)
	if !p.valid() || !p.allows(r.Method, r.URL.Path, nil) {
		failure(w, 403, "需要主访问凭证或板卡设备授权", "")
		return
	}
	if !s.agentRoute(w, r, p) {
		failure(w, 404, "not found", "")
	}
}
func agentPath(path string) bool {
	return one(path, "/api/device-agent", "/api/device-agent/chats", "/api/device-agent/frame", "/api/device-agent/config", "/api/device-agent/runtime", "/api/device-agent/check", "/api/device-agent/step", "/api/board-agent", "/api/board-visual-test", "/api/visual-case-run", "/api/visual-case-replay", "/api/visual-case-catalog", "/api/visual-case-screenshot", "/api/visual-case-definition", "/api/visual-login-account")
}
func agentLimit(path string) int64 {
	switch path {
	case "/api/device-agent/check":
		return 2048
	case "/api/device-agent/step":
		return 512
	case "/api/device-agent/runtime":
		return 128
	case "/api/visual-case-definition":
		return 32768
	}
	return 16384
}
func (s *Server) agentRoute(w http.ResponseWriter, r *http.Request, p principal) bool {
	path := r.URL.Path
	if !agentPath(path) {
		return false
	}
	o := s.cfg.Agent
	if p.owner && !o.worker && s.admin() == "" && !privateStationRequest(r, o.Base) {
		failure(w, 403, "远程使用设备助手前，请先设置并应用主访问密码。", "owner-password-required")
		return true
	}
	if o.Base == "" || o.turns == nil {
		failure(w, 503, "设备助手服务未配置", "")
		return true
	}
	get := r.Method == "GET"
	read := one(path, "/api/device-agent/chats", "/api/device-agent/frame", "/api/visual-case-run", "/api/visual-case-screenshot", "/api/visual-case-replay")
	if get && !read && !one(path, "/api/device-agent", "/api/visual-case-catalog", "/api/board-visual-test", "/api/visual-login-account") || !get && (r.Method != "POST" || read && path != "/api/visual-case-run" || path == "/api/visual-case-catalog") {
		failure(w, 405, "method not allowed", "")
		return true
	}
	if !p.owner && !(p.member != nil && p.member.Role == "maintainer") && !(p.grant != nil && (p.grant.Scope == "device" || p.grant.Scope == "all" && p.grant.Role == "maintainer")) {
		failure(w, 403, "需要主访问凭证或板卡设备授权", "")
		return true
	}
	if !get {
		if path != "/api/visual-login-account" {
			if g := p.grant; g != nil && g.Fleet != nil && g.Fleet.Allocation != "" {
				failure(w, 409, "此用例入口暂不支持中心租约。请通过中心提交用例任务。", "maintenance-lease-route-unavailable")
				return true
			}
			if s.cfg.Updates.AgentBlocked() {
				failure(w, 423, "DeckLab 正在安装更新", "")
				return true
			}
		}
		if !mediaJSON(r) || len(r.TransferEncoding) != 0 || r.ContentLength <= 0 || r.ContentLength > agentLimit(path) {
			failure(w, 400, "设备助手请求大小或类型无效", "")
			return true
		}
		if !o.worker && one(path, "/api/visual-login-account", "/api/device-agent/config") && !s.secure(r) && !direct(r) {
			failure(w, 403, "请通过 HTTPS 或本机页面提交敏感配置", "")
			return true
		}
		if !o.worker && p.member != nil && (r.Header.Get("Sec-Fetch-Site") == "cross-site" || len(r.Header.Values("Origin")) > 0 && !s.sameOrigin(r)) {
			failure(w, 403, "请从同一工位页面提交操作", "")
			return true
		}
	}
	if !o.worker && s.cfg.LocalAgent != nil {
		s.agentRequests.RLock()
		defer s.agentRequests.RUnlock()
		if s.cfg.LocalAgent.Restarting() {
			failure(w, 423, "正在应用工位配置，请稍后重试", "")
			return true
		}
	}
	if o.link != nil && !(get && (read || one(path, "/api/board-visual-test", "/api/visual-login-account"))) {
		s.agentProxy(w, r, p)
		return true
	}
	if strings.HasPrefix(path, "/api/visual-") || path == "/api/board-visual-test" {
		s.visualRoute(w, r, p)
	} else {
		s.agentLocal(w, r, p)
	}
	return true
}
func (s *Server) agentProxy(w http.ResponseWriter, r *http.Request, p principal) {
	o := s.cfg.Agent
	timeout := 20 * time.Second
	var body []byte
	if r.Method == "POST" {
		timeout = 145 * time.Second
		var err error
		body, err = readBody(r, agentLimit(r.URL.Path))
		if err != nil {
			failure(w, 400, "设备助手请求不完整", "")
			return
		}
	}
	// Case-only browser turns use the Web process's authenticated station
	// session, just as the plan editor does. No login proof or delegated API
	// is forwarded to the private worker. Visual runs still use that worker.
	if len(body) > 0 && one(r.URL.Path, "/api/device-agent", "/api/device-agent/step") {
		data, err := decode(body)
		if err == nil && data["allow_case_tools"] == true {
			r.Body = io.NopCloser(bytes.NewReader(body))
			s.agentLocal(w, r, p)
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	path := r.URL.Path
	if path == "/api/visual-case-run" && r.Method == http.MethodPost {
		data, err := decode(body)
		if err != nil {
			failure(w, 400, "图形用例请求无效", "")
			return
		}
		sequence, linked := stationcases.PlanLogin(ctx)
		if link, setup := stationcases.PlanSetup(ctx); setup {
			if linked || !link.Valid() || data["desktop_transport"] != "usb" || data["stage"] != "team-setup" {
				failure(w, 409, "首次设置计划与桌面请求不一致", "")
				return
			}
			// An older worker must reject the transfer instead of treating it
			// as a regular USB run without the plan's project and board checks.
			path = setupVisualRun
		} else if linked && sequence.InitialUserRunID != "" {
			if data["desktop_transport"] != "usb" || !stationcases.LoginStage(str(data, "stage")) || sequence.Release != nil && (!sequence.ValidRelease() || data["stage"] != sequence.Release.Stage()) {
				failure(w, 409, "首次建号与登录计划不一致", "")
				return
			}
			path = initialLoginRun
		} else if linked && sequence.Release != nil {
			if !sequence.ValidRelease() || data["desktop_transport"] != "usb" || data["stage"] != sequence.Release.Stage() {
				failure(w, 409, "登录计划与桌面请求不一致", "")
				return
			}
			path = releaseLoginRun
		} else if linked {
			path = sequenceVisualRun
		} else if has(data, "desktop_transport") {
			path = usbVisualRun
		}
	}
	req, e := http.NewRequestWithContext(ctx, r.Method, o.link.origin+path, bytes.NewReader(body))
	if e != nil {
		failure(w, 400, "设备助手请求无效", "")
		return
	}
	if path == setupVisualRun {
		link, _ := stationcases.PlanSetup(ctx)
		encoded, _ := json.Marshal(link)
		req.Header.Set(setupHeader, string(encoded))
	} else if path == sequenceVisualRun || path == releaseLoginRun || path == initialLoginRun {
		link, _ := stationcases.PlanLogin(ctx)
		encoded, _ := json.Marshal(link)
		req.Header.Set(sequenceHeader, string(encoded))
	}
	req.GetBody = nil
	req.URL.RawQuery = r.URL.RawQuery
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	if o.Token != "" {
		req.Header.Set(runnerToken, o.Token)
	}
	// Build one private assertion from the authenticated request. No public
	// cookies or client-provided runner headers are propagated.
	switch {
	case p.owner:
		req.Header.Set(runnerOwner, "1")
	case p.member != nil:
		req.Header.Set(runnerMember, s.shareCookie(r))
	case p.fleet:
		req.Header.Set(runnerFleet, cookie(r, fleetCookie))
	default:
		req.Header.Set("Authorization", r.Header.Get("Authorization"))
	}
	res, e := o.link.transport.RoundTrip(req)
	if e != nil {
		failure(w, 503, "设备助手执行服务未返回结果，请查看原运行记录", "")
		return
	}
	defer res.Body.Close()
	w.Header().Set("Content-Type", res.Header.Get("Content-Type"))
	if res.ContentLength >= 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(res.ContentLength, 10))
	}
	w.WriteHeader(res.StatusCode)
	_, _ = io.Copy(w, res.Body)
}
