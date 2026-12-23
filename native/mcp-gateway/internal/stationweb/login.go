//go:build decklab_registry_slice

package stationweb

import (
	"crypto/hmac"
	"crypto/rand"
	"encoding/base64"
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
	"decklab/mcp-gateway/internal/stationsettings"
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
label.reveal{display:flex;align-items:center;gap:8px;font-size:14px}label.reveal input{width:auto;margin:0}
button[disabled]{opacity:.6;cursor:wait}a{color:#214f80}a.skip{display:block;text-align:center;margin-top:16px}
small{display:block;color:#45566e;overflow-wrap:anywhere}[hidden]{display:none}
details{margin-top:16px;font-size:14px;color:#45566e}summary{cursor:pointer;color:#214f80}
details code{display:block;overflow-wrap:anywhere;margin-top:6px;padding:8px;font-size:13px;background:#eef2f8;border-radius:5px;user-select:all}
details code span{white-space:nowrap}
@media(max-width:420px){body{padding:12px}main{padding:18px}h1{font-size:21px}}
</style><main><h1>DeckLab · {{.title}}</h1>{{if .hint}}<p>{{.hint}}</p>{{end}}
{{if and .setup .local}}<small>请先保存好管理员密码。首次切到工位域名时，可以让浏览器再为该域名保存一次。</small>{{end}}
{{if .first}}<small id="destination"></small><p role="status" id="status">正在为这个域名填写密码…</p>{{end}}
{{if .message}}<p role="alert">{{.message}}</p>{{end}}
{{if .local}}<form method="post"{{if .action}} action="{{.action}}"{{end}}>
<label>管理员密码<input id="password" name="password" type="password"
autocomplete="{{if .setup}}new-password{{else}}current-password{{end}}" required {{if .setup}}minlength="12" {{end}}maxlength="512" {{if .first}}readonly{{else}}autofocus{{end}}></label>
{{if .setup}}<label>确认密码<input name="confirm" type="password" autocomplete="new-password" required minlength="12" maxlength="512"></label>
<label class="reveal"><input id="reveal" type="checkbox" autocomplete="off">显示密码，方便核对和保存</label>
<label class="reveal"><input name="fill" type="checkbox" value="domain" checked autocomplete="off">在已验证的工位域名自动填入一次（5 分钟内）</label>
<script nonce="{{.nonce}}">
const reveal = document.getElementById('reveal');
const fields = reveal.form.querySelectorAll('input[autocomplete="new-password"]');
function displayPassword(show) {
  reveal.checked = show;
  for (const field of fields) field.type = show ? 'text' : 'password';
}
reveal.addEventListener('change', () => displayPassword(reveal.checked));
reveal.form.addEventListener('submit', () => displayPassword(false));
window.addEventListener('pagehide', () => displayPassword(false));
window.addEventListener('blur', () => displayPassword(false));
</script>{{end}}
<button type="submit"{{if .first}} disabled{{end}}>{{if .setup}}设置密码并登录{{else if .first}}登录并继续{{else}}登录{{end}}</button></form>{{end}}
{{if .first}}
<a class="skip" href="/?setup=wiring">暂不保存，继续接线</a>
<script nonce="{{.nonce}}">
(async () => {
  const password = document.getElementById('password');
  const form = password.form;
  const status = document.getElementById('status');
  const button = form.querySelector('button');
  const controller = new AbortController();
  document.getElementById('destination').textContent = location.origin;
  const discard = () => {
    controller.abort();
    password.value = '';
    form.hidden = true;
    status.textContent = '本次自动填写已结束。你可以直接继续接线。';
  };
  window.addEventListener('pagehide', discard);
  const timeout = setTimeout(discard, 5000);
  try {
    // Reload and Back should never resubmit a consumed cross-origin ticket.
    history.replaceState(null, '', '/login?setup=wiring');
    const bytes = text => Uint8Array.from(atob(text), c => c.charCodeAt(0));
    if (!window.isSecureContext || !crypto.subtle || window.top !== window) throw new Error();
    const res = await fetch('/setup/https', {
      method: 'POST', mode: 'same-origin', credentials: 'same-origin', redirect: 'error',
      cache: 'no-store', signal: controller.signal, headers: {'Content-Type':'application/json'},
      body: JSON.stringify({challenge: {{.challenge}}})
    });
    if (!res.ok) throw new Error();
    const key = await crypto.subtle.importKey('raw', bytes((await res.json()).key), 'AES-GCM', false, ['decrypt']);
    const sealed = bytes({{.sealed}});
    const value = await crypto.subtle.decrypt({name:'AES-GCM',iv:sealed.subarray(0,12)}, key, sealed.subarray(12));
    if (controller.signal.aborted) return;
    password.value = new TextDecoder('utf-8', {fatal:true,ignoreBOM:true}).decode(value);
    new Uint8Array(value).fill(0);
    password.readOnly = false;
    button.disabled = false;
    button.focus();
    status.textContent = '密码已填好。点击「登录并继续」，在浏览器提示时选择「保存」。';
    setTimeout(discard, 120000);
  } catch (_) {
    discard();
  } finally {
    clearTimeout(timeout);
  }
})();
</script>
{{else if not .setup}}<details><summary>忘记管理员密码？</summary>
<p>若仍有已登录的管理员页面，可在「系统配置 → 访问与共享 → 网页登录」修改主访问密码，保存后点「重启并应用」。</p>
<p>若已无法登录，请联系工位管理员。等任务结束后，在运行 DeckLab 的电脑上逐条执行以下命令。</p>
{{if .windows}}<p>使用原 Windows 账户，在安装目录打开 PowerShell。确认工位停止后再重置。</p>
<code>.\decklab.exe station-stop</code>
<code>.\decklab-admin.cmd <span>reset-password --apply</span></code>
<p>按提示输入两次新密码，从开始菜单重新打开 DeckLab。</p>
{{else}}<p>Ubuntu 只需暂停网页服务。按提示输入两次新密码后恢复服务。</p>
<code>sudo systemctl stop decklab.service</code>
<code>sudo -u decklab decklab-admin <span>reset-password --apply</span></code>
<code>sudo systemctl start decklab.service</code>
{{end}}<p>密码输入时不显示。重置成功后，请用新密码重新登录。</p>
</details>{{end}}</main></html>`))

func loginNonce() string {
	var key [18]byte
	rand.Read(key[:])
	return base64.RawURLEncoding.EncodeToString(key[:])
}

const loginPolicy = "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"

func firstLoginPage(w http.ResponseWriter, sealed, challenge string) {
	nonce := loginNonce()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("Content-Security-Policy", loginPolicy+"; connect-src 'self'; script-src 'nonce-"+nonce+"'")
	loginTemplate.Execute(w, object{"title": "在工位域名登录", "local": true, "first": true, "action": "/login?setup=wiring",
		"nonce": nonce, "sealed": sealed, "challenge": challenge})
}

func loginPage(w http.ResponseWriter, r *http.Request, setup bool, status int, message string) {
	title, hint, action := "管理员登录", "", "/login"
	local := !setup || direct(r)
	if setup {
		title, action = "设置管理员密码", "/setup"
		hint = "请输入 12–256 个字符。设置后，向导会自动检查并切换到可用的工位 HTTPS 地址。"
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
	policy := loginPolicy
	var nonce string
	if setup && local {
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
	loginTemplate.Execute(w, object{"title": title, "action": action, "hint": hint, "message": message, "local": local, "setup": setup, "nonce": nonce, "windows": runtime.GOOS == "windows"})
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
		s.setupSessions.forget(cookie(r, admin))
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
		if !stationsettings.ValidAdminPassword(password) || fields.Get("confirm") != password {
			loginPage(w, r, true, 400, "请两次填写相同的密码，长度为 12–256 个字符，不能全为空白或包含控制字符。")
			return
		}
		if e = s.initializePassword(password); e != nil {
			loginPage(w, r, true, 503, "无法保存登录状态，请稍后再试。")
			return
		}
		s.activateSetupHTTPS()
		location = "/?setup=workstation"
	} else if password == "" || n > 256 || !hmac.Equal([]byte(s.admin()), []byte(password)) {
		loginPage(w, r, false, 401, "管理员密码不正确。")
		return
	} else if p.owner && p.session && s.secure(r) && location == "/?setup=wiring" {
		// The verified domain already holds the original session. Submit a
		// real login form without extending it or creating another grant.
		redirect(w, location)
		return
	}
	token, e := s.cfg.Store.OpenAdmin(r.Context(), password)
	if e != nil {
		loginPage(w, r, false, 503, "无法保存登录状态，请稍后再试。")
		return
	}
	s.setCookie(w, r, admin, token, stationaccess.AdminSessionSeconds)
	if allowFill && !s.secure(r) && s.setupSource("http://"+r.Host) && privateHeaders(r) {
		s.setupSessions.remember(w, "http://"+r.Host, token, password)
	}
	redirect(w, location)
}
