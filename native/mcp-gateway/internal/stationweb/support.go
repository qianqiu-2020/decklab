//go:build decklab_registry_slice

package stationweb

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"decklab/mcp-gateway/internal/hostnetwork"
	"decklab/mcp-gateway/internal/stationfleet"
)

// A support link is deliberately not a station principal. Only this handler
// understands it. The capability cannot open a Web session or select an API.
type supportLinks struct {
	mu     sync.Mutex
	active *supportLink
}
type supportLink struct {
	id, origin, capability string
	session                [32]byte
	until, next            time.Time
}

func (s *Server) supportOrigin() string {
	origin := stationfleet.PreferredOrigin(s.navigationOrigins(), "")
	if origin == "" {
		// A standalone installation may configure its own directly served name.
		if !one(s.cfg.PublicOrigin, s.setupOrigins()...) {
			return ""
		}
		origin = s.cfg.PublicOrigin
	}
	canonical, err := hostnetwork.HTTPSOrigin(origin)
	u, e := url.Parse(origin)
	if err != nil || canonical != origin || e != nil || u.Hostname() == "" {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if ip := net.ParseIP(host); ip.IsLoopback() || ip.IsUnspecified() || host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return ""
	}
	return origin
}

func (a *supportLinks) current(origin string) *supportLink {
	if x := a.active; x != nil && (x.origin != origin || !time.Now().Before(x.until)) {
		a.active = nil
	}
	return a.active
}
func (a *supportLinks) logout(token string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.active != nil && a.active.session == sha256.Sum256([]byte(token)) {
		a.active = nil
	}
}

// Re-copying a live link does not extend it. Revocation must refer to the
// link the owner saw, even if a different browser has since replaced it.
func (s *Server) supportState(origin, action, id, session string) (object, int) {
	a := &s.support
	a.mu.Lock()
	defer a.mu.Unlock()
	x := a.current(origin)
	out := object{"available": origin != ""}
	switch action {
	case "share":
		if origin == "" {
			return nil, 409
		}
		if x == nil {
			var b [32]byte
			rand.Read(b[:])
			x = &supportLink{id: loginNonce(), origin: origin, capability: base64.RawURLEncoding.EncodeToString(b[:]),
				session: sha256.Sum256([]byte(session)), until: time.Now().Add(30 * time.Minute)}
			a.active = x
		}
		out["link"] = origin + "/support#" + x.capability
	case "stop":
		if x != nil && id != x.id {
			return nil, 409
		}
		a.active = nil
		return out, 200
	}
	if x != nil {
		out["id"], out["expires"] = x.id, x.until.Unix()
	}
	return out, 200
}

//go:embed support.html
var supportPage string

func (s *Server) serveSupport(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Referrer-Policy", "no-referrer")
	deny := func() { failure(w, 403, "诊断链接不可用或已失效", "support-unavailable") }
	if r.URL.RawQuery != "" || r.URL.ForceQuery || !unforwardedHeaders(r) {
		deny()
		return
	}
	origin := s.supportOrigin()
	remote := r.TLS != nil && origin != "" && origin == "https://"+r.Host
	if r.URL.Path == "/support" {
		if r.Method != "GET" || !remote {
			deny()
			return
		}
		nonce := loginNonce()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'nonce-"+nonce+"'; style-src 'nonce-"+nonce+"'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		io.WriteString(w, strings.ReplaceAll(supportPage, "SCRIPT_NONCE", nonce))
		return
	}
	if len(r.Header.Values("Authorization")) != 0 {
		secret, ok := strings.CutPrefix(r.Header.Get("Authorization"), "DeckLab-Support ")
		if !remote || !ok || len(secret) != 43 || len(r.Header.Values("Authorization")) != 1 || r.Method != "GET" ||
			len(r.Header.Values("Cookie")) != 0 || !privateHeaders(r) || r.Header.Get("Origin") != "" && !s.sameOrigin(r) {
			deny()
			return
		}
		a := &s.support
		a.mu.Lock()
		x := a.current(origin)
		if x == nil || !hmac.Equal([]byte(x.capability), []byte(secret)) {
			a.mu.Unlock()
			deny()
			return
		}
		if time.Now().Before(x.next) {
			a.mu.Unlock()
			w.Header().Set("Retry-After", "3")
			failure(w, 429, "请稍后刷新", "support-busy")
			return
		}
		x.next = time.Now().Add(3 * time.Second)
		a.mu.Unlock()
		report := s.supportReport(r.Context())
		a.mu.Lock()
		valid := a.current(s.supportOrigin()) == x
		a.mu.Unlock()
		if !valid {
			deny()
			return
		}
		reply(w, 200, object{"expires": x.until.Unix(), "report": report})
		return
	}
	if !privateHeaders(r) || (!direct(r) && !(s.hostAllowed(r) && r.TLS != nil)) || !s.resolve(r).session {
		deny()
		return
	}
	if r.Method == "GET" {
		state, _ := s.supportState(origin, "", "", "")
		reply(w, 200, object{"support": state, "report": s.supportReport(r.Context())})
		return
	}
	if r.Method != "POST" || !s.sameOrigin(r) {
		deny()
		return
	}
	body := fleetBody(w, r, 512)
	if body == nil {
		return
	}
	action, id := str(body, "action"), str(body, "id")
	if !(action == "share" && len(body) == 1 || action == "stop" && len(body) == 2 && id != "") {
		failure(w, 400, "invalid support request", "")
		return
	}
	result, code := s.supportState(origin, action, id, cookie(r, s.cookieName(r, "admin")))
	if code != 200 {
		failure(w, code, "诊断链接状态已变化，请刷新", "support-changed")
		return
	}
	reply(w, 200, result)
}

var supportTaskID = regexp.MustCompile("^[a-f0-9]{24}$")
var supportDiagnostic = regexp.MustCompile("诊断 ([a-f0-9]{12})[）)]")

// Build a new projection. Do not pass through even a redacted collector
// document: task output, filenames, command lines and board labels are free text.
func recentFailures(tasks object) []object {
	rows, _ := tasks["tasks"].([]any)
	failures := []object{}
	for _, raw := range rows {
		t, _ := raw.(object)
		if t["state"] != "failed" || !supportTaskID.MatchString(str(t, "id")) {
			continue
		}
		f := object{"id": t["id"]}
		if k := str(t, "kind"); one(k, "flash", "flash-preview", "flash-inspect", "ram-boot", "identify", "control", "serial-command", "ssh-command", "adb-command", "case", "case-plan", "file-transfer") {
			f["kind"] = k
		}
		if ts, ok := t["updated"].(json.Number); ok {
			f["updated"] = ts
		}
		if match := supportDiagnostic.FindStringSubmatch(str(t, "error")); match != nil {
			f["diagnostic"] = match[1]
		}
		flash, _ := t["flash"].(object)
		if code := str(flash, "error_code"); one(code, "system-disk-selection-required", "system-disk-unavailable", "nor-storage-unavailable", "ec-target-unavailable", "verify-unavailable", "capacity-mismatch", "target-changed", "image-invalid") {
			f["code"] = code
		}
		failures = append(failures, f)
		if len(failures) == 5 {
			break
		}
	}
	return failures
}
func (s *Server) supportReport(parent context.Context) object {
	ctx, cancel := context.WithTimeout(parent, 4*time.Second)
	defer cancel()
	tls := s.httpsStatus()
	https := object{}
	for _, k := range []string{"state", "phase", "certificate", "certificate_status"} {
		if value := str(tls, k); one(value, "active", "failed", "disabled", "bind", "configuration", "certificate", "provided", "decklab-local", "center-issued", "pending", "expired", "address-not-assigned", "renewing", "unavailable") {
			https[k] = value
		}
	}
	for _, k := range []string{"port", "pending_listeners", "certificate_expires"} {
		switch tls[k].(type) {
		case int, int64:
			https[k] = tls[k]
		}
	}
	report := object{"time": time.Now().Unix(), "version": s.cfg.Version, "platform": runtime.GOOS + "/" + runtime.GOARCH, "https": https}
	health, status, err := s.cfg.Backend.query(ctx, "/api/health", nil, nil)
	collector := object{"reachable": err == nil && status == 200}
	if collector["reachable"] == true {
		for _, k := range []string{"online", "devices", "pending", "offline", "disk_free", "disk_total", "uptime"} {
			if n, ok := health[k].(json.Number); ok {
				collector[k] = n
			}
		}
		if ok, known := health["logging_ok"].(bool); known {
			collector["logging_ok"] = ok
		}
		if registry, ok := health["registry"].(object); ok && one(str(registry, "state"), "ok", "degraded") {
			collector["registry"] = registry["state"]
		}
	}
	report["collector"] = collector
	headers := http.Header{}
	headers.Set("X-DeckLab-Actor", "web")
	tasks, status, err := s.cfg.Backend.query(ctx, "/api/tasks", url.Values{"limit": {"20"}}, headers)
	report["receipts_available"] = err == nil && status == 200
	if report["receipts_available"] == true {
		report["failures"] = recentFailures(tasks)
	}
	return report
}
