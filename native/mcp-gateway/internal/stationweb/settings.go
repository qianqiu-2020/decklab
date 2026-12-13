//go:build decklab_registry_slice

package stationweb

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"time"

	"decklab/mcp-gateway/internal/stationsettings"
)

func (s *Server) settings(w http.ResponseWriter, r *http.Request, p principal, body object) {
	if !p.owner {
		failure(w, 403, "请先登录工位管理账号", "owner-sign-in-required")
		return
	}
	if r.Method == "POST" && !mediaJSON(r) {
		failure(w, 400, "需要 application/json 请求", "")
		return
	}
	if _, demo := s.cfg.Backend.transport.(demoTransport); demo && (r.URL.RawQuery != "" || r.Method != "GET" && !demoSettingsPreview(body)) {
		failure(w, 409, "demo configuration is read-only", "")
		return
	}
	q, e := url.ParseQuery(r.URL.RawQuery)
	if e != nil || len(q["target"]) > 1 || !one(q.Get("target"), "", "web", "backend") {
		failure(w, 400, "配置节点无效", "")
		return
	}
	svc := s.cfg.Settings
	if svc == nil {
		failure(w, 503, "当前运行方式未启用系统配置", "")
		return
	}
	remote := svc.Environment()["BACKEND_URL"] != ""
	if s.titanxSettings(w, r, body, remote || q.Get("target") == "backend") {
		return
	}
	if q.Get("target") == "backend" {
		if !remote {
			failure(w, 409, "当前没有配置远程后端", "")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		var data []byte
		if body != nil {
			data, e = json.Marshal(body)
			if e != nil {
				failure(w, 400, "配置请求无效", "")
				return
			}
		}
		res, e := s.cfg.Backend.send(ctx, r.Method, "/api/backend-settings", nil, ownerHeaders(), data)
		if e != nil {
			backendError(w)
			return
		}
		defer res.Body.Close()
		result, e := readObject(res.Body, 32<<20)
		if e != nil {
			backendError(w)
			return
		}
		reply(w, res.StatusCode, result)
		return
	}
	policy := stationsettings.Policy{Private: (s.admin() != "" || direct(r)) && (r.Header.Get("Authorization") != "" || s.shareCookie(r) == ""), RequireLogin: s.cfg.RequireLogin, Prepare: s.prepareSettings}
	if remote {
		policy.Role = "web"
	}
	status, data, after := svc.Request(r.Context(), body, policy)
	if body == nil && status == 200 {
		data["local_password_copy_available"] = !s.cfg.RequireLogin && s.admin() != "" && direct(r)
		if !remote {
			ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
			defer cancel()
			health, code, e := s.cfg.Backend.query(ctx, "/api/settings-health", nil, ownerHeaders())
			data["k3_usb_speed_supported"] = e == nil && code == 200 && health["k3_usb_speed_supported"] == true
			if e == nil && code == 200 && health["restarting"] == false && health["revision"] == svc.Revision() && health["wiring_revision"] == data["revision"] {
				data["active_revision"] = data["revision"]
			}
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
