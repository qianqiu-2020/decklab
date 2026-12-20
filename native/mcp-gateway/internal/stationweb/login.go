//go:build decklab_registry_slice

package stationweb

import (
	"crypto/hmac"
	"errors"
	"html/template"
	"io"
	"net"
	"net/http"
	"net/url"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationaccess"
)

func setupQuery(r *http.Request) string {
	switch s := r.URL.Query().Get("setup"); s {
	case "wiring", "workstation":
		return "?setup=" + s
	}
	return ""
}

var loginTemplate = template.Must(template.New("browser").Parse(`<!doctype html><html lang="zh-CN"><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1"><title>DeckLab · {{.title}}</title>
<style>
*{box-sizing:border-box}body{margin:0;min-height:100dvh;display:grid;place-items:center;padding:24px;
font:16px/1.55 system-ui,sans-serif;background:#eef2f8;color:#17253a}main{width:min(100%,420px);
padding:30px;background:#fff;border:1px solid #d5deea;border-radius:12px}h1{font-size:24px;margin:0 0 12px}
p{color:#45566e}label{display:block;margin:16px 0}input,button{display:block;font:inherit;width:100%;
padding:10px 12px;margin-top:6px;border:1px solid #a9b8ce;border-radius:7px}button{background:#214f80;
color:white;border-color:#214f80;cursor:pointer}[role=alert]{color:#a22430}
</style><main><h1>DeckLab · {{.title}}</h1><p>{{.hint}}</p>
{{if .message}}<p role="alert">{{.message}}</p>{{end}}
{{if .local}}<form method="post"{{if .action}} action="{{.action}}"{{end}}><label>管理员密码<input name="password" type="password"
autocomplete="{{if .setup}}new-password{{else}}current-password{{end}}" required {{if .setup}}minlength="12" {{end}}maxlength="256" autofocus></label>
{{if .setup}}<label>确认密码<input name="confirm" type="password" autocomplete="new-password" required minlength="12" maxlength="256"></label>{{end}}
<button>{{if .setup}}设置密码并登录{{else}}登录{{end}}</button></form>{{end}}</main></html>`))

func loginPage(w http.ResponseWriter, r *http.Request, setup bool, status int, message string) {
	title, hint, action := "管理员登录", "", "/login"
	local := !setup || direct(r)
	if setup {
		title, action = "设置管理员密码", "/setup"
		hint = "至少 12 个字符。设置后可以在局域网使用此密码登录。"
		if runtime.GOOS == "windows" {
			hint = "至少 12 个字符。如需局域网访问，请在设置密码后重启 DeckLab，使监听配置生效。"
		}
		if !local {
			port := "8898"
			if addr, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok {
				_, port, _ = net.SplitHostPort(addr.String())
			}
			hint = "请在运行 DeckLab 的电脑打开 http://127.0.0.1:" + port + "/ 完成首次设置。"
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'")
	w.WriteHeader(status)
	// Posting to the current document preserves the browser-only log fragment
	// through failed logins and the final 303. Never accept a return URL.
	action += setupQuery(r)
	if r.URL.RequestURI() == action {
		action = ""
	}
	loginTemplate.Execute(w, object{"title": title, "action": action, "hint": hint, "message": message, "local": local, "setup": setup})
}
func redirect(w http.ResponseWriter, path string) {
	w.Header().Set("Location", path)
	w.Header().Set("Content-Length", "0")
	w.WriteHeader(http.StatusSeeOther)
}
func (s *Server) setCookie(w http.ResponseWriter, r *http.Request, name, token string, seconds int) {
	mode := http.SameSiteStrictMode
	if strings.HasSuffix(name, "_share") {
		mode = http.SameSiteLaxMode
	}
	http.SetCookie(w, &http.Cookie{Name: name, Value: token, Secure: s.secure(r), MaxAge: seconds, HttpOnly: true, Path: "/", SameSite: mode})
}

func (s *Server) accept(w http.ResponseWriter, r *http.Request, value string) {
	expires := validShare(s.admin(), value)
	if strings.HasPrefix(value, "member-") && s.admin() != "" {
		if m, e := s.cfg.Store.Member(r.Context(), value); e == nil {
			expires = m.Expires
		}
	}
	ttl := expires - time.Now().Unix()
	if ttl <= 0 {
		failure(w, 403, "分享链接无效或已过期", "")
		return
	}
	s.setCookie(w, r, s.cookieName(r, "share"), value, int(ttl))
	redirect(w, "/")
}

func readBody(r *http.Request, max int64) ([]byte, error) {
	if len(r.TransferEncoding) != 0 || r.ContentLength < 0 || r.ContentLength > max {
		return nil, errors.New("bad content length")
	}
	if r.ContentLength == 0 {
		return nil, nil
	}
	data, e := io.ReadAll(io.LimitReader(r.Body, max+1))
	if e != nil || int64(len(data)) != r.ContentLength {
		return nil, errors.New("incomplete request")
	}
	return data, nil
}

func (s *Server) initializePassword(password string) error {
	s.passwordMu.Lock()
	defer s.passwordMu.Unlock()
	if s.password != "" || s.cfg.SavePassword == nil {
		return errors.New("administrator already configured or settings unavailable")
	}
	if err := s.cfg.SavePassword(password); err != nil {
		return err
	}
	s.password = password
	return nil
}

func (s *Server) login(w http.ResponseWriter, r *http.Request, p principal) {
	setup := s.cfg.RequireLogin && s.admin() == ""
	path := r.URL.Path
	if r.Method == "GET" {
		if path == "/manage" {
			if p.owner {
				redirect(w, "/?manage=1")
			} else if setup {
				redirect(w, "/setup")
			} else if s.cfg.RequireLogin {
				redirect(w, "/login")
			} else {
				s.unauthorized(w, r)
			}
		} else if p.owner && s.admin() != "" {
			redirect(w, "/"+setupQuery(r))
		} else {
			loginPage(w, r, setup, 200, "")
		}
		return
	}
	if !s.sameOrigin(r) {
		failure(w, 403, "请从工位登录页提交表单", "")
		return
	}
	admin := s.cookieName(r, "admin")
	if path == "/logout" {
		if err := s.cfg.Store.Logout(r.Context(), cookie(r, admin)); err != nil {
			failure(w, 503, "登录服务尚未就绪", "")
			return
		}
		s.setCookie(w, r, admin, "", -1)
		if s.secure(r) {
			s.setCookie(w, r, fleetCookie, "", -1)
		}
		redirect(w, "/login")
		return
	}
	if path == "/setup" && (!setup || !direct(r)) {
		failure(w, 403, "首次设置仅可在工位电脑进行", "")
		return
	}
	b, e := readBody(r, 4096)
	fields, err := url.ParseQuery(string(b))
	media, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";")
	if e != nil || err != nil || strings.TrimSpace(media) != "application/x-www-form-urlencoded" || len(fields) > 2 {
		loginPage(w, r, setup, 400, "无效的表单")
		return
	}
	for _, vs := range fields {
		if len(vs) != 1 || !utf8.ValidString(vs[0]) {
			loginPage(w, r, setup, 400, "无效的表单")
			return
		}
	}
	password := fields.Get("password")
	n := utf8.RuneCountInString(password)
	location := "/" + setupQuery(r)
	if path == "/setup" {
		if n < 12 || n > 256 || strings.TrimSpace(password) == "" || fields.Get("confirm") != password || strings.IndexFunc(password, func(r rune) bool { return r < 32 }) >= 0 {
			loginPage(w, r, true, 400, "请填写一致的密码，两次均至少 12 个字符。")
			return
		}
		if e = s.initializePassword(password); e != nil {
			loginPage(w, r, true, 503, "无法保存登录状态，请稍后再试。")
			return
		}
		location = "/?setup=workstation"
	} else if password == "" || n > 256 || !hmac.Equal([]byte(s.admin()), []byte(password)) {
		loginPage(w, r, false, 401, "管理员密码不正确。")
		return
	}
	token, e := s.cfg.Store.OpenAdmin(r.Context(), password)
	if e != nil {
		loginPage(w, r, false, 503, "无法保存登录状态，请稍后再试。")
		return
	}
	s.setCookie(w, r, admin, token, stationaccess.AdminSessionSeconds)
	redirect(w, location)
}
