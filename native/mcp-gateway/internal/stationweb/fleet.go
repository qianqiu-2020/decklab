//go:build decklab_registry_slice

package stationweb

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"decklab/mcp-gateway/internal/hostnetwork"
	"decklab/mcp-gateway/internal/stationfleet"
)

func OpenFleet(ctx context.Context, base, root string, cfg Config) (*stationfleet.Node, error) {
	public, err := hostnetwork.HTTPSOrigin(cfg.PublicOrigin)
	if err != nil {
		return nil, err
	}
	if cfg.Backend == nil {
		return nil, unavailable
	}
	n, err := stationfleet.Open(ctx, base, root, cfg.Version, public, cfg.Backend.fleet)
	if err == nil && cfg.HTTPS["state"] == "active" {
		// The primary listener uses an explicitly supplied key pair.
		n.SetTLSMode("provided", "")
	}
	return n, err
}

// The link adds its own backend credential. No public headers, center
// credential or arbitrary route can be forwarded by a mailbox command.
func (l *Link) fleet(ctx context.Context, route, actor string, query, body object) (object, int, error) {
	q := url.Values{}
	for k, value := range query {
		q.Set(k, fmt.Sprint(value))
	}
	h := http.Header{}
	h.Set("X-DeckLab-Fleet", "1")
	h.Set("X-DeckLab-Actor", actor)
	if actor != "fleet/inventory" && (one(route, "flash-capabilities", "flash-plan", "flash-selection", "flash-discover") || route == "task-start" && one(str(body, "kind"), "flash", "hardware-enter-download")) {
		h.Set("X-DeckLab-Flash-Maintainer", "1")
	}
	method := "GET"
	var raw []byte
	var err error
	if body != nil {
		method = "POST"
		body["actor"] = actor
		raw, err = json.Marshal(body)
		if err != nil {
			return nil, 0, err
		}
	}
	resp, err := l.send(ctx, method, "/api/"+route, q, h, raw)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	result, err := readObject(resp.Body, 8<<20)
	return result, resp.StatusCode, err
}

func fleetLeaseProblem(err error) *problem {
	var e *stationfleet.Error
	if errors.As(err, &e) {
		return &problem{e.Status, e.Message, e.Code}
	}
	return nil
}
func fleetBody(w http.ResponseWriter, r *http.Request, limit int64) object {
	if !mediaJSON(r) {
		failure(w, 415, "需要 JSON 请求", "")
		return nil
	}
	if r.ContentLength > limit {
		failure(w, 413, "请求内容过长", "")
		return nil
	}
	raw, err := readBody(r, limit)
	if err != nil {
		failure(w, 400, "bad content length", "")
		return nil
	}
	body, err := decode(raw)
	if err != nil {
		failure(w, 400, "无效的 JSON 请求", "")
		return nil
	}
	return body
}
func (s *Server) fleetSettings(w http.ResponseWriter, r *http.Request, p principal) {
	auth := r.Header.Get("Authorization")
	local, secure := direct(r) && privateHeaders(r), s.secure(r)
	owner := p.owner
	if s.cfg.RequireLogin {
		owner = owner && s.admin() != ""
	} else if auth != "" {
		owner = owner && s.admin() != ""
		if owner && !secure && !local {
			failure(w, 403, "工位未确认此连接使用 HTTPS。请使用工位本机地址，或检查工位的 HTTPS 入口配置。", "")
			return
		}
	} else {
		owner = owner && s.shareCookie(r) == "" && privateStationRequest(r, s.cfg.Agent.Base)
	}
	if !owner {
		failure(w, 403, "请从工位本机或已认证的 HTTPS 管理页面设置资源共享", "")
		return
	}
	node := s.cfg.Fleet
	if node == nil {
		failure(w, 503, "此节点未运行工位注册服务", "")
		return
	}
	var state object
	var err error
	if r.Method == "GET" {
		state, err = node.Snapshot(r.Context())
		if err == nil {
			state["certificate_status"] = s.httpsStatus()["certificate_status"]
		}
	} else {
		bearer := strings.HasPrefix(auth, "Bearer ")
		if r.Header.Get("Sec-Fetch-Site") == "cross-site" || !(s.sameOrigin(r) || len(r.Header.Values("Origin")) == 0 && bearer) {
			failure(w, 403, "请从当前工位页面提交共享设置", "")
			return
		}
		body := fleetBody(w, r, 65536)
		if body == nil {
			return
		}
		if bearer && body["actor"] == "web" {
			delete(body, "actor")
		}
		if body["action"] == "self-enroll" && !local && !secure {
			failure(w, 403, "请在工位本机或已认证的 HTTPS 页面登记工位", "")
			return
		}
		state, err = node.Apply(r.Context(), body)
		if node.RetiredDomain(r.Host) {
			s.clearRetiredCookies(w, r)
			if err == nil {
				state["station_origin_retired"] = true
			}
		}
	}
	if err != nil {
		if e := fleetLeaseProblem(err); e != nil {
			failure(w, e.status, e.message, "")
		} else {
			failure(w, 503, "无法读取或保存工位注册信息", "")
		}
		return
	}
	reply(w, 200, state)
}

func (s *Server) retiredRequest(r *http.Request) bool {
	n := s.cfg.Fleet
	return n != nil && (n.RetiredDomain(r.Host) || r.TLS != nil && r.TLS.ServerName != "" && n.RetiredDomain(r.TLS.ServerName))
}

// Only remove cookies on the origin that is being retired. In particular,
// do not log the user out of the local setup session or a separate IP tab.
func (s *Server) clearRetiredCookies(w http.ResponseWriter, r *http.Request) {
	share := s.cookieName(r, "share")
	for _, name := range []string{s.cookieName(r, "admin"), share, strings.Replace(share, "decklab_", "seriald_", 1), fleetCookie} {
		if cookie(r, name) != "" {
			s.setCookie(w, r, name, "", -1)
		}
	}
}

func (s *Server) fleetExchange(w http.ResponseWriter, r *http.Request) {
	node := s.cfg.Fleet
	origin, err := hostnetwork.HTTPSOrigin("https://" + r.Host)
	if err != nil || origin == "" || !s.secure(r) {
		failure(w, 403, "请通过工位的 HTTPS 入口打开维护链接", "maintenance-requires-https")
		return
	}
	if node == nil || origin != node.PublicOrigin() {
		failure(w, 403, "当前地址与工位登记的维护地址不一致，请从中心重新打开", "maintenance-address-mismatch")
		return
	}
	if r.Method == "GET" {
		var key [18]byte
		rand.Read(key[:])
		nonce := base64.RawURLEncoding.EncodeToString(key[:])
		page := strings.ReplaceAll(maintenancePage, "SCRIPT_NONCE", nonce)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Length", strconv.Itoa(len(page)))
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'nonce-"+nonce+"'; style-src 'nonce-"+nonce+"'; connect-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'")
		w.Write([]byte(page))
		return
	}
	if len(r.Header.Values("Origin")) > 0 && !s.sameOrigin(r) || one(r.Header.Get("Sec-Fetch-Site"), "cross-site", "same-site") {
		failure(w, 403, "请在当前工位打开维护链接", "")
		return
	}
	if s.admin() == "" || s.cfg.Store == nil {
		failure(w, 403, "工位管理员需先配置访问密码", "")
		return
	}
	m := fleetBody(w, r, 8192)
	if m == nil {
		return
	}
	purpose := str(m, "purpose")
	if len(m) != 2 || !has(m, "ticket") || !one(purpose, "mcp", "web") {
		failure(w, 400, "无效的维护授权请求", "")
		return
	}
	if purpose == "web" && !s.sameOrigin(r) {
		failure(w, 403, "请在当前工位打开维护链接", "")
		return
	}
	if purpose == "mcp" && s.cfg.MCP == nil {
		failure(w, 503, "该工位的 MCP 服务尚未启用", "")
		return
	}
	token, grant, err := node.Redeem(r.Context(), str(m, "ticket"), purpose, origin, s.cfg.Store)
	if err != nil {
		if e := fleetLeaseProblem(err); e != nil {
			failure(w, e.status, e.message, e.code)
		} else {
			failure(w, 503, "暂时无法兑换维护票据，请回中心重新获取", "")
		}
		return
	}
	if purpose == "mcp" {
		reply(w, 200, object{"url": origin + "/mcp", "token": token, "serial": grant.Serial, "expires": grant.Expires, "role": grant.Role})
		return
	}
	s.setCookie(w, r, fleetCookie, token, int(stationfleet.SessionSeconds))
	serial := strings.ReplaceAll(url.QueryEscape(grant.Serial), "+", "%20")
	reply(w, 200, object{"url": "/#device=" + serial, "serial": grant.Serial, "expires": grant.Expires})
}

func (s *Server) defaultHTTPS(r *http.Request) string {
	if s.secure(r) || (s.cfg.RequireLogin && s.admin() == "") {
		return ""
	}
	origins := s.navigationOrigins()
	if len(origins) == 0 {
		return ""
	}
	if direct(r) {
		// A retained certificate can be ready before the setup POST returns.
		// Let the authenticated guide verify the destination and carry the
		// session across, instead of losing it to a cross-origin redirect.
		if (setupQuery(r) == "?setup=workstation" || s.setupSessions.waiting(cookie(r, s.cookieName(r, "admin")))) && s.canContinueSetup(r, s.resolve(r)) {
			return ""
		}
		return stationfleet.PreferredOrigin(origins, "")
	}
	local, ok := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr)
	parsed, err := url.Parse("http://" + r.Host)
	if !ok || local == nil || err != nil || parsed.User != nil || parsed.Path != "" || !local.IP.Equal(net.ParseIP(parsed.Hostname())) {
		return ""
	}
	port := parsed.Port()
	if port == "" {
		port = "80"
	}
	if port != strconv.Itoa(local.Port) {
		return ""
	}
	return stationfleet.PreferredOrigin(origins, local.IP.String())
}

const maintenancePage = `<!doctype html>
<html lang="zh-CN"><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>DeckLab · 板卡维护</title>
<style nonce="SCRIPT_NONCE">
body {margin: 0; min-height: 100dvh; display: grid; place-items: center; background: #eef2f8;
color: #17253a; font: 16px/1.5 system-ui, sans-serif}
main {width: min(34rem, calc(100% - 3rem)); background: white; border: 1px solid #d5deea;
padding: 1.5rem; border-radius: .7rem; box-sizing: border-box}
label {display: block; margin: .75rem 0} input {width: 100%; box-sizing: border-box; padding: .45rem}
</style>
<main><h1>板卡维护</h1><p id="status" role="status">正在核对维护权限…</p>
<section id="credentials" hidden>
<label>MCP 地址<input id="url" readonly></label>
<label>Bearer 令牌<input id="token" readonly></label>
<button type="button" id="copy">复制连接配置</button>
</section></main>
<script nonce="SCRIPT_NONCE">
const status = document.querySelector('#status');
const query = new URLSearchParams(location.hash.slice(1));
history.replaceState(null, '', location.pathname);
const ticket = query.get('ticket');
const purpose = query.get('purpose');
async function exchange() {
  if (!ticket || !['web', 'mcp'].includes(purpose)) throw new Error('请从中心获取板卡维护链接。');
  const response = await fetch(location.pathname, {method:'POST', cache:'no-store',
    headers:{'Content-Type':'application/json'}, body:JSON.stringify({ticket,purpose})});
  const reply = await response.json();
  if (!response.ok) throw new Error(reply.error);
  if (purpose === 'web') { location.replace(reply.url); return; }
  status.textContent = '已获得 ' + reply.serial + ' 的 MCP 维护权限，有效至 ' +
    new Date(reply.expires * 1000).toLocaleTimeString() + '。';
  document.querySelector('#url').value = reply.url;
  document.querySelector('#token').value = reply.token;
  document.querySelector('#credentials').hidden = false;
  document.querySelector('#copy').addEventListener('click', async event => {
    await navigator.clipboard.writeText(JSON.stringify({url:reply.url,
      headers:{Authorization:'Bearer ' + reply.token}}, null, 2));
    event.target.textContent = '已复制';
  });
}
exchange().catch(error => { status.textContent = error.message || '无法获取维护权限。'; });
</script></html>
`
