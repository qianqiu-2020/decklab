//go:build decklab_registry_slice

package stationweb

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type setupBrowser struct {
	s             *Server
	local, sealed *http.Cookie
}

func startSetupBrowser(t *testing.T, input string) setupBrowser {
	t.Helper()
	b := setupBrowser{s: fixture(t, nil, func(c *Config) {
		c.LocalPort, c.Password = 8898, ""
		c.SavePassword = func(string) error { return nil }
		c.HTTPS = object{"state": "active", "port": 8443}
		c.ManagedOrigins = []string{setupName, setupIP, "https://second.example.test:8443"}
	})}
	page := call(t, b.s, request("/setup", ""), 200)
	if !strings.Contains(page.Body.String(), `name="fill" type="checkbox" value="domain" checked`) {
		t.Fatal("missing first-login choice")
	}
	form := url.Values{"password": {input}, "confirm": {input}, "fill": {"domain"}}
	r := setupRequest("", form.Encode())
	r.URL.Path = "/setup"
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := call(t, b.s, r, 303)
	if w.Header().Get("Location") != "/?setup=workstation" || len(w.Result().Cookies()) != 2 {
		t.Fatal("missing setup continuation")
	}
	b.local, b.sealed = w.Result().Cookies()[0], w.Result().Cookies()[1]
	c := b.sealed
	if c.Name != setupPasswordCookie || c.Path != "/setup/https" || c.Domain != "" || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.MaxAge != b.local.MaxAge || c.MaxAge <= 300 || c.Value == "" || strings.Contains(c.Value, input) {
		t.Fatal("incorrect initial enrollment cookie")
	}
	return b
}

func (b setupBrowser) issue(t *testing.T, origin string) string {
	t.Helper()
	proof := str(output(t, call(t, b.s, setupRequest(origin, ""), 200)), "proof")
	data, _ := json.Marshal(object{"origin": origin, "proof": proof})
	r := setupRequest("", string(data))
	r.AddCookie(b.local)
	if b.sealed != nil {
		r.AddCookie(b.sealed)
	}
	w := call(t, b.s, r, 200)
	msg := output(t, w)
	if len(msg) != 1 || len(str(msg, "ticket")) != 43 || strings.Contains(w.Body.String(), b.s.admin()) {
		t.Fatal("local proof response")
	}
	if b.s.setupSessions.waiting(b.local.Value) && len(w.Result().Cookies()) != 0 {
		t.Fatal("discarded before HTTPS landing")
	}
	return str(msg, "ticket")
}

func setupKeyRequest(origin, challenge string, secure *http.Cookie) *http.Request {
	data, _ := json.Marshal(object{"challenge": challenge})
	r := setupRequest(origin, string(data))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", origin)
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	if secure != nil {
		r.AddCookie(secure)
	}
	return r
}

func (b setupBrowser) land(t *testing.T) (string, *http.Cookie) {
	t.Helper()
	ticket := b.issue(t, setupName)
	// A local browser only knows the ticket. It is not a key challenge.
	if b.s.setupSessions.unlock(setupName, b.local.Value, ticket) != "" {
		t.Fatal("ticket used in place of challenge")
	}
	w := call(t, b.s, setupRequest(setupName, "ticket="+ticket), 200)
	call(t, b.s, setupRequest(setupName, "ticket="+ticket), 403)
	body := w.Body.String()
	if w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Header().Get("Content-Security-Policy"), "connect-src 'self'") ||
		strings.Contains(body, b.s.admin()) || strings.Contains(body, ticket) || strings.Contains(body, b.local.Value) ||
		!strings.Contains(body, `action="/login?setup=wiring"`) || !strings.Contains(body, `autocomplete="current-password"`) ||
		!strings.Contains(body, `href="/?setup=wiring"`) {
		t.Fatal("unexpected first-login document")
	}
	c := regexp.MustCompile(`challenge: "([a-zA-Z0-9_-]{43})"`).FindStringSubmatch(body)
	envelope := regexp.MustCompile(`const sealed = bytes\(("[^"]+")\)`).FindStringSubmatch(body)
	var value string
	if len(c) != 2 || len(envelope) != 2 || json.Unmarshal([]byte(envelope[1]), &value) != nil || value != b.sealed.Value {
		t.Fatal("missing one-time form")
	}
	return c[1], w.Result().Cookies()[0]
}

func TestSetupPasswordFirstDomainOnly(t *testing.T) {
	for _, value := range []string{"\ufeff示例 <> & + % # 登录", strings.Repeat("🔑", 256)} {
		b := startSetupBrowser(t, value)
		challenge, secure := b.land(t)
		keyRequest := func() *http.Request { return setupKeyRequest(setupName, challenge, secure) }
		for _, change := range []func(*http.Request){
			func(r *http.Request) { r.Header.Del("Cookie") },
			func(r *http.Request) { r.Header.Set("Origin", setupLocal) },
			func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") },
			func(r *http.Request) { r.Header.Set("Authorization", "Bearer fixture") },
			func(r *http.Request) { r.Header.Set("X-Real-IP", "192.0.2.8") },
			func(r *http.Request) { r.URL.RawQuery = "again=1" },
		} {
			r := keyRequest()
			change(r)
			call(t, b.s, r, 403)
		}
		call(t, b.s, setupKeyRequest("https://second.example.test:8443", challenge, secure), 403)
		call(t, b.s, setupKeyRequest(setupName, strings.Repeat("x", 43), secure), 403)
		other, err := b.s.cfg.Store.OpenAdmin(t.Context(), value)
		if err != nil {
			t.Fatal(err)
		}
		call(t, b.s, setupKeyRequest(setupName, challenge, &http.Cookie{Name: secure.Name, Value: other}), 403)
		w := call(t, b.s, keyRequest(), 200)
		if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Access-Control-Allow-Origin") != "" || strings.Contains(w.Body.String(), value) || strings.Contains(w.Body.String(), b.sealed.Value) {
			t.Fatal("unexpected key response")
		}
		key, err := base64.StdEncoding.DecodeString(str(output(t, w), "key"))
		if err != nil || len(key) != 32 {
			t.Fatal("missing key")
		}
		data, err := base64.StdEncoding.DecodeString(b.sealed.Value)
		if err != nil || len(data) < 28 {
			t.Fatal("missing browser envelope")
		}
		block, _ := aes.NewCipher(key)
		box, _ := cipher.NewGCM(block)
		cleartext, err := box.Open(nil, data[:12], data[12:], nil)
		if err != nil || string(cleartext) != value {
			t.Fatal("form did not preserve typed input")
		}
		call(t, b.s, keyRequest(), 403)
		if b.s.setupSessions.first != nil {
			t.Fatal("key retained")
		}
		login := func(password string) *http.Request {
			r := setupRequest(setupName, url.Values{"password": {password}}.Encode())
			r.URL.Path, r.URL.RawQuery = "/login", "setup=wiring"
			r.Header.Set("Origin", setupName)
			r.Header.Set("Sec-Fetch-Site", "same-origin")
			r.AddCookie(secure)
			return r
		}
		call(t, b.s, login("incorrect"), 401)
		res := call(t, b.s, login(value), 303)
		if res.Header().Get("Location") != "/?setup=wiring" || len(res.Result().Cookies()) != 0 {
			t.Fatal("renewed or lost initial login")
		}
	}
}

func TestSetupPasswordMatchesExistingSinglePasswordForm(t *testing.T) {
	b := startSetupBrowser(t, "first login fixture")
	ticket := b.issue(t, setupName)
	first := call(t, b.s, setupRequest(setupName, "ticket="+ticket), 200).Body.String()
	r := setupRequest(setupName, "")
	r.URL.Path = "/login"
	ordinary := call(t, b.s, r, 200).Body.String()
	// Adding a preselected username to either form breaks Chrome autofill
	// for existing password-only entries on the same origin.
	for _, form := range []string{first, ordinary} {
		if strings.Count(form, `name="password"`) != 1 || !strings.Contains(form, `autocomplete="current-password"`) ||
			strings.Contains(form, `name="username"`) || strings.Contains(form, `name="confirm"`) {
			t.Fatal("login form no longer matches existing saved entries")
		}
	}
	if strings.Contains(ordinary, "challenge") || strings.Contains(ordinary, "crypto.subtle") ||
		strings.Contains(ordinary, b.sealed.Value) || strings.Contains(ordinary, b.s.admin()) {
		t.Fatal("ordinary login offered setup-only form input")
	}
}

func TestSetupPasswordContinueWithoutFill(t *testing.T) {
	for _, mode := range []string{"missing", "altered", "expired", "ip"} {
		t.Run(mode, func(t *testing.T) {
			b := startSetupBrowser(t, "fixture enrollment")
			origin := setupName
			switch mode {
			case "missing":
				b.sealed = nil
			case "altered":
				b.sealed.Value += "x"
			case "expired":
				b.s.setupSessions.mu.Lock()
				b.s.setupSessions.first.until = time.Now().Add(-time.Minute)
				b.s.setupSessions.mu.Unlock()
			case "ip":
				origin = setupIP
			}
			for range 2 {
				ticket := b.issue(t, origin)
				body := call(t, b.s, setupRequest(origin, "ticket="+ticket), 200).Body.String()
				if strings.Contains(body, "challenge") || strings.Contains(body, "password") || !strings.Contains(body, "/?setup=wiring") {
					t.Fatal("expected plain continuation")
				}
			}
		})
	}
}

func TestSetupPasswordExpiryAndRevocation(t *testing.T) {
	for _, mode := range []string{"time", "logout", "expired-session", "retired", "concurrent"} {
		t.Run(mode, func(t *testing.T) {
			b := startSetupBrowser(t, "fixture enrollment")
			challenge, secure := b.land(t)
			switch mode {
			case "time":
				b.s.setupSessions.mu.Lock()
				b.s.setupSessions.first.until = time.Now().Add(-time.Second)
				b.s.setupSessions.mu.Unlock()
			case "expired-session":
				if err := b.s.cfg.Store.Logout(t.Context(), secure.Value); err != nil {
					t.Fatal(err)
				}
			case "logout":
				r := request("/logout", "{}")
				r.Header.Set("Origin", setupLocal)
				r.AddCookie(b.local)
				call(t, b.s, r, 303)
				if b.s.setupSessions.first != nil {
					t.Fatal("logout did not invalidate fill")
				}
			case "retired":
				b.s.cfg.ManagedOrigins = []string{setupIP}
			case "concurrent":
				var wg sync.WaitGroup
				var accepted atomic.Int32
				for range 12 {
					wg.Go(func() {
						w := httptest.NewRecorder()
						b.s.ServeHTTP(w, setupKeyRequest(setupName, challenge, secure))
						if w.Code == 200 {
							accepted.Add(1)
						} else if w.Code != 403 {
							t.Error(w.Code)
						}
					})
				}
				wg.Wait()
				if accepted.Load() != 1 {
					t.Fatal("one-time use violated")
				}
			}
			call(t, b.s, setupKeyRequest(setupName, challenge, secure), 403)
		})
	}
}

func TestSetupPasswordWaitForDomain(t *testing.T) {
	b := startSetupBrowser(t, "delayed enrollment")
	if time.Until(b.s.setupSessions.first.until) < time.Hour {
		t.Fatal("fill expires before session")
	}
	proof := str(output(t, call(t, b.s, setupRequest(setupName, ""), 200)), "proof")
	check := func(proof string, status int) {
		data, _ := json.Marshal(object{"proof": proof, "origin": setupName, "check": true})
		r := setupRequest("", string(data))
		r.AddCookie(b.local)
		r.AddCookie(b.sealed)
		w := call(t, b.s, r, status)
		if status == 200 && (output(t, w)["verified"] != true || strings.Contains(w.Body.String(), "ticket") || len(w.Result().Cookies()) != 0) {
			t.Fatal("checks must not claim a ticket")
		}
	}
	check("wrong", 403)
	check(proof, 200)
	if len(b.s.setupSessions.pending) != 0 {
		t.Fatal("probe issued a ticket")
	}
	first := b.issue(t, setupName)
	check(proof, 200)
	r := request("/", "")
	r.AddCookie(b.local)
	if dest := b.s.defaultHTTPS(r); dest != "" {
		t.Fatal("refresh jumped away before the confirmed switch")
	}
	challenge, secure := b.land(t)
	call(t, b.s, setupRequest(setupName, "ticket="+first), 403)
	call(t, b.s, setupKeyRequest(setupName, challenge, secure), 200)
	if b.s.defaultHTTPS(r) != setupName {
		t.Fatal("first switch did not restore normal navigation")
	}
	second := b.issue(t, setupName)
	if strings.Contains(call(t, b.s, setupRequest(setupName, "ticket="+second), 200).Body.String(), "challenge") {
		t.Fatal("second fill")
	}
}
