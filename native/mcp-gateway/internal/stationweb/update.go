//go:build decklab_registry_slice

package stationweb

import (
	"maps"
	"net/http"
	"path/filepath"
	"runtime"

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

func (s *Server) updateAccess(r *http.Request, p principal, result object) {
	svc := s.cfg.Updates
	if p.owner && direct(r) {
		maps.Copy(result, svc.Receipt(true))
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
		"install_package": available,
		"install_desktop": available && svc.Needed("desktop"),
		"install_titanx":  available && svc.Needed("titanx"),
	}
	m := object{"version": s.cfg.Version, "package_version": s.cfg.PackageVersion, "local_web_actions": actions}
	maps.Copy(m, svc.Receipt(false))
	return m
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
	if get {
		var m object
		var e error
		if n == "components/desktop" {
			m, e = svc.Desktop(r.Context(), r.URL.Query().Get("status") == "1", local && svc.Available())
		} else {
			m, e = svc.Check(r.Context(), local && svc.Available())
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
	version := str(payload, "version")
	if len(payload) != 1 || !stationrelease.ValidVersion(version) {
		failure(w, 400, "无效的安装器版本", "")
		return true
	}
	if !svc.Available() {
		failure(w, 403, "当前运行方式无法启动安装器", "")
		return true
	}
	kind := ""
	switch n {
	case "components/desktop/install":
		kind = "desktop"
	case "components/titanx/install":
		kind = "titanx"
	}
	if e := svc.Request(r.Context(), kind, version); e != nil {
		failure(w, 409, e.Error(), "")
		return true
	}
	reply(w, 200, object{"ok": true, "state": "install-started"})
	return true
}
