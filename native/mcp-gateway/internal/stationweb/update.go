//go:build decklab_registry_slice

package stationweb

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"decklab/mcp-gateway/internal/stationrelease"
	"decklab/mcp-gateway/internal/stationupdate"
)

func updateAssets(installation string) map[string]bool {
	var cache assetCache
	cache.init(installation)
	names := map[string]bool{}
	for key := range cache.allowed {
		if key != "/" && key != "/decklabctl.py" {
			names[strings.TrimPrefix(key, "/")] = true
		}
	}
	return names
}

func ConfigureUpdates(cfg *Config, installation, base string) {
	if runtime.GOOS == "linux" {
		// A selected Web process must still use the original immutable channel,
		// independent of the slot being tried or rolled back.
		installation = filepath.Clean(installation)
		if filepath.Base(installation) == "mcp-gateway" {
			installation = filepath.Dir(installation)
		}
		if filepath.Base(installation) == "web-runtime" && filepath.Dir(filepath.Dir(installation)) == "/var/lib/decklab-web-assets/slots" && updateToken.MatchString(filepath.Base(filepath.Dir(installation))) {
			installation = "/usr/lib/decklab"
		}
	}
	var required map[string]bool
	if packagedStatic(installation, cfg.StaticRoot) {
		required = updateAssets(cfg.StaticRoot)
	}
	cfg.Updates = stationupdate.New(installation, base, cfg.Version, required)
	cfg.Updates.Language = cfg.Language
	if active := cfg.Updates.StaticRoot(); active != "" {
		cfg.StaticRoot = active
	}
}
func RunUpdate(args []string, installation, base string, reload func(context.Context) (object, error)) error {
	if len(args) == 7 && args[0] == "update-web" && args[1] == "--verify-archive" && args[3] == "--sha256" && args[5] == "--installation" {
		result, e := stationupdate.VerifyWebArchive(args[6], args[2], args[4], updateAssets(installationStatic(args[6])))
		if e != nil {
			return e
		}
		return json.NewEncoder(os.Stdout).Encode(result)
	}
	if len(args) > 0 && one(args[0], "update-worker", "update-interrupted") {
		installation = "/usr/lib/decklab"
	}
	return stationupdate.Run(args, installation, base, updateAssets(installationStatic(installation)), reload)
}
func (s *Server) updateAccess(r *http.Request, p principal, result object) {
	svc := s.cfg.Updates
	result["web_component_version"] = svc.WebVersion()
	if p.owner && direct(r) {
		maps.Copy(result, svc.Receipt(true))
	}
}
func (s *Server) remoteCollector() bool {
	if s.cfg.Settings != nil {
		return s.cfg.Settings.Environment()["BACKEND_URL"] != ""
	}
	return s.cfg.Backend != nil && s.cfg.Backend.token != "" && runtime.GOOS != "windows"
}
func (s *Server) titanxInstallStatus(r *http.Request) object {
	svc := s.cfg.Updates
	if s.remoteCollector() || !svc.Needed("titanx") {
		return nil
	}
	local := direct(r) && svc.PackageAllowed()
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
	remote := s.remoteCollector()
	readiness := "unavailable"
	var rollback object
	if svc != nil && !remote {
		readiness = svc.WebStatus()
		if readiness == "ready" {
			rollback = svc.Rollback()
		}
	}
	pkg := svc.PackageAllowed()
	actions := object{"install_package": pkg, "update_web": readiness == "ready", "rollback_web": rollback != nil,
		"install_desktop": pkg && !remote && svc.Needed("desktop"), "install_titanx": pkg && !remote && svc.Needed("titanx")}
	m := object{"version": s.cfg.Version, "package_version": s.cfg.PackageVersion, "web_component_version": svc.WebVersion(), "web_update_status": readiness, "web_rollback_version": rollback["version"], "local_web_actions": actions}
	maps.Copy(m, svc.Receipt(false))
	return m
}

var updateToken = regexp.MustCompile("^[a-f0-9]{64}$")

func (s *Server) updateRequest(w http.ResponseWriter, r *http.Request, p principal, n string, payload object) bool {
	get := r.Method == "GET"
	if !(get && one(n, "update-status", "update-check", "components/desktop") || !get && one(n, "components/desktop/install", "components/titanx/install", "update-install") || n == "update-web-rollback") {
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
	remote := s.remoteCollector()
	if get && n != "update-web-rollback" {
		var m object
		var e error
		if n == "components/desktop" {
			if remote {
				failure(w, 409, "请在运行采集器的工位安装同版本桌面组件", "")
				return true
			}
			m, e = svc.Desktop(r.Context(), r.URL.Query().Get("status") == "1", local && svc.PackageAllowed())
		} else {
			web := local && !remote && svc.WebStatus() == "ready"
			m, e = svc.Check(r.Context(), local && svc.PackageAllowed(), web)
			if e == nil && svc.Platform == "windows" && local {
				m["web_update_status"] = svc.WebStatus()
			}
		}
		if e != nil {
			failure(w, 503, e.Error(), "")
		} else {
			reply(w, 200, m)
		}
		return true
	}
	if !local || !svc.Available() || !get && !s.sameOrigin(r) {
		failure(w, 403, "请在控制机本机的 DeckLab 网页更新", "")
		return true
	}
	if !get && (!mediaJSON(r) || r.ContentLength < 1 || r.ContentLength > 128) {
		failure(w, 400, "更新请求无效", "")
		return true
	}
	version := str(payload, "version")
	kind, token := "", ""
	if n == "update-web-rollback" {
		var offer object
		if !remote && svc.WebStatus() == "ready" {
			offer = svc.Rollback()
		}
		if get {
			if offer == nil {
				offer = object{}
			}
			reply(w, 200, offer)
			return true
		}
		token = str(payload, "token")
		if len(payload) != 1 || !updateToken.MatchString(token) {
			failure(w, 400, "无效的网页回滚请求", "")
			return true
		}
		if token != offer["token"] {
			failure(w, 409, "已选网页组件已变化，请刷新页面后重新检查", "")
			return true
		}
		version, kind = str(offer, "version"), "web-rollback"
	} else {
		web := n == "update-install" && len(payload) == 2 && payload["component"] == "web"
		if !stationrelease.ValidVersion(version) || !web && len(payload) != 1 {
			failure(w, 400, "无效的安装器版本", "")
			return true
		}
		switch {
		case web:
			kind = "web"
		case n == "components/desktop/install":
			kind = "desktop"
		case n == "components/titanx/install":
			kind = "titanx"
		}
		if !web && !svc.PackageAllowed() {
			failure(w, 403, "请在控制机桌面运行安装器", "")
			return true
		}
		if remote && kind != "" || web && svc.WebStatus() != "ready" {
			failure(w, 409, "当前工位不支持该组件更新", "")
			return true
		}
	}
	if e := svc.Request(r.Context(), kind, version, token); e != nil {
		failure(w, 409, e.Error(), "")
		return true
	}
	m := object{"ok": true, "state": "install-started"}
	if kind == "web" || kind == "web-rollback" {
		m["component"] = kind
	}
	if kind == "web-rollback" {
		m["version"] = version
	}
	reply(w, 200, m)
	return true
}

func installationStatic(root string) string {
	if runtime.GOOS == "windows" {
		return filepath.Join(root, "_internal")
	}
	return root
}
func packagedStatic(installation, static string) bool {
	if !filepath.IsAbs(installation) {
		return false
	}
	actual, want := filepath.Clean(static), filepath.Clean(installationStatic(installation))
	if runtime.GOOS == "windows" {
		return strings.EqualFold(actual, want)
	}
	return actual == want
}
func SelectedWebRuntime(installation, staticRoot, base, version string) (string, error) {
	if !packagedStatic(installation, staticRoot) {
		return "", nil
	}
	svc := stationupdate.New(installation, base, version, updateAssets(staticRoot))
	return svc.SelectedRuntime()
}
