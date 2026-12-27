//go:build decklab_registry_slice

package stationweb

import (
	"context"
	"net/http"
	"net/url"
	"time"

	"decklab/mcp-gateway/internal/stationsettings"
)

func (s *Server) settings(w http.ResponseWriter, r *http.Request, p principal, body object) {
	if !p.owner && (!p.allMaintainer() || r.Method != "POST" || r.URL.RawQuery != "" || !titanxBoardAction(body) || !s.current(r, p)) {
		failure(w, 403, "请先登录工位管理账号", "owner-sign-in-required")
		return
	}
	if r.Method == "POST" && !mediaJSON(r) {
		failure(w, 400, "需要 application/json 请求", "")
		return
	}
	q, e := url.ParseQuery(r.URL.RawQuery)
	if e != nil || q.Has("target") || has(body, "target") {
		failure(w, 400, "配置请求参数无效", "")
		return
	}
	if _, demo := s.cfg.Backend.transport.(demoTransport); demo && (r.URL.RawQuery != "" || r.Method != "GET" && !demoSettingsPreview(body)) {
		failure(w, 409, "demo configuration is read-only", "")
		return
	}
	svc := s.cfg.Settings
	if svc == nil {
		failure(w, 503, "当前运行方式未启用系统配置", "")
		return
	}
	if s.titanxSettings(w, r, body, p.owner) {
		return
	}
	if !p.owner {
		failure(w, 403, "此授权不允许读写工位配置", "owner-sign-in-required")
		return
	}
	policy := stationsettings.Policy{Private: (s.admin() != "" || direct(r)) && (r.Header.Get("Authorization") != "" || s.shareCookie(r) == ""), RequireLogin: s.cfg.RequireLogin, Prepare: s.prepareSettings}
	status, data, after := svc.Request(r.Context(), body, policy)
	if body == nil && status == 200 {
		data["local_password_copy_available"] = !s.cfg.RequireLogin && s.admin() != "" && direct(r)
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		health, code, e := s.cfg.Backend.query(ctx, "/api/settings-health", nil, ownerHeaders())
		healthy := e == nil && code == 200
		data["k3_usb_speed_supported"] = healthy && health["k3_usb_speed_supported"] == true
		if supported, ok := health["image_rapidgzip_supported"].(bool); healthy && ok {
			data["image_rapidgzip_supported"] = supported
		} else if svc.MacPaths != nil {
			// Older clients assume rapidgzip when this flag is missing. Mac uses pgzip.
			data["image_rapidgzip_supported"] = false
		}
		if healthy && data["image_rapidgzip_supported"] == false && health["image_import_pipeline_supported"] == true {
			data["image_import_pipeline_supported"] = true
		}
		if healthy && health["restarting"] == false && health["revision"] == svc.Revision() && health["wiring_revision"] == data["revision"] {
			data["active_revision"] = data["revision"]
		}
	}
	reply(w, status, data)
	if after != nil {
		_ = http.NewResponseController(w).Flush()
		after()
	}
}
func ownerHeaders() http.Header {
	h := http.Header{}
	h.Set("X-DeckLab-Owner", "1")
	return h
}
