//go:build decklab_registry_slice

package stationweb

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/hostnetwork"
)

func reply(w http.ResponseWriter, code int, v any) {
	data, e := json.Marshal(v)
	if e != nil {
		http.Error(w, "invalid response", 500)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(code)
	w.Write(data)
}
func failure(w http.ResponseWriter, status int, message, code string) {
	m := object{"error": message}
	if code != "" {
		m["code"] = code
	}
	reply(w, status, m)
}
func backendError(w http.ResponseWriter) {
	failure(w, 503, "collector unavailable", "backend-unavailable")
}
func (s *Server) unauthorized(w http.ResponseWriter, r *http.Request) {
	if s.cfg.RequireLogin && s.admin() == "" {
		failure(w, 428, "请先在工位电脑设置管理员密码", "setup-required")
		return
	}
	if strings.HasPrefix(s.shareCookie(r), "member-") {
		failure(w, 401, "协作邀请已撤销或过期，请联系工位管理员", "collaboration-inactive")
		return
	}
	if !s.cfg.RequireLogin {
		w.Header().Set("WWW-Authenticate", `Basic realm="decklab", charset="UTF-8"`)
	}
	failure(w, 401, "authentication required", "unauthorized")
}

type Caller struct {
	Owner        bool
	Actor, Scope string
}

// Setup uses the primary listener even if a visitor opened the optional
// HTTPS port. Local clients keep the protocol and port of the current page.
func (s *Server) localOrigin(r *http.Request, primary bool) string {
	scheme, port := "http", s.cfg.LocalPort
	if addr, ok := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr); ok && (!primary || port == 0 || addr.Port == port) {
		port = addr.Port
		if r.TLS != nil {
			scheme = "https"
		}
	}
	if port == 0 {
		port = 8898
	}
	host := "127.0.0.1"
	if s.cfg.LocalBind.Equal(net.IPv6loopback) {
		host = "::1"
	}
	return scheme + "://" + net.JoinHostPort(host, strconv.Itoa(port))
}

func (s *Server) hostAllowed(r *http.Request) bool {
	host, e := hostnetwork.HTTPSOrigin("https://" + r.Host)
	if e != nil || r.Host == "" || strings.Contains(r.Host, "/") {
		return false
	}
	if host == s.cfg.PublicOrigin || one(host, s.managedOrigins()...) {
		return true
	}
	addr, ok := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr)
	if !ok {
		return false
	}
	h, p, e := net.SplitHostPort(r.Host)
	if e != nil {
		h = strings.Trim(r.Host, "[]")
		if addr.Port != 443 && addr.Port != 80 {
			return false
		}
	} else if p != strconv.Itoa(addr.Port) && p != strconv.Itoa(s.cfg.LocalPort) {
		return false
	}
	if one(strings.ToLower(h), "127.0.0.1", "localhost", "::1") || addr.IP.String() == h {
		return true
	}
	if host, e := os.Hostname(); e == nil && strings.EqualFold(host, h) {
		return true
	}
	return one(h, lanHosts()...)
}

func (s *Server) access(r *http.Request, p principal) object {
	password := s.admin() != ""
	admin := p.owner && password
	maint := p.maintainer() && p.fleet
	quick := p.owner || maint || p.member != nil && p.member.Allows("POST", "/api/desktop/quick-open", nil, false)
	_, demo := s.cfg.Backend.transport.(demoTransport)
	policy, tlsStatus := s.tlsState()
	localOnly := !demo && s.cfg.LocalBind.IsLoopback() && (policy == nil || policy.localOnly)
	var lan []string
	if !demo && !localOnly {
		lan = lanHosts()
	}
	if lan == nil {
		lan = []string{}
	}
	origins := s.navigationOrigins()
	if origins == nil {
		origins = []string{}
	}
	webOwner := s.webOwnerAccess(r, p)
	payload := object{
		"station_name": s.cfg.Fleet.DisplayName(),
		"version":      s.cfg.Version, "package_version": s.cfg.PackageVersion,
		"grant_scope": nil, "grant_role": nil, "grant_actor": nil, "grant_expires": nil, "fleet_allocation_id": nil,
		"share_enabled": admin, "collaboration_enabled": admin, "board_recovery_authorized": p.owner,
		"image_storage_authorized":       webOwner,
		"extension_channels_authorized":  webOwner,
		"maintainer_recovery_authorized": p.recovery(), "usb_topology_enabled": p.owner,
		"desktop_preview_enabled": p.owner && (password || direct(r)) || maint || p.member != nil, "desktop_quick_connect_enabled": quick,
		"case_library_admin": p.managesCases(), "case_library_owner": p.owner,
		"collaborator": p.member, "settings_enabled": p.owner && s.cfg.Settings != nil,
		"agent_share_enabled": s.mayDelegate(p), "open_access": !password, "managed_auth": s.cfg.RequireLogin,
		"loopback_open": false, "admin_signed_in": admin, "admin_browser_session": p.session,
		"maintenance_browser_session": maint, "default_language": s.cfg.Language,
		"public_origin": s.publicOrigin(), "managed_https_origins": origins, "share_https_port": nil, "dedicated_https": policy != nil && policy.dedicated,
		"local_origin": s.localOrigin(r, false), "share_host_allowed": s.hostAllowed(r), "lan_hosts": lan,
		"mcp_enabled": s.cfg.MCP != nil, "mcp_url": "/mcp", "mcp_error": "",
	}
	if p.owner {
		payload["internal_image_catalog"] = s.cfg.internalImageCatalog
		payload["prefer_internal_images"] = s.cfg.internalImageCatalog && s.cfg.Updates.InternalEdition()
	}
	if admin && p.session && privateHeaders(r) && (direct(r) || s.hostAllowed(r) && r.TLS != nil) {
		payload["support"], _ = s.supportState(s.supportOrigin(), "", "", "")
	}
	if admin {
		payload["log_share_role"] = "observer"
		if s.cfg.Updates.InternalEdition() {
			payload["log_share_role"] = "operator"
		}
	}
	if s.cfg.MCP == nil {
		payload["mcp_error"] = "服务端 MCP 尚未启用"
	}
	if localOnly {
		payload["share_local_only"] = true
	}
	if policy != nil && policy.localOnly {
		payload["https_local_only"] = true
	} else if tlsStatus["state"] == "active" && (policy == nil || !policy.dedicated) {
		payload["share_https_port"] = tlsStatus["port"]
	}
	if s.canContinueSetup(r, p) {
		payload["setup_https_check"] = true
		payload["setup_https_origins"] = append([]string{}, s.setupOrigins()...)
		payload["setup_https_state"] = tlsStatus["state"]
	}
	if p.owner && policy != nil {
		payload["https_center_managed"] = policy.center
		if count, ok := tlsStatus["pending_listeners"].(int); ok {
			payload["https_pending_listeners"] = count
		}
	}
	if g := p.grant; g != nil {
		payload["grant_scope"], payload["grant_expires"] = g.Scope, g.Expires
		if g.Role != "" {
			payload["grant_role"] = g.Role
		}
		if p.boardMaintainer() {
			payload["grant_actor"] = g.Actor
		}
		if maint {
			payload["collaborator"] = object{"id": g.ID, "name": g.Name, "role": g.Role, "delegate": false}
		}
		if g.Fleet != nil && g.Fleet.Allocation != "" {
			payload["fleet_allocation_id"] = g.Fleet.Allocation
		}
	}
	s.updateAccess(r, p, payload)
	s.applyPlatformAccess(r.Context(), payload, runtime.GOOS, demo)
	if runtime.GOOS == "windows" && !demo {
		s.addFirewallNotice(r, payload, policy, tlsStatus)
	}
	return payload
}

// Keep owner access to serial setup independent of optional host components.
// The demo supplies its own inventory, including simulated USB devices.
func (s *Server) applyPlatformAccess(ctx context.Context, payload object, platform string, demo bool) {
	if demo {
		payload["board_recovery_authorized"], payload["maintainer_recovery_authorized"] = false, false
	} else if platform == "darwin" {
		// The collector owns executor selection, including overrides and
		// settings restarts. Reading its contract never scans the USB bus.
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		doc, status, err := s.cfg.Backend.query(ctx, "/api/capabilities", nil, nil)
		features, _ := doc["features"].(object)
		available := err == nil && status == http.StatusOK
		// A collector reload can leave Web online. Keep the actions off
		// until a fresh access check confirms the installed components.
		if !available && (payload["board_recovery_authorized"] == true || payload["maintainer_recovery_authorized"] == true) {
			payload["collector_capabilities_pending"] = true
		}
		payload["flashing_enabled"] = available && features["flashing"] == true
		payload["adb_enabled"] = available && features["adb"] == true
		for _, key := range []string{"desktop_preview_enabled", "desktop_quick_connect_enabled"} {
			payload[key] = available && payload[key] == true && features["desktop"] == true
		}
		payload["usb_topology_enabled"] = available && payload["usb_topology_enabled"] == true && features["usb_topology"] == true
	}
	if demo {
		payload["desktop_preview_enabled"], payload["desktop_quick_connect_enabled"] = false, false
	}
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if s.retiredRequest(r) {
		if s.cfg.Fleet.RetiredDomain(r.Host) {
			s.clearRetiredCookies(w, r)
		}
		w.Header().Set("Connection", "close")
		// Do not invite an automatic replay of a POST on a new connection.
		failure(w, http.StatusGone, "此工位域名已停用，请从本机或工位 IP 地址重新打开。", "station-origin-retired")
		return
	}
	path, method := r.URL.Path, r.Method
	get := method == "GET"
	if r.URL.IsAbs() || strings.ContainsAny(path, "\\\x00") || strings.Contains(path, "..") || strings.Contains(path, "//") || r.URL.RawPath != "" {
		failure(w, 400, "bad path", "")
		return
	}
	if path == "/support" || path == "/api/support" {
		s.serveSupport(w, r)
		return
	}
	if path == "/setup/https" && (get || method == "POST") {
		s.setupHTTPS(w, r)
		return
	}
	if get && one(path, "/", "/index.html", "/login") {
		if destination := s.defaultHTTPS(r); destination != "" {
			redirect(w, destination+path+setupQuery(r))
			return
		}
	}
	if path == "/mcp" {
		s.mcp(w, r)
		return
	}
	if !get && method != "POST" && method != "HEAD" {
		failure(w, 405, "method not allowed", "")
		return
	}
	if get && strings.HasPrefix(path, "/share/") {
		s.accept(w, r, strings.TrimPrefix(path, "/share/"))
		return
	}
	if get && path == "/DeckLab-Root-CA.cer" {
		if !s.serveCA(w, r) {
			failure(w, 404, "no local CA", "")
		}
		return
	}
	if path == "/fleet-maintenance" && (get || method == "POST") {
		s.fleetExchange(w, r)
		return
	}
	p := s.resolve(r)
	if path == "/api/fleet-node" && (get || method == "POST") {
		s.fleetSettings(w, r, p)
		return
	}
	if one(path, "/login", "/setup") && (get || method == "POST") || path == "/logout" && method == "POST" || path == "/manage" && get {
		s.login(w, r, p)
		return
	}
	if !p.valid() {
		if get && one(path, "/", "/index.html") && s.cfg.RequireLogin {
			if s.admin() == "" {
				redirect(w, "/setup")
			} else {
				redirect(w, "/login"+setupQuery(r))
			}
		} else {
			s.unauthorized(w, r)
			if method == "POST" && path == "/api/artifact-append" {
				finishRejectedBody(w, r, bodyLimit("artifact-append"))
			}
		}
		return
	}
	if !strings.HasPrefix(path, "/api/") {
		if path == "/healthz" && get {
			mode := "local"
			if s.cfg.Backend.token != "" {
				mode = "https"
			}
			reply(w, 200, object{"ok": true, "role": "control", "pid": os.Getpid(), "version": s.cfg.Version, "backend_transport": mode, "collector_socket": nil, "listeners": object{"http_port": s.cfg.LocalPort, "https": s.httpsStatus()}})
		} else if (get || method == "HEAD") && s.cfg.StaticRoot != "" {
			s.assets.serve(w, r, s.cfg.StaticRoot)
		} else {
			failure(w, 404, "not found", "")
		}
		return
	}
	if !get && method != "POST" {
		failure(w, 405, "method not allowed", "")
		return
	}
	if (p.session || p.fleet) && !get && !s.sameOrigin(r) {
		failure(w, 403, "请从同一工位页面提交操作", "")
		return
	}
	if !p.allows(method, path, nil) {
		failure(w, 403, "当前分享权限不包含此操作", "collaboration-permission-required")
		return
	}
	if s.agentRoute(w, r, p) {
		return
	}
	n := strings.TrimPrefix(path, "/api/")
	if get && n == "access" {
		reply(w, 200, s.access(r, p))
		return
	}
	var body []byte
	var payload object
	if !get {
		if r.ContentLength > bodyLimit(n) {
			failure(w, 413, "body too large", "")
			return
		}
		var err error
		body, err = readBody(r, bodyLimit(n))
		if err != nil {
			failure(w, 400, "bad content length", "")
			return
		}
		if len(body) != 0 {
			payload, err = decode(body)
			if err != nil {
				failure(w, 400, "bad json", "")
				return
			}
		} else if n == "share-link" {
			payload = object{}
		} else {
			failure(w, 400, "bad json", "")
			return
		}
	}
	if one(n, "artifact-upload-token", "artifact-download-token") {
		s.prepareTransfer(w, r, p, payload)
		return
	}
	if n == "settings" {
		s.settings(w, r, p, payload)
		return
	}
	if s.updateRequest(w, r, p, n, payload) {
		return
	}
	if n == "collaborators" || get && n == "agent-grants" || !get && one(n, "agent-share", "agent-revoke", "share-link", "access-password") {
		s.share(w, r, p, n, payload)
		return
	}
	c, issue := s.plan(r, p, payload)
	if issue != nil {
		failure(w, issue.status, issue.message, issue.code)
		return
	}
	if c.name == "case-plans" {
		s.casePlan(w, r, c)
		return
	}
	if c.name == "desktop/stream" && !c.post {
		s.desktopStream(w, r, c)
		return
	}
	s.proxy(w, r, c, body)
}
