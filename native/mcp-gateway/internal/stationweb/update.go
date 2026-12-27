//go:build decklab_registry_slice

package stationweb

import (
	"context"
	"errors"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationrelease"
	"decklab/mcp-gateway/internal/stationupdate"
)

func ConfigureUpdates(cfg *Config, installation, base string) {
	if runtime.GOOS == "linux" {
		installation = filepath.Clean(installation)
		if filepath.Base(installation) == "mcp-gateway" {
			installation = filepath.Dir(installation)
		}
	}
	cfg.Updates = stationupdate.New(installation, base, cfg.Version)
	cfg.Updates.Language = cfg.Language
}

func RunUpdate(args []string, installation, base string) error {
	return stationupdate.Run(args, installation, base)
}

// Local setup may redirect a browser to the station's own HTTPS name.
// Recognize only a signed-in browser on the same host, using the actual
// socket endpoints and current listener, never a client-supplied IP.
// Component installation and other loopback-only actions keep their scope.
func (s *Server) localPackageRequest(r *http.Request, p principal) bool {
	if !p.owner || !privateHeaders(r) {
		return false
	}
	if direct(r) {
		return true
	}
	if !p.session || r.TLS == nil || r.Context().Value(dedicatedTLS{}) == true ||
		r.Header.Get("Sec-Fetch-Site") == "same-site" || r.Header.Get("Origin") != "" && !s.sameOrigin(r) {
		return false
	}
	peer, err := netip.ParseAddrPort(r.RemoteAddr)
	listener, _ := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr)
	if err != nil || listener == nil || peer.Addr().Unmap() != listener.AddrPort().Addr().Unmap() ||
		peer.Addr().IsUnspecified() || peer.Addr().IsMulticast() {
		return false
	}
	if name := r.TLS.ServerName; name != "" {
		target, err := url.Parse("https://" + r.Host)
		if err != nil || !strings.EqualFold(name, target.Hostname()) {
			return false
		}
	}
	_, status := s.tlsState()
	return status["port"] == listener.Port && one("https://"+r.Host, s.setupOrigins()...)
}

func (s *Server) updateAccess(r *http.Request, p principal, result object) {
	svc := s.cfg.Updates
	if svc != nil && s.localPackageRequest(r, p) {
		for key, value := range svc.Receipt(true) {
			if receipt, ok := value.(object); ok && (str(receipt, "component") == "" || direct(r)) {
				result[key] = value
			}
		}
	}
}
func (s *Server) titanxInstallStatus(r *http.Request) object {
	svc := s.cfg.Updates
	if !svc.Needed("titanx") {
		return nil
	}
	local := direct(r) && svc.Available()
	result := object{"version": svc.Version, "local_install": local}
	for _, v := range svc.Receipt(local) {
		receipt, _ := v.(object)
		if receipt["component"] == "titanx" && receipt["version"] == svc.Version {
			result["state"] = "failed"
			for _, key := range []string{"state", "updated", "exit_code", "error"} {
				if value, ok := receipt[key]; ok {
					result[key] = value
				}
			}
		}
	}
	return result
}
func (s *Server) updateStatus() object {
	svc := s.cfg.Updates
	available := svc.Available()
	actions := object{
		"install_package": available && s.coordinatedUpdate(),
		"install_desktop": available && svc.Needed("desktop"),
		"install_titanx":  available && svc.Needed("titanx"),
	}
	m := object{"version": s.cfg.Version, "package_version": s.cfg.PackageVersion, "local_web_actions": actions}
	maps.Copy(m, svc.Receipt(false))
	return m
}

// The legacy Windows launcher cannot obtain a final supervisor lease. It can
// still check releases and offer the manual download for a maintenance window.
func (s *Server) coordinatedUpdate() bool {
	return s.cfg.Updates.Platform != "windows" || s.cfg.Settings != nil && !s.cfg.Settings.Combined
}

func (s *Server) describeManualUpdate(m object, local bool) {
	if m["local_install"] == true {
		return
	}
	// A foreground station retains its data lock until the launcher exits.
	// A remote browser on a managed station also lacks one-click updates.
	cfg := s.cfg.Settings
	if m["platform"] == "darwin" && (m["available"] == true || m["channel"] == "offline") &&
		cfg != nil && cfg.MacPaths != nil && !cfg.MacPaths.Managed {
		m["install_blocker"] = "mac-foreground"
		return
	}
	if m["available"] == true {
		switch {
		case !local:
			m["install_blocker"] = "local-browser-required"
		case !s.cfg.Updates.Available() || !s.coordinatedUpdate():
			m["install_blocker"] = "installer-unavailable"
		}
	}
}

func updateSubmissionError(w http.ResponseWriter, e error) {
	status := http.StatusConflict
	if errors.Is(e, stationupdate.ErrUnconfirmed) {
		status = http.StatusServiceUnavailable
	}
	failure(w, status, e.Error(), "")
}

func (s *Server) updateRequest(w http.ResponseWriter, r *http.Request, p principal, n string, payload object) bool {
	get := r.Method == "GET"
	if !(get && one(n, "update-status", "update-check", "components/desktop") || r.Method == "POST" && one(n, "components/desktop/install", "components/titanx/install", "update-install")) {
		return false
	}
	if !p.owner {
		failure(w, 403, "请先登录工位管理账号", "owner-sign-in-required")
		return true
	}
	if n == "update-status" {
		reply(w, 200, s.updateStatus())
		return true
	}
	svc := s.cfg.Updates
	if svc == nil {
		failure(w, 503, "当前运行方式未启用软件更新", "")
		return true
	}
	local := direct(r)
	if n == "update-install" || n == "update-check" {
		local = s.localPackageRequest(r, p)
	}
	if get {
		var m object
		var e error
		if n == "components/desktop" {
			m, e = svc.Desktop(r.Context(), r.URL.Query().Get("status") == "1", local && svc.Available())
		} else if q := r.URL.Query(); q.Has("installed_since") {
			m, e = svc.InstalledHistory(q.Get("installed_since"))
			if e != nil {
				failure(w, 400, e.Error(), "")
				return true
			}
		} else {
			check := svc.Check
			if q.Get("history") == "1" {
				check = svc.CheckWithHistory
			}
			m, e = check(r.Context(), local && svc.Available() && s.coordinatedUpdate())
			if e == nil && q.Get("history") == "summary" && m["available"] == true {
				m["history_pending"] = !stationrelease.Adjacent(str(m, "current"), str(m, "latest")) || str(m, "notes") == ""
			}
			if e == nil {
				s.describeManualUpdate(m, local)
			}
		}
		if e != nil {
			failure(w, 503, e.Error(), "")
		} else {
			reply(w, 200, m)
		}
		return true
	}
	if !local || !s.sameOrigin(r) {
		failure(w, 403, "请在控制机本机的 DeckLab 网页更新", "")
		return true
	}
	if !mediaJSON(r) || r.ContentLength < 1 || r.ContentLength > 128 {
		failure(w, 400, "更新请求无效", "")
		return true
	}
	// A separate key is intentional. A legacy server that ignores extra
	// options must not mistake preparation for permission to install.
	_, prepare := payload["prepare_version"]
	version := str(payload, "version")
	if prepare && n == "update-install" {
		version = str(payload, "prepare_version")
	}
	if len(payload) != 1 || !stationrelease.ValidVersion(version) {
		failure(w, 400, "无效的安装器版本", "")
		return true
	}
	if !svc.Available() || n == "update-install" && !s.coordinatedUpdate() {
		failure(w, 403, "当前运行方式无法启动安装器", "")
		return true
	}
	if prepare {
		if e := svc.Prepare(r.Context(), version); e != nil {
			updateSubmissionError(w, e)
			return true
		}
		reply(w, 200, object{"ok": true, "state": "prepare-started", "version": version})
		return true
	}
	kind := ""
	switch n {
	case "components/desktop/install":
		kind = "desktop"
	case "components/titanx/install":
		kind = "titanx"
	}
	if kind == "" && !s.updateReady(w, r) {
		return true
	}
	if kind == "" && (!s.current(r, p) || !s.localPackageRequest(r, p)) {
		failure(w, 403, "请在控制机本机的 DeckLab 网页更新", "")
		return true
	}
	if e := svc.Request(r.Context(), kind, version); e != nil {
		updateSubmissionError(w, e)
		return true
	}
	reply(w, 200, object{"ok": true, "state": "install-started"})
	return true
}

// This preview is advisory. The updater must acquire a fresh exclusive lease
// after verification even when the preview reports that the station is idle.
func (s *Server) updateReady(w http.ResponseWriter, r *http.Request) bool {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if s.cfg.Backend != nil {
		m, status, err := s.cfg.Backend.query(ctx, "/api/settings-health", url.Values{"check_update": {"1"}}, ownerHeaders())
		if err == nil && status == 200 && m["ok"] == true && m["update_ready"] == true {
			return true
		}
		if err == nil && status == 423 {
			blocker := stationupdate.UpdateBlocker(m)
			data := object{"ok": false, "error": blocker.Error()}
			if blocker.TaskID != "" {
				data["blocking_task_id"] = blocker.TaskID
			}
			reply(w, 423, data)
			return false
		}
	}
	failure(w, 423, "暂时无法确认工位空闲，请检查采集器状态后再更新", "")
	return false
}
