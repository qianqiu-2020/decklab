//go:build decklab_registry_slice

package stationweb

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationaccess"
)

const (
	setupLocal = "http://127.0.0.1:8898"
	setupName  = "https://bench.example.test:8443"
	setupIP    = "https://192.0.2.15:8443"
)

func firstPassword() *http.Request {
	r := request("/setup", "password=local+test+example&confirm=local+test+example")
	r.Header.Set("Origin", setupLocal)
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return r
}

func setupRequest(target, body string) *http.Request {
	r := request("/setup/https", body)
	r.Header.Set("Origin", setupLocal)
	if target != "" {
		r.Host = strings.TrimPrefix(target, "https://")
		r.TLS = &tls.ConnectionState{}
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Sec-Fetch-Site", "cross-site")
		r.RemoteAddr = "192.0.2.15:31000"
		addr := &net.TCPAddr{IP: net.ParseIP("192.0.2.15"), Port: 8443}
		r = r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, addr))
	}
	return r
}

func TestSetupHTTPSContinueBrowserSession(t *testing.T) {
	for _, origin := range []string{setupName, setupIP} {
		t.Run(origin, func(t *testing.T) {
			s := fixture(t, nil, func(c *Config) {
				c.LocalPort = 8898
				c.Password = ""
				c.SavePassword = func(string) error { return nil }
				c.HTTPS = object{"state": "active", "port": 8443}
				c.ManagedOrigins = []string{setupName, setupIP}
				if err := os.WriteFile(filepath.Join(c.StaticRoot, "index.html"), []byte("guide"), 0600); err != nil {
					t.Fatal(err)
				}
			})
			page := call(t, s, request("/setup", ""), 200)
			if !strings.Contains(page.Body.String(), "显示密码") || !strings.Contains(page.Body.String(), "请先保存") ||
				!strings.Contains(page.Header().Get("Content-Security-Policy"), "script-src 'nonce-") {
				t.Fatal("missing local password guidance")
			}
			call(t, s, setupRequest(origin, ""), 403)
			first := call(t, s, firstPassword(), 303)
			local := first.Result().Cookies()[0]
			if len(first.Result().Cookies()) != 1 || s.setupSessions.first == nil || s.setupSessions.first.key != [32]byte{} {
				t.Fatal("declining autofill must not retain a password or issue an envelope")
			}
			for _, path := range []string{first.Header().Get("Location"), "/", "/api/access"} {
				r := request(path, "")
				r.AddCookie(local)
				w := call(t, s, r, 200)
				if path == "/api/access" && len(output(t, w)["setup_https_origins"].([]any)) != 2 {
					t.Fatal("the first-run guide missed a destination")
				}
			}
			if _, present := output(t, call(t, s, bearer(request("/api/access", ""), s.admin()), 200))["setup_https_origins"]; present {
				t.Fatal("bearer client offered browser handoff")
			}
			probe := call(t, s, setupRequest(origin, ""), 200)
			forwarded := setupRequest(origin, "")
			forwarded.Header.Set("X-Forwarded-Proto", "https")
			call(t, s, forwarded, 403)
			wrongPort := setupRequest(origin, "")
			wrongPort = wrongPort.WithContext(context.WithValue(wrongPort.Context(), http.LocalAddrContextKey,
				&net.TCPAddr{IP: net.ParseIP("192.0.2.15"), Port: 9443}))
			call(t, s, wrongPort, 403)
			if probe.Header().Get("Access-Control-Allow-Origin") != setupLocal || probe.Header().Get("Access-Control-Allow-Credentials") != "" {
				t.Fatal("anonymous probe has incorrect CORS policy")
			}
			proof := str(output(t, probe), "proof")
			authorize := func(target, proof string) *http.Request {
				b, _ := json.Marshal(object{"origin": target, "proof": proof})
				r := setupRequest("", string(b))
				r.AddCookie(local)
				return r
			}
			for _, alter := range []func(*http.Request){
				func(r *http.Request) { r.Header.Del("Origin") },
				func(r *http.Request) { r.Header.Set("Origin", "https://other.example.test") },
				func(r *http.Request) { r.RemoteAddr = "192.0.2.5:1234" },
				func(r *http.Request) { r.Header.Del("Cookie") },
				func(r *http.Request) { bearer(r, s.admin()) },
				func(r *http.Request) { r.Header.Set("X-Forwarded-For", "127.0.0.1") },
				func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "same-site") },
				func(r *http.Request) { r.URL.RawQuery = "ticket=anything" },
			} {
				r := authorize(origin, proof)
				alter(r)
				call(t, s, r, 403)
			}
			call(t, s, authorize(origin, strings.Repeat("a", 64)), 403)
			call(t, s, authorize("https://other.example.test", proof), 403)
			other := fixture(t, nil, nil)
			call(t, s, authorize(origin, other.setupProof(setupLocal, origin)), 403)
			approved := call(t, s, authorize(origin, proof), 200)
			ticket := str(output(t, approved), "ticket")
			if len(ticket) != 43 || approved.Header().Get("Access-Control-Allow-Origin") != "" {
				t.Fatal("invalid local authorization")
			}
			body := url.Values{"ticket": {ticket}}.Encode()
			wrong := setupIP
			if origin == wrong {
				wrong = setupName
			}
			call(t, s, setupRequest(wrong, body), 403)
			otherSource := setupRequest(origin, body)
			otherSource.Header.Set("Origin", "http://localhost:8898")
			call(t, s, otherSource, 403)
			call(t, s, setupRequest(origin, body+"&"+body), 403)
			query := setupRequest(origin, body)
			query.URL.RawQuery = body
			call(t, s, query, 403)
			continued := call(t, s, setupRequest(origin, body), 200)
			call(t, s, setupRequest(origin, body), 403)
			if continued.Header().Get("Location") != "" || !strings.Contains(continued.Body.String(), "/?setup=wiring") {
				t.Fatal("missing HTTPS landing page")
			}
			for _, w := range []*httptest.ResponseRecorder{probe, approved, continued} {
				if strings.Contains(w.Body.String(), s.admin()) || strings.Contains(w.Body.String(), local.Value) ||
					w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Referrer-Policy") != "no-referrer" {
					t.Fatal("handoff exposed private data or allowed caching")
				}
			}
			secure := continued.Result().Cookies()[0]
			if secure.Name != "decklab_tls_admin" || !secure.Secure || !secure.HttpOnly || secure.SameSite != http.SameSiteStrictMode ||
				secure.MaxAge <= 0 || secure.MaxAge > stationaccess.AdminSessionSeconds {
				t.Fatal("bad HTTPS session attributes")
			}
			access := request("/api/access", "")
			access.TLS = &tls.ConnectionState{}
			access.Host = strings.TrimPrefix(origin, "https://")
			access.AddCookie(secure)
			if output(t, call(t, s, access, 200))["admin_browser_session"] != true {
				t.Fatal("lost login")
			}
			next := str(output(t, call(t, s, authorize(origin, proof), 200)), "ticket")
			logout := request("/logout", "{}")
			logout.Host, logout.TLS = access.Host, access.TLS
			logout.Header.Set("Origin", origin)
			logout.AddCookie(secure)
			call(t, s, logout, 303)
			call(t, s, setupRequest(origin, "ticket="+next), 403)
			call(t, s, access, 401)
			localAccess := request("/api/access", "")
			localAccess.AddCookie(local)
			call(t, s, localAccess, 401)
		})
	}
}

func TestSetupHTTPSOnlyOneRedemption(t *testing.T) {
	var tickets setupSessions
	expired := tickets.issue(setupLocal, setupName, "fixture", "")
	for key, item := range tickets.pending {
		item.until = time.Now().Add(-time.Second)
		tickets.pending[key] = item
	}
	if tickets.take(setupLocal, setupName, expired).token != "" {
		t.Fatal("expired ticket accepted")
	}
	first := tickets.issue(setupLocal, setupName, "fixture", "")
	second := tickets.issue(setupLocal, setupName, "fixture", "")
	if tickets.take(setupLocal, setupName, first).token != "" {
		t.Fatal("retry did not replace old ticket")
	}
	var wg sync.WaitGroup
	var accepted atomic.Int32
	for range 24 {
		wg.Go(func() {
			if tickets.take(setupLocal, setupName, second).token != "" {
				accepted.Add(1)
			}
		})
	}
	wg.Wait()
	if accepted.Load() != 1 {
		t.Fatal("ticket was not single use")
	}
}

func TestSetupHTTPSStandaloneAndRetiredOrigins(t *testing.T) {
	s := fixture(t, nil, func(c *Config) {
		c.LocalPort = 8898
		c.HTTPS = object{"state": "active", "port": 8443}
		c.PublicOrigin = setupName
	})
	s.https = &webTLS{loopback: []string{"https://127.0.0.1:8443"}}
	call(t, s, setupRequest(setupName, ""), 200)
	call(t, s, setupRequest(setupIP, ""), 403)
	s.cfg.PublicOrigin = "https://other.example.test"
	call(t, s, setupRequest("https://other.example.test", ""), 403)
	s.cfg.PublicOrigin = ""
	call(t, s, setupRequest("https://127.0.0.1:8443", ""), 200)
	s.cfg.ManagedOrigins = []string{setupName}
	call(t, s, setupRequest("https://127.0.0.1:8443", ""), 403)
	ticket := s.setupSessions.issue(setupLocal, setupName, "retired", "")
	s.cfg.ManagedOrigins = []string{setupIP}
	call(t, s, setupRequest(setupName, "ticket="+ticket), 403)
	s.https.localOnly = true
	call(t, s, setupRequest(setupIP, ""), 403)
}

func TestSetupWaitsForManagedCertificate(t *testing.T) {
	for _, mode := range []string{"center-issued", "auto", "self-signed"} {
		t.Run(mode, func(t *testing.T) {
			// An unregistered fixture has no enrollment to send to a center.
			t.Setenv("DECKLAB_FLEET_CENTER_URL", "https://center.example.test")
			t.Setenv("DECKLAB_FLEET_CENTER_CA", "")
			base := t.TempDir()
			s := fixture(t, nil, func(c *Config) {
				c.LocalPort, c.PublicOrigin = 8898, setupName
				c.HTTPS = object{"state": "active", "port": 8443}
				fleet, err := OpenFleet(t.Context(), base, base, *c)
				if err != nil {
					t.Fatal(err)
				}
				c.Fleet = fleet
				t.Cleanup(func() { fleet.Close() })
			})
			policy := &webTLS{loopback: []string{"https://127.0.0.1:8443"}}
			config, stop, err := s.listenerTLS(t.Context(), base, []string{"127.0.0.1"}, 8443,
				map[string]string{"HTTPS_CERT_MODE": mode}, policy)
			if err != nil {
				t.Fatal(err)
			}
			defer stop()
			s.https = policy
			pair, err := config.GetCertificate(&tls.ClientHelloInfo{})
			if err != nil {
				t.Fatal(err)
			}
			leaf, err := x509.ParseCertificate(pair.Certificate[0])
			if err != nil {
				t.Fatal(err)
			}
			if mode == "self-signed" {
				if policy.center || leaf.VerifyHostname("bench.example.test") != nil {
					t.Fatal("lost standalone certificate")
				}
				call(t, s, setupRequest(setupName, ""), 200)
				return
			}
			if !policy.center || leaf.VerifyHostname("bench.example.test") == nil || len(s.setupOrigins()) != 0 {
				t.Fatal("temporary certificate advertised as a center-issued destination")
			}
			call(t, s, setupRequest(setupName, ""), 403)
			s.cfg.PublicOrigin = ""
			call(t, s, setupRequest("https://127.0.0.1:8443", ""), 403)
		})
	}
}

func TestStandaloneHTTPSMatchesLoopbackListeners(t *testing.T) {
	for _, tc := range []struct {
		bind, list string
		port       int
		want       []string
	}{
		{"0.0.0.0", "::1,2001:db8::2", 8443, []string{"https://[::1]:8443"}},
		{"::", "", 443, []string{"https://[::1]"}},
		{"::1", "", 8443, []string{"https://[::1]:8443"}},
		{"127.0.0.1", "", 443, []string{"https://127.0.0.1"}},
		{"0.0.0.0", "127.0.0.1,::1", 9443, []string{"https://127.0.0.1:9443", "https://[::1]:9443"}},
		{"0.0.0.0", "192.0.2.1,2001:db8::2", 8443, nil},
	} {
		addresses, err := httpsAddresses(tc.bind, "", tc.list, true)
		if err != nil {
			t.Fatal(err)
		}
		got := loopbackHTTPSOrigins(addresses, tc.port)
		if !slices.Equal(got, tc.want) {
			t.Fatalf("%v: got %v, want %v", addresses, got, tc.want)
		}
	}
}

func TestStartHTTPSAfterFirstPassword(t *testing.T) {
	for _, result := range []string{"active", "disabled", "failed", "unsaved"} {
		t.Run(result, func(t *testing.T) {
			s := fixture(t, nil, func(c *Config) {
				c.LocalPort = 8898
				c.Password = ""
				c.SavePassword = func(string) error {
					if result == "unsaved" {
						return invalidConfig
					}
					return nil
				}
			})
			port := testHTTPSPort(t)
			if result == "disabled" {
				port = "0"
			}
			if result == "failed" {
				port = "8898"
			}
			stop := s.StartHTTPSAfterSetup(t.Context(), t.TempDir(), "127.0.0.1", map[string]string{"HTTPS_PORT": port, "HTTPS_BIND": ""})
			defer stop()
			if s.httpsStatus() != nil {
				t.Fatal("listener available before setup")
			}
			remote := firstPassword()
			remote.RemoteAddr = "192.0.2.5:32000"
			call(t, s, remote, 403)
			if s.httpsStatus() != nil {
				t.Fatal("remote setup triggered HTTPS")
			}
			if result == "unsaved" {
				call(t, s, firstPassword(), 503)
				if s.httpsStatus() != nil {
					t.Fatal("failed password write exposed HTTPS")
				}
				return
			}
			w := call(t, s, firstPassword(), 303)
			call(t, s, firstPassword(), 403)
			if s.httpsStatus()["state"] != result {
				t.Fatalf("HTTPS after setup: %v", s.httpsStatus())
			}
			local := request("/api/access", "")
			local.AddCookie(w.Result().Cookies()[0])
			info := output(t, call(t, s, local, 200))
			origins := info["setup_https_origins"].([]any)
			if result == "active" && (len(origins) != 1 || origins[0] != "https://127.0.0.1:"+port) {
				t.Fatal("standalone loopback HTTPS unavailable")
			}
			if info["setup_https_state"] != result || (result != "active" && len(origins) != 0) {
				t.Fatal("unusable HTTPS advertised or lost local access")
			}
		})
	}
}

func TestRemoteFirstSetupShowsPrimaryListener(t *testing.T) {
	for _, tc := range []struct {
		bind string
		port int
		want string
	}{
		{"0.0.0.0", 8898, "http://127.0.0.1:8898/"},
		{"127.0.0.1", 17213, "http://127.0.0.1:17213/"},
		{"::1", 17214, "http://[::1]:17214/"},
		{"0.0.0.0", 8443, "https://127.0.0.1:8443/"},
	} {
		s := fixture(t, nil, func(c *Config) {
			c.Password = ""
			c.LocalBind, c.LocalPort = net.ParseIP(tc.bind), tc.port
		})
		r := setupRequest(setupIP, "")
		r.URL.Path = "/setup"
		r.Header.Del("Origin")
		r.Header.Del("Sec-Fetch-Site")
		body := call(t, s, r, 200).Body.String()
		if !strings.Contains(body, tc.want) || strings.Contains(body, "<form") || strings.Contains(body, "http://127.0.0.1:8443/") {
			t.Errorf("remote HTTPS setup should direct the owner to %s", tc.want)
		}
	}
}

func TestShareLocalOnlyUsesRunningListeners(t *testing.T) {
	for _, tc := range []struct {
		name, bind, state string
		https             *webTLS
		local             bool
	}{
		{"default", "127.0.0.1", "active", &webTLS{localOnly: true}, true},
		{"no-tls", "::1", "disabled", nil, true},
		{"failed-tls", "127.0.0.1", "failed", nil, true},
		{"wildcard-http", "0.0.0.0", "active", &webTLS{localOnly: true}, false},
		{"network-https", "127.0.0.1", "active", &webTLS{dedicated: true}, false},
		{"network-http", "192.0.2.15", "disabled", nil, false},
		{"unknown", "", "disabled", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := fixture(t, nil, func(c *Config) {
				c.LocalBind, c.LocalPort = net.ParseIP(tc.bind), 8898
				c.HTTPS = object{"state": tc.state, "port": 8443}
			})
			s.https = tc.https
			data := s.access(request("/api/access", ""), principal{owner: true})
			if (data["share_local_only"] == true) != tc.local || tc.local && len(data["lan_hosts"].([]string)) > 0 {
				t.Fatal("incorrect LAN sharing status for the current listeners")
			}
		})
	}
}
