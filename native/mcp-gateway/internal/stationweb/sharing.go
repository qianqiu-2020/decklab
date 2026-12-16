//go:build decklab_registry_slice

package stationweb

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationaccess"
)

func str(p object, k string) string { v, _ := p[k].(string); return v }
func has(p object, k string) bool   { _, ok := p[k]; return ok }
func strField(p object, k string, max int) bool {
	v, ok := p[k].(string)
	return !has(p, k) || ok && utf8.RuneCountInString(v) <= max
}

var grantID = regexp.MustCompile(`^[0-9a-f]{16}$`)

func (s *Server) mayDelegate(p principal) bool {
	return p.owner || p.member != nil && p.member.Delegate || p.share != "" && !s.cfg.RequireLogin
}

func (s *Server) members(w http.ResponseWriter, r *http.Request, p principal, m object) {
	if !p.owner || s.admin() == "" {
		failure(w, 403, "工位管理员可在启用访问密码后管理协作", "")
		return
	}
	store, ctx := s.cfg.Store, r.Context()
	if r.Method == "POST" {
		if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
			failure(w, 403, "请在同一工位页面管理协作", "")
			return
		}
		action, role := str(m, "action"), str(m, "role")
		delegate, ok := m["delegate"].(bool)
		if !ok && has(m, "delegate") {
			failure(w, 400, "请选择有效的协作角色", "")
			return
		}
		switch action {
		case "invite":
			if !ok {
				delegate = role == "operator" || role == "maintainer"
			}
			ttl := s.cfg.ShareSeconds
			if has(m, "ttl") {
				n, _ := m["ttl"].(json.Number)
				ttl, _ = n.Int64()
			}
			token, member, e := store.Invite(ctx, str(m, "name"), role, delegate, ttl)
			if e != nil {
				failure(w, 400, "请核对邀请名称、权限和有效期", "")
				return
			}
			reply(w, 201, object{"path": "/share/" + token, "member": member})
			return
		case "update", "revoke":
			member := stationaccess.Member{ID: str(m, "id"), Name: str(m, "name"), Role: role, Delegate: delegate}
			ok, e := store.Change(ctx, member, action == "revoke")
			if e != nil {
				failure(w, 400, "请核对协作名称与权限", "")
				return
			}
			if !ok {
				failure(w, 404, "邀请不存在或已失效", "")
				return
			}
			s.notify()
		default:
			failure(w, 400, "无效的协作操作", "")
			return
		}
	}
	rows, e := store.Members(ctx)
	if e != nil {
		backendError(w)
		return
	}
	reply(w, 200, object{"members": rows})
}

func (s *Server) live(ctx context.Context, key, conn, serial string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	result, status, e := s.cfg.Backend.query(ctx, "/api/devices", nil, nil)
	rows, ok := result["devices"].([]any)
	if e != nil || !ok || status != 200 {
		return false, unavailable
	}
	for _, v := range rows {
		row, _ := v.(object)
		if row["key"] == key && row["connection_id"] == conn && row["alive"] == true {
			identified := row["serial"] == serial && row["management_mode"] != "port" && row["needs_provisioning"] != true &&
				row["registry_degraded"] != true && result["registry_degraded"] != true
			return serial == "" || identified, nil
		}
	}
	return false, nil
}

func (s *Server) share(w http.ResponseWriter, r *http.Request, p principal, path string, m object) {
	if path == "collaborators" {
		s.members(w, r, p, m)
		return
	}
	if path == "access-password" {
		if s.cfg.RequireLogin || !direct(r) || !p.owner || !s.sameOrigin(r) {
			failure(w, 403, "请在控制机的本机地址复制访问密码", "")
			return
		}
		media, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";")
		if len(m) != 0 || !strings.EqualFold(strings.TrimSpace(media), "application/json") {
			failure(w, 400, "无效的访问密码请求", "")
			return
		}
		if s.admin() == "" {
			failure(w, 409, "当前工位未设置访问密码", "")
			return
		}
		reply(w, 200, object{"password": s.admin()})
		return
	}
	if path == "share-link" {
		if !p.owner {
			failure(w, 403, "只有主访问凭证可以创建分享链接", "")
			return
		}
		if s.admin() == "" {
			failure(w, 400, "当前服务未启用密码", "")
			return
		}
		reply(w, 200, object{"path": "/share/" + newShare(s.admin(), s.cfg.ShareSeconds), "expires_in": s.cfg.ShareSeconds})
		return
	}
	if !s.mayDelegate(p) || r.Method == "POST" && r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		failure(w, 403, "需要有效的网页访问凭证才能管理 Agent 授权", "")
		return
	}
	store, ctx := s.cfg.Store, r.Context()
	var issuer *string
	if p.member != nil {
		issuer = &p.member.ID
	}
	switch path {
	case "agent-grants":
		grants, e := store.List(ctx, issuer)
		if e != nil {
			backendError(w)
			return
		}
		reply(w, 200, object{"grants": grants})
	case "agent-share":
		req := stationaccess.GrantRequest{Scope: str(m, "scope"), Serial: str(m, "serial"), Key: str(m, "key"), Connection: str(m, "connection_id"), Name: str(m, "name"), Role: str(m, "role")}
		if !strField(m, "serial", 128) || !strField(m, "name", 4096) || !strField(m, "role", 32) {
			failure(w, 400, "无效的授权请求", "")
			return
		}
		debug := req.Scope == stationaccess.CaseScope && req.Role == stationaccess.CaseDebugRole
		if !debug && (has(m, "case_code") || has(m, "pc_script_sha256")) {
			failure(w, 400, "用例编号和脚本确认只适用于单板调试", "")
			return
		}
		if req.Scope == stationaccess.CaseScope {
			if !p.owner || !p.session || s.admin() == "" || !s.secure(r) || r.Header.Get("Sec-Fetch-Site") != "" && r.Header.Get("Sec-Fetch-Site") != "same-origin" {
				failure(w, 403, "请用主用户登录工位 HTTPS 页面后授权编写用例", "")
				return
			}
			ttl := int64(stationaccess.CaseTTL)
			req.TTL = &ttl
		}
		serial := ""
		if debug {
			if m["confirmed"] != true || req.Serial == "" || !strField(m, "case_code", 100) || !strField(m, "pc_script_sha256", 64) {
				failure(w, 400, "请选择一块已识别板卡并确认调试范围", "")
				return
			}
			req.CaseCode, req.PCScriptSHA256 = str(m, "case_code"), str(m, "pc_script_sha256")
			serial = req.Serial
		}
		if req.Scope == "connection" || debug {
			if req.Key == "" || req.Connection == "" || !strField(m, "key", 256) || !strField(m, "connection_id", 80) {
				failure(w, 400, "当前连接需要有效的 key 和 connection_id", "")
				return
			}
			ok, e := s.live(ctx, req.Key, req.Connection, serial)
			if e != nil {
				backendError(w)
				return
			}
			if !ok {
				failure(w, 409, "设备连接已变化或未在线，请刷新后重新授权", "")
				return
			}
		}
		if debug {
			// Issuance requires this live connection. A verification can reboot
			// the board, so further operations follow only the same serial.
			req.Key, req.Connection = "", ""
		}
		if issuer != nil {
			req.Issuer = *issuer
		} else if s.cfg.RequireLogin && req.Role == "" {
			req.Role = "operator"
		}
		if !s.current(r, p) {
			s.unauthorized(w, r)
			return
		}
		token, g, e := store.Issue(ctx, req)
		if errors.Is(e, stationaccess.ErrDenied) {
			failure(w, 403, "此角色超出当前授权范围", "")
			return
		}
		if e != nil {
			failure(w, 400, "请核对授权范围和角色", "")
			return
		}
		reply(w, 200, object{"token": token, "grant": g})
	case "agent-revoke":
		id := str(m, "id")
		if !grantID.MatchString(id) {
			failure(w, 400, "无效的授权 ID", "")
			return
		}
		g, e := store.Revoke(ctx, id, false, issuer)
		if errors.Is(e, stationaccess.ErrDenied) {
			failure(w, 404, "授权不存在", "")
			return
		}
		if e != nil {
			backendError(w)
			return
		}
		confirmed := g.Confirmed >= g.Generation
		if !confirmed {
			if receipt, err := s.cfg.Backend.Stop(ctx, g); err == nil {
				confirmed, _ = store.Confirm(ctx, g, receipt)
			}
			if !confirmed {
				s.notify()
			}
		}
		reply(w, 200, object{"ok": true, "id": g.ID, "revocation_generation": g.Generation, "sessions_closed": confirmed, "revocation_pending": !confirmed})
	}
}
