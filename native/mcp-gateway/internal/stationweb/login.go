//go:build decklab_registry_slice

package stationweb

import (
	"crypto/hmac"
	"crypto/rand"
	_ "embed"
	"encoding/base64"
	"errors"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/desktopentry"
	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationsettings"
)

func setupQuery(r *http.Request) string {
	switch s := r.URL.Query().Get("setup"); s {
	case "wiring", "workstation":
		return "?setup=" + s
	}
	return ""
}

//go:embed login.html
var loginHTML string

var loginTemplate = template.Must(template.New("browser").Funcs(template.FuncMap{
	"t": func(page object, zh, en string) string {
		if page["english"] == true {
			return en
		}
		return zh
	},
}).Parse(loginHTML))

// On a new origin, follow the same installation setting as the workbench
// before falling back to the browser language.
func (s *Server) loginEnglish(r *http.Request) bool {
	switch s.cfg.Language {
	case "zh-CN":
		return false
	case "en":
		return true
	}
	lang, _, _ := strings.Cut(r.Header.Get("Accept-Language"), ",")
	lang, _, _ = strings.Cut(lang, ";")
	lang = strings.ToLower(strings.TrimSpace(lang))
	return lang != "" && lang != "*" && lang != "zh" && !strings.HasPrefix(lang, "zh-")
}

func (s *Server) loginText(r *http.Request, zh, en string) string {
	if s.loginEnglish(r) {
		return en
	}
	return zh
}

func loginNonce() string {
	var key [18]byte
	rand.Read(key[:])
	return base64.RawURLEncoding.EncodeToString(key[:])
}

const loginPolicy = "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"

func (s *Server) firstLoginPage(w http.ResponseWriter, r *http.Request, sealed, challenge string) {
	nonce := loginNonce()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("Content-Security-Policy", loginPolicy+"; connect-src 'self'; script-src 'nonce-"+nonce+"'")
	managedMac := s.cfg.Settings != nil && s.cfg.Settings.MacPaths != nil && s.cfg.Settings.MacPaths.Managed
	loginTemplate.Execute(w, object{"managedMac": managedMac, "english": s.loginEnglish(r), "title": s.loginText(r, "在工位域名登录", "Sign in on the workstation domain"), "local": true, "first": true, "action": "/login?setup=wiring",
		"nonce": nonce, "sealed": sealed, "challenge": challenge})
}

func (s *Server) loginPage(w http.ResponseWriter, r *http.Request, setup bool, status int, message string) {
	title, hint, action := s.loginText(r, "管理员登录", "Administrator sign-in"), s.loginText(r, "使用这台 DeckLab 工位的网页密码。开发板和 SSH 账号单独设置。", "Use the web password for this DeckLab workstation. Board and SSH accounts are separate."), "/login"
	local := !setup || direct(r)
	if setup {
		title, action = s.loginText(r, "设置管理员密码", "Set an administrator password"), "/setup"
		hint = s.loginText(r, "这个密码用于管理这台 DeckLab 工位，不会修改开发板密码。登录后就可以连接串口看日志。", "This password manages the DeckLab workstation. Board passwords stay unchanged. After signing in, connect a serial port to view logs.")
		if !local {
			address := s.localOrigin(r, true) + "/"
			hint = s.loginText(r, "请在运行 DeckLab 的电脑打开 "+address+" 完成首次设置。", "On the computer running DeckLab, open "+address+" to finish setup.")
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Referrer-Policy", "same-origin")
	policy := loginPolicy
	var nonce string
	if local {
		nonce = loginNonce()
		policy += "; script-src 'nonce-" + nonce + "'"
	}
	w.Header().Set("Content-Security-Policy", policy)
	w.WriteHeader(status)
	// Posting to the current document preserves the browser-only log fragment
	// through failed logins and the final 303. Never accept a return URL.
	action += setupQuery(r)
	if r.URL.RequestURI() == action {
		action = ""
	}
	managedMac := s.cfg.Settings != nil && s.cfg.Settings.MacPaths != nil && s.cfg.Settings.MacPaths.Managed
	loginTemplate.Execute(w, object{"managedMac": managedMac, "english": s.loginEnglish(r), "title": title, "action": action, "hint": hint, "message": message, "local": local, "setup": setup, "nonce": nonce, "windows": runtime.GOOS == "windows", "macos": runtime.GOOS == "darwin", "desktopOpen": desktopentry.Script})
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
			s.loginPage(w, r, setup, 200, "")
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
		s.setupSessions.forget(cookie(r, admin))
		s.support.logout(cookie(r, admin))
		if direct(r) {
			setSetupPasswordCookie(w, "", -1)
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
	// HTML maxlength counts UTF-16 units. The server counts 256 Unicode
	// code points, which take up to 512 units and 3072 form-encoded bytes
	// per field. Setup carries the same value twice.
	b, e := readBody(r, 8192)
	fields, err := url.ParseQuery(string(b))
	media, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";")
	allowFill := path == "/setup" && fields.Get("fill") == "domain"
	if e != nil || err != nil || strings.TrimSpace(media) != "application/x-www-form-urlencoded" ||
		len(fields) > 2 && !(allowFill && len(fields) == 3) {
		s.loginPage(w, r, setup, 400, s.loginText(r, "无效的表单", "Invalid form. Please try again."))
		return
	}
	for _, vs := range fields {
		if len(vs) != 1 || !utf8.ValidString(vs[0]) {
			s.loginPage(w, r, setup, 400, s.loginText(r, "无效的表单", "Invalid form. Please try again."))
			return
		}
	}
	password := fields.Get("password")
	n := utf8.RuneCountInString(password)
	location := "/" + setupQuery(r)
	if path == "/setup" {
		if !stationsettings.ValidAdminPassword(password) || fields.Get("confirm") != password {
			s.loginPage(w, r, true, 400, s.loginText(r, "请两次填写相同的密码，长度为 12–256 个字符，不能全为空白或包含控制字符。", "Enter the same password twice. Use 12–256 characters, including a non-space character, with no control characters."))
			return
		}
		if e = s.initializePassword(password); e != nil {
			s.loginPage(w, r, true, 503, s.loginText(r, "无法保存登录状态，请稍后再试。", "Unable to save your sign-in. Please try again later."))
			return
		}
		s.activateSetupHTTPS()
		location = "/?setup=workstation"
	} else if password == "" || n > 256 || !hmac.Equal([]byte(s.admin()), []byte(password)) {
		s.loginPage(w, r, false, 401, s.loginText(r, "管理员密码不正确。", "Incorrect administrator password."))
		return
	} else if p.owner && p.session && s.secure(r) && location == "/?setup=wiring" {
		// The verified domain already holds the original session. Submit a
		// real login form without extending it or creating another grant.
		redirect(w, location)
		return
	}
	token, e := s.cfg.Store.OpenAdmin(r.Context(), password)
	if e != nil {
		s.loginPage(w, r, false, 503, s.loginText(r, "无法保存登录状态，请稍后再试。", "Unable to save your sign-in. Please try again later."))
		return
	}
	s.setCookie(w, r, admin, token, stationaccess.AdminSessionSeconds)
	if path == "/setup" && !s.secure(r) && s.setupSource("http://"+r.Host) && privateHeaders(r) {
		if !allowFill {
			password = ""
		}
		s.setupSessions.remember(w, "http://"+r.Host, token, password)
	}
	redirect(w, location)
}
