//go:build decklab_registry_slice

package stationweb

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"decklab/mcp-gateway/internal/hostnetwork"
)

// The local page and the HTTPS listener must belong to the same running
// Web process. Only a single-use ticket crosses origins. The optional
// first-login form is restricted to the verified destination.
type setupSession struct {
	source, target, token string
	until                 time.Time
	sealed                string
}

type setupSessions struct {
	mu      sync.Mutex
	pending map[[32]byte]setupSession
	first   *setupPassword
}

const setupLifetime = 30 * time.Second

func (a *setupSessions) issue(source, target, token, sealed string) string {
	var nonce [32]byte
	rand.Read(nonce[:])
	value := base64.RawURLEncoding.EncodeToString(nonce[:])
	key := sha256.Sum256([]byte(value))
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.pending == nil {
		a.pending = make(map[[32]byte]setupSession)
	}
	for old, pending := range a.pending {
		if pending.token == token {
			delete(a.pending, old)
		}
	}
	x := setupSession{source: source, target: target, token: token, sealed: sealed, until: time.Now().Add(setupLifetime)}
	a.pending[key] = x
	time.AfterFunc(setupLifetime, func() {
		a.mu.Lock()
		delete(a.pending, key)
		if a.first != nil && !time.Now().Before(a.first.until) {
			a.forgetLocked()
		}
		a.mu.Unlock()
	})
	return value
}

func (a *setupSessions) take(source, target, value string) setupSession {
	a.mu.Lock()
	defer a.mu.Unlock()
	key := sha256.Sum256([]byte(value))
	x, ok := a.pending[key]
	if !ok || x.target != target || x.source != source || !time.Now().Before(x.until) {
		return setupSession{}
	}
	delete(a.pending, key)
	return x
}

func (s *Server) setupSource(origin string) bool {
	port := ":" + strconv.Itoa(s.cfg.LocalPort)
	if s.cfg.LocalPort == 80 {
		port = ""
	}
	return one(origin, "http://127.0.0.1"+port, "http://localhost"+port, "http://[::1]"+port)
}

func (s *Server) canContinueSetup(r *http.Request, p principal) bool {
	return s.cfg.RequireLogin && p.owner && p.session && !s.secure(r) && direct(r) && privateHeaders(r) && s.setupSource("http://"+r.Host)
}

func loopbackHTTPSOrigins(addresses []string, port int) []string {
	var origins []string
	for _, address := range addresses {
		ip := net.ParseIP(address)
		switch {
		case ip.IsUnspecified() && ip.To4() != nil:
			address = "127.0.0.1"
		case ip.IsUnspecified():
			address = "::1"
		case !ip.IsLoopback():
			continue
		}
		host := hostnetwork.URLHost(address)
		if port != 443 {
			host = net.JoinHostPort(address, strconv.Itoa(port))
		}
		origins = append(origins, "https://"+host)
	}
	return origins
}

// In addition to center-issued names, a standalone station may have an
// explicit HTTPS origin. Reverse proxies and other ports cannot participate.
// Without a configured name, try only the station's own loopback listener.
func (s *Server) setupOrigins() []string {
	if origins := s.navigationOrigins(); len(origins) != 0 {
		return origins
	}
	policy, status := s.tlsState()
	port, _ := status["port"].(int)
	if status["state"] != "active" || port <= 0 || policy == nil || policy.center || len(s.managedOrigins()) != 0 {
		return nil
	}
	if origin := s.cfg.PublicOrigin; origin != "" && !policy.localOnly {
		u, err := url.Parse(origin)
		if err == nil && (u.Port() == strconv.Itoa(port) || port == 443 && u.Port() == "") {
			return []string{origin}
		}
		return nil
	}
	return policy.loopback
}

func (s *Server) setupProof(source, target string) string {
	return sign(s.marker, "setup-https\n"+source+"\n"+target)
}

func (s *Server) setupHTTPS(w http.ResponseWriter, r *http.Request) {
	source := r.Header.Get("Origin")
	deny := func() {
		http.Error(w, "无法继续本次登录。请返回工位本机页面，重新检查 HTTPS。", http.StatusForbidden)
	}
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'")
	if !s.cfg.RequireLogin || s.admin() == "" || r.URL.RawQuery != "" || len(r.Header.Values("Authorization")) != 0 ||
		len(r.Header.Values("Origin")) != 1 {
		deny()
		return
	}
	if r.TLS == nil {
		// Only a directly connected, signed-in local browser may authorize
		// the switch, after its credential-free HTTPS probe succeeds.
		if r.Method != "POST" || !s.sameOrigin(r) || !s.canContinueSetup(r, s.resolve(r)) {
			deny()
			return
		}
		body := fleetBody(w, r, 1024)
		if body == nil {
			return
		}
		target := str(body, "origin")
		check := len(body) == 3 && body["check"] == true
		if (!check && len(body) != 2) || !one(target, s.setupOrigins()...) ||
			!hmac.Equal([]byte(str(body, "proof")), []byte(s.setupProof(source, target))) {
			deny()
			return
		}
		token := cookie(r, s.cookieName(r, "admin"))
		sealed := cookie(r, setupPasswordCookie)
		if sealed != "" && !s.setupSessions.waiting(token) {
			setSetupPasswordCookie(w, "", -1)
			sealed = ""
		}
		if check {
			reply(w, 200, object{"verified": true})
			return
		}
		ticket := s.setupSessions.issue(source, target, token, sealed)
		reply(w, 200, object{"ticket": ticket})
		return
	}
	target := "https://" + r.Host
	listener, _ := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr)
	_, status := s.tlsState()
	if listener == nil || status["port"] != listener.Port || !unforwardedHeaders(r) || !one(target, s.setupOrigins()...) {
		deny()
		return
	}
	if source == target && r.Method == "POST" && s.sameOrigin(r) && setupPasswordDomain(target) {
		form := fleetBody(w, r, 256)
		if form == nil {
			return
		}
		token := cookie(r, s.cookieName(r, "admin"))
		if len(form) == 1 && len(str(form, "challenge")) == 43 && token != "" && s.cfg.Store.Admin(r.Context(), token, s.admin()) {
			if key := s.setupSessions.unlock(target, token, str(form, "challenge")); key != "" {
				reply(w, 200, object{"key": key})
				return
			}
		}
		deny()
		return
	}
	if !s.setupSource(source) {
		deny()
		return
	}
	if r.Method == "GET" {
		// This response contains no credentials and grants no access. A
		// different DeckLab server, even with trusted TLS, has a different key.
		w.Header().Set("Access-Control-Allow-Origin", source)
		w.Header().Set("Vary", "Origin")
		reply(w, 200, object{"proof": s.setupProof(source, target)})
		return
	}
	media, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";")
	if r.Method != "POST" || strings.TrimSpace(media) != "application/x-www-form-urlencoded" {
		deny()
		return
	}
	data, err := readBody(r, 256)
	fields, parseErr := url.ParseQuery(string(data))
	if err != nil || parseErr != nil || len(fields) != 1 || len(fields["ticket"]) != 1 {
		deny()
		return
	}
	x := s.setupSessions.take(source, target, fields.Get("ticket"))
	seconds := s.cfg.Store.AdminRemaining(r.Context(), x.token, s.admin())
	if seconds <= 0 {
		deny()
		return
	}
	s.setCookie(w, r, s.cookieName(r, "admin"), x.token, seconds)
	if challenge := s.setupSessions.challenge(x); challenge != "" {
		s.firstLoginPage(w, r, x.sealed, challenge)
		return
	}
	// Establish a top-level HTTPS document first. A cross-site HTTP redirect
	// chain would withhold the Strict cookie from the first workbench load.
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	io.WriteString(w, `<!doctype html><html lang="zh-CN"><meta charset="utf-8"><title>DeckLab</title>
<meta http-equiv="refresh" content="0;url=/?setup=wiring"><a href="/?setup=wiring">继续接线</a></html>`)
}
