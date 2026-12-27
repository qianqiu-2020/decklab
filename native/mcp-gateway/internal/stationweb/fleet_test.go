//go:build decklab_registry_slice

package stationweb

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationapi"
	"decklab/mcp-gateway/internal/stationdb"
)

func fleetSecret(size int) string {
	raw := make([]byte, size)
	rand.Read(raw)
	return base64.RawURLEncoding.EncodeToString(raw)
}

func managedFleet(t *testing.T, c *Config, dir string, selfEnrolled bool) {
	t.Helper()
	t.Setenv("DECKLAB_FLEET_CENTER_URL", "")
	t.Setenv("DECKLAB_FLEET_CENTER_CA", "")
	db, err := stationdb.OpenFleet(t.Context(), filepath.Join(dir, "fleet-node.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	// Inject the active origins separately so the fixture never contacts a center.
	settings, _ := json.Marshal(object{"self_enrolled": selfEnrolled})
	_, err = db.Exec("INSERT INTO settings VALUES(1,?)", string(settings))
	db.Close()
	if err != nil {
		t.Fatal(err)
	}
	c.Fleet, err = OpenFleet(t.Context(), dir, dir, *c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Fleet.Close() })
}

func TestManagedHTTPSRetiredDomain(t *testing.T) {
	const oldHost = "desk.example.test"
	var renamed atomic.Int32
	center := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/fleet/self-enroll":
			reply(w, 200, object{"node_id": strings.Repeat("a", 32)})
		case "/api/fleet/self-rename":
			if r.Header.Get("X-DeckLab-Release-Domain") != "1" {
				t.Error("missing withdrawal receipt")
			}
			renamed.Add(1)
			reply(w, 200, object{"name": "bench", "domain_released": true})
		default:
			w.WriteHeader(503)
		}
	}))
	t.Cleanup(center.Close)
	s := fixture(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(503) }, func(c *Config) {
		dir := c.StaticRoot
		path := filepath.Join(dir, "ca.pem")
		if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: center.Certificate().Raw}), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "release-edition.txt"), []byte("internal"), 0600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("DECKLAB_FLEET_CENTER_URL", center.URL)
		t.Setenv("DECKLAB_FLEET_CENTER_CA", path)
		var err error
		c.Fleet, err = OpenFleet(t.Context(), dir, dir, *c)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Fleet.Close() })
	})
	admin, err := s.cfg.Store.OpenAdmin(t.Context(), s.admin())
	if err != nil {
		t.Fatal(err)
	}
	page := func(host, sni, body string) *http.Request {
		r := request("/api/fleet-node", body)
		r.Host = host + ":8443"
		r.TLS = &tls.ConnectionState{ServerName: sni}
		r.Header.Set("Origin", "https://"+r.Host)
		r.AddCookie(&http.Cookie{Name: s.cookieName(r, "admin"), Value: admin})
		return r
	}
	call(t, s, page("192.0.2.7", "", `{"action":"self-enroll","name":"desk"}`), 200)
	previous := page(oldHost, oldHost, "")
	owner := s.resolve(previous)
	if !owner.owner || !s.current(previous, owner) {
		t.Fatal("missing owner session")
	}
	// Metadata is sufficient for withdrawal even if the listener has not
	// loaded the managed keypair into memory yet.
	dir := filepath.Join(s.cfg.StaticRoot, "web-tls")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "center-server.pem"), []byte("{\"names\":[\""+oldHost+"\",\"192.0.2.7\"]}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	res := call(t, s, page(oldHost, oldHost, `{"action":"rename","name":"bench","revision":1}`), 200)
	state, cookies := output(t, res), res.Result().Cookies()
	if state["station_origin_retired"] != true || state["domain_released"] != true || len(cookies) != 1 || cookies[0].MaxAge >= 0 {
		t.Fatal("retired origin was not signalled")
	}
	if s.current(previous, owner) {
		t.Fatal("stream authorization survived domain withdrawal")
	}
	for _, r := range []*http.Request{previous, page("192.0.2.7", oldHost, ""), page(oldHost, "", `{"action":"rename","name":"desk","revision":2}`)} {
		closed := call(t, s, r, 410)
		if closed.Header().Get("Connection") != "close" || output(t, closed)["code"] != "station-origin-retired" {
			t.Fatal("old host or TLS session still usable")
		}
	}
	for _, host := range []string{"192.0.2.7", "localhost", "alias.example.test"} {
		next := call(t, s, page(host, "", ""), 200)
		if len(next.Result().Cookies()) != 0 || output(t, next)["name"] != "bench" {
			t.Fatal("independent session affected")
		}
	}
	config, stop, err := s.listenerTLS(t.Context(), s.cfg.StaticRoot, []string{"127.0.0.1"}, 8443, nil, &webTLS{})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	if _, err = config.GetConfigForClient(&tls.ClientHelloInfo{ServerName: oldHost}); err == nil {
		t.Fatal("resumed TLS handshake could use retired domain")
	}
	if _, err = config.GetConfigForClient(&tls.ClientHelloInfo{}); err != nil || renamed.Load() != 1 {
		t.Fatal("IP listener blocked or rename replayed")
	}
}

func TestManagedHTTPSRedirect(t *testing.T) {
	const (
		domain = "https://station.example.test:8443"
		ip     = "https://192.0.2.22:8443"
		other  = "https://[2001:db8::1]:8443"
	)
	for _, mode := range []string{"manual", "automatic"} {
		t.Run(mode, func(t *testing.T) {
			s := fixture(t, nil, func(c *Config) {
				c.PublicOrigin = "https://proxy.example.test"
				c.HTTPS = object{"state": "active", "port": 8443}
				c.ManagedOrigins = []string{other, ip, domain, "https://alias.example.test:8443"}
				managedFleet(t, c, c.StaticRoot, mode == "automatic")
			})
			lan := func(path string) *http.Request {
				r := request(path, "")
				addr := &net.TCPAddr{IP: net.ParseIP("192.0.2.22"), Port: 8898}
				r.Host, r.RemoteAddr = addr.String(), "192.0.2.23:32000"
				return r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, addr))
			}
			check := func(r *http.Request, want string) {
				t.Helper()
				if got := call(t, s, r, 303).Header().Get("Location"); got != want {
					t.Errorf("%s %s redirected to %q, want %q", r.Host, r.URL, got, want)
				}
			}
			for _, path := range []string{"/", "/login", "/index.html", "/?setup=wiring"} {
				check(request(path, ""), domain+path)
				check(lan(path), domain+path)
			}
			check(request("/?setup=workstation&extra=1", ""), domain+"/?setup=workstation")
			secure := lan("/login")
			secure.TLS = &tls.ConnectionState{}
			call(t, s, secure, 200)
			wrongPort := lan("/")
			wrongPort.Host = "192.0.2.22:8888"
			check(wrongPort, "/login")
			s.cfg.ManagedOrigins = []string{domain}
			check(request("/", ""), domain+"/")
			check(lan("/"), "/login")
			s.cfg.ManagedOrigins = []string{other, ip}
			check(request("/", ""), other+"/")
			check(lan("/"), ip+"/")
			s.cfg.ManagedOrigins = nil
			check(request("/", ""), "/login")
		})
	}
}

func testHTTPSPort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
}

func TestManagedHTTPSLocalSetup(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("local setup"), 0600); err != nil {
		t.Fatal(err)
	}
	const origin = "https://station.example.test:8443"
	var saved string
	s := fixture(t, nil, func(c *Config) {
		c.StaticRoot = dir
		c.Password = ""
		c.SavePassword = func(p string) error { saved = p; return nil }
		c.ManagedOrigins = []string{origin}
		managedFleet(t, c, dir, true)
	})
	// A certificate can outlive the password and listener settings.
	s.cfg.HTTPS = object{"state": "active", "port": 8443}
	for _, path := range []string{"/", "/index.html", "/?setup=workstation"} {
		if v := call(t, s, request(path, ""), 303).Header().Get("Location"); v != "/setup" {
			t.Errorf("before password %s redirected to %q", path, v)
		}
	}
	for _, path := range []string{"/setup", "/login"} {
		if w := call(t, s, request(path, ""), 200); !strings.Contains(w.Body.String(), "new-password") {
			t.Fatal("missing local setup form", path)
		}
	}
	// Changing the password does not change the current listening sockets.
	stop := s.StartHTTPS(t.Context(), dir, "127.0.0.1", map[string]string{"HTTPS_PORT": testHTTPSPort(t), "HTTPS_BIND": ""})
	defer stop()
	if s.httpsStatus()["state"] != "active" {
		t.Fatal("local TLS listener failed")
	}
	form := request("/setup", "password=local+test+example&confirm=local+test+example")
	form.Header.Set("Origin", "http://"+form.Host)
	form.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := call(t, s, form, 303)
	next := w.Header().Get("Location")
	if next != "/?setup=workstation" || saved != "local test example" {
		t.Fatal("setup did not keep the local onboarding step")
	}
	cookie := w.Result().Cookies()[0]
	for _, path := range []string{next, "/", "/index.html", "/api/access"} {
		r := request(path, "")
		r.AddCookie(cookie)
		page := call(t, s, r, 200)
		if path == "/api/access" {
			info := output(t, page)
			if info["https_local_only"] != true || info["share_https_port"] != nil || len(info["managed_https_origins"].([]any)) != 0 {
				t.Fatal("onboarding was given a LAN destination while bound to loopback")
			}
		}
	}
	if v := call(t, s, request("/", ""), 303).Header().Get("Location"); v != "/login" {
		t.Fatal("local sign in unavailable", v)
	}
	call(t, s, request("/login", ""), 200)
	again := request("/setup", "")
	again.AddCookie(cookie)
	if path := call(t, s, again, 303).Header().Get("Location"); path != "/" {
		t.Fatal("unexpected destination for signed-in setup", path)
	}
}

func TestManagedHTTPSNavigationOrigins(t *testing.T) {
	const origin = "https://station.example.test:8443"
	for _, tc := range []struct {
		state  string
		policy *webTLS
		show   bool
	}{
		{"failed", nil, false},
		{"disabled", nil, false},
		{"active", &webTLS{localOnly: true}, false},
		{"active", &webTLS{dedicated: true, localOnly: true}, false},
		{"active", &webTLS{dedicated: true}, true},
		{"active", &webTLS{}, true},
	} {
		s := fixture(t, nil, func(c *Config) {
			c.ManagedOrigins = []string{origin}
			c.HTTPS = object{"state": tc.state, "port": 8443}
		})
		s.https = tc.policy
		got := s.navigationOrigins()
		if tc.show && (len(got) != 1 || got[0] != origin) || !tc.show && len(got) != 0 {
			t.Errorf("state=%s policy=%+v got %v", tc.state, tc.policy, got)
		}
	}
}

func testLocalHTTPS(t *testing.T, s *Server, base, port string) (string, *x509.Certificate) {
	t.Helper()
	env := map[string]string{"HTTPS_PORT": port, "HTTPS_BIND": ""}
	t.Cleanup(s.StartHTTPS(t.Context(), base, "127.0.0.1", env))
	if s.httpsStatus()["certificate"] != "decklab-local" {
		t.Fatal("local HTTPS not active")
	}
	w := call(t, s, request("/DeckLab-Root-CA.cer", ""), 200)
	cert, err := x509.ParseCertificate(w.Body.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	return "https://127.0.0.1:" + port, cert
}

func TestFleetNoCenterAndLocalHTTPSRestart(t *testing.T) {
	t.Setenv("DECKLAB_FLEET_CENTER_URL", "")
	t.Setenv("DECKLAB_FLEET_CENTER_CA", "")
	base, port := t.TempDir(), testHTTPSPort(t)
	var previous *x509.Certificate
	run := func(t *testing.T, version int) {
		s := fixture(t, nil, func(c *Config) {
			var e error
			c.Fleet, e = OpenFleet(t.Context(), base, base, *c)
			if e != nil {
				t.Fatal(e)
			}
		})
		t.Cleanup(func() { s.cfg.Fleet.Close() })
		origin, cert := testLocalHTTPS(t, s, base, port)
		if previous != nil && !previous.Equal(cert) {
			t.Error("local CA changed after restart")
		}
		previous = cert
		roots := x509.NewCertPool()
		roots.AddCert(cert)
		client := http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
			TLSClientConfig: &tls.Config{RootCAs: roots}, ForceAttemptHTTP2: version == 2, DisableKeepAlives: true,
		}}
		r, _ := http.NewRequest("GET", origin+"/api/fleet-node", nil)
		resp, err := client.Do(bearer(r, s.admin()))
		if err != nil {
			t.Fatal(err)
		}
		state, err := readObject(resp.Body, 65536)
		resp.Body.Close()
		if resp.ProtoMajor != version {
			t.Errorf("got %s, expected HTTP/%d", resp.Proto, version)
		}
		if err != nil || resp.StatusCode != 200 || state["enrolled"] != false || state["token"] != nil || state["center_url"] != "" {
			t.Error("unregistered local state unavailable")
		}
	}
	t.Run("HTTP2", func(t *testing.T) { run(t, 2) })
	t.Run("HTTP1AfterRestart", func(t *testing.T) { run(t, 1) })
	if _, err := os.Stat(filepath.Join(base, "fleet-node.sqlite3")); !os.IsNotExist(err) {
		t.Fatal("idle installation should not create an outbox")
	}
}

func TestFleetDirectAuthority(t *testing.T) {
	t.Setenv("DECKLAB_FLEET_CENTER_URL", "")
	t.Setenv("DECKLAB_FLEET_CENTER_CA", "")
	const path = "/api/fleet-node"
	for _, locked := range []bool{false, true} {
		base := t.TempDir()
		s := fixture(t, nil, func(c *Config) {
			if !locked {
				c.RequireLogin, c.Password = false, ""
			}
			c.Agent.Base = base
			var e error
			c.Fleet, e = OpenFleet(t.Context(), base, base, *c)
			if e != nil {
				t.Fatal(e)
			}
			t.Cleanup(func() { c.Fleet.Close() })
		})
		local := request(path, "")
		if locked {
			call(t, s, local, 403)
			call(t, s, bearer(local, s.admin()), 200)
		} else {
			call(t, s, local, 200)
		}
		share := request(path, "")
		share.AddCookie(&http.Cookie{Name: "decklab_share", Value: "fixture"})
		call(t, s, share, 403)
		for _, name := range []string{"Forwarded", "X-Real-IP", "X-Forwarded-For", "Tailscale-User-Login"} {
			r := request(path, "")
			r.Header.Set(name, "example.test")
			call(t, s, r, 403)
		}
		for _, ip := range []netip.Addr{netip.MustParseAddr("192.0.2.2"), tailnetIPv4.Addr().Next(), tailnetIPv6.Addr().Next()} {
			addr := net.TCPAddrFromAddrPort(netip.AddrPortFrom(ip, 8898))
			r := request(path, "")
			r = r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, addr))
			r.Host = addr.String()
			r.RemoteAddr = "192.0.2.1:1234"
			r.Header.Set("Origin", "http://"+r.Host)
			call(t, s, r, 403)
			if locked {
				// A matching listener and source family cannot replace login.
				r.RemoteAddr = netip.AddrPortFrom(ip.Next(), 1234).String()
				call(t, s, r, 403)
			}
		}
	}
}

func TestFleetWebAuthAndMCPOwner(t *testing.T) {
	t.Setenv("DECKLAB_FLEET_CENTER_URL", "")
	t.Setenv("DECKLAB_FLEET_CENTER_CA", "")
	base := t.TempDir()
	s := fixture(t, nil, func(c *Config) {
		var e error
		c.Fleet, e = OpenFleet(t.Context(), base, base, *c)
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { c.Fleet.Close() })
	})
	const path = "/api/fleet-node"
	call(t, s, request(path, ""), 403)
	call(t, s, bearer(request(path, ""), issue(t, s, "all", "maintainer")), 403)
	auth := s.admin()
	for _, key := range []string{"Origin", "Sec-Fetch-Site"} {
		r := bearer(request(path, `{"action":"unenroll","revision":0}`), auth)
		r.Header.Set(key, "cross-site")
		call(t, s, r, 403)
	}
	call(t, s, bearer(request(path, `{"action":"unenroll","revision":0,"actor":"agent"}`), auth), 400)
	call(t, s, bearer(request(path, `{"action":"unenroll","revision":0,"actor":"web"}`), auth), 409)
	session := stationapi.InProcess(s).Session("Bearer "+auth, "web", "")
	state, e := session.Action(t.Context(), stationapi.Attachment{}, "get_fleet_station", nil)
	if e != nil || state["enrolled"] != false {
		t.Fatal("MCP owner state unavailable", e)
	}
	if _, e = session.Action(t.Context(), stationapi.Attachment{}, "unenroll_fleet_station", object{"revision": 1}); e == nil {
		t.Fatal("stale revision accepted")
	}
	call(t, s, request("/fleet-maintenance", ""), 403)
}

func TestFleetMaintenanceSignedExchangeAndLease(t *testing.T) {
	agentSettings(t)
	base := t.TempDir()
	origin := "https://station.example.test"
	node, allocation, lease := strings.Repeat("a", 32), strings.Repeat("b", 32), strings.Repeat("c", 32)
	stationToken, leaseToken := fleetSecret(40), fleetSecret(32)
	pub, key, e := ed25519.GenerateKey(rand.Reader)
	if e != nil {
		t.Fatal(e)
	}
	var inactive atomic.Bool
	center := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+stationToken {
			t.Error("invalid center credential")
		}
		switch r.URL.Path {
		case "/api/fleet/maintenance-key":
			reply(w, 200, object{"public_key": base64.RawURLEncoding.EncodeToString(pub), "algorithm": "Ed25519"})
		case "/api/fleet/maintenance-allocations/" + allocation:
			if inactive.Load() {
				reply(w, 409, object{"error": "maintenance-lease-inactive"})
				return
			}
			reply(w, 200, object{"expires": time.Now().Unix() + 90})
		case "/api/fleet/sync":
			reply(w, 200, object{"commands": []any{}})
		case "/api/fleet/work":
			w.WriteHeader(404)
		default:
			w.WriteHeader(500)
		}
	}))
	defer center.Close()
	t.Setenv("DECKLAB_FLEET_CENTER_URL", center.URL)
	ca := filepath.Join(base, "test.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: center.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DECKLAB_FLEET_CENTER_CA", ca)
	db, e := stationdb.OpenFleet(t.Context(), filepath.Join(base, "fleet-node.sqlite3"))
	if e != nil {
		t.Fatal(e)
	}
	doc, _ := json.Marshal(object{"center_url": center.URL, "node_id": node, "token": stationToken, "enrolled": true, "share_all": true, "maintenance_serials": []string{"A"}, "revision": 1})
	if _, e = db.Exec("INSERT INTO settings VALUES(1,?)", string(doc)); e != nil {
		t.Fatal(e)
	}
	if _, e = db.Exec(`INSERT INTO allocations VALUES(?, 'A','demo','A','attached','fleet/test',?,?,3,'active','[]')`, allocation, leaseToken, lease); e != nil {
		t.Fatal(e)
	}
	db.Close()
	var writes atomic.Int32
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/devices" {
			if r.Header.Get("X-DeckLab-Fleet") != "1" || r.Header.Get("Authorization") != "" {
				t.Error("incorrect private inventory headers")
			}
			reply(w, 200, object{"devices": []object{{"serial": "A", "key": "demo", "connection_id": "attached", "links": object{"uart": object{"state": "connected", "capabilities": []string{"serial"}}}, "info": object{"identity_status": "confirmed"}, "input_owner": nil}}})
			return
		}
		if r.URL.Path != "/api/session-send" {
			if serveAccessFeatures(w, r) {
				return
			}
			t.Error("unexpected station route")
			w.WriteHeader(500)
			return
		}
		m, _ := readObject(r.Body, 4096)
		p, _ := m["execution_lease"].(object)
		if p["token"] != leaseToken || p["delegate"] != m["actor"] || r.Header.Get("X-DeckLab-Fleet-Delegate") != "1" || m["connection_id"] != "attached" || m["serial"] != "A" {
			t.Error("missing delegated ownership")
		}
		writes.Add(1)
		reply(w, 200, object{"ok": true})
	}, func(c *Config) {
		c.PublicOrigin = origin
		if err := ConfigureAgent(c, AgentOptions{Base: base, Root: base}); err != nil {
			t.Fatal(err)
		}
		c.MCP = func(w http.ResponseWriter, r *http.Request, caller Caller) {
			reply(w, 200, object{"scope": caller.Scope})
		}
		c.Fleet, e = OpenFleet(t.Context(), base, base, *c)
		if e != nil {
			t.Fatal(e)
		}
	})
	defer s.cfg.Fleet.Close()
	secure := func(path, body string) *http.Request {
		r := request(path, body)
		r.Host = "station.example.test"
		r.TLS = &tls.ConnectionState{}
		r.Header.Set("Origin", origin)
		return r
	}
	page := call(t, s, secure("/fleet-maintenance", ""), 200)
	if !strings.Contains(page.Header().Get("Content-Security-Policy"), "nonce-") || page.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatal("unsafe maintenance page")
	}
	issueTicket := func(purpose string) string {
		now := time.Now().Unix()
		data, _ := json.Marshal(object{"version": 2, "issuer": center.URL, "project": "demo", "node_id": node, "resource_id": "A", "serial": "A", "connection_id": "attached", "station_origin": origin, "purpose": purpose, "role": "maintainer", "nonce": fleetSecret(24), "issued": now, "expires": now + 120, "allocation_id": allocation})
		message := "decklab-fleet-v2." + base64.RawURLEncoding.EncodeToString(data)
		body, _ := json.Marshal(object{"ticket": message + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(key, []byte(message))), "purpose": purpose})
		return string(body)
	}
	ticket := issueTicket("web")
	w := call(t, s, secure("/fleet-maintenance", ticket), 200)
	if strings.Contains(w.Body.String(), "token") || len(w.Result().Cookies()) != 1 {
		t.Fatal("invalid browser exchange")
	}
	cookie := w.Result().Cookies()[0]
	if !cookie.Secure || !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode {
		t.Fatal("unsafe grant cookie")
	}
	call(t, s, secure("/fleet-maintenance", ticket), 403)
	r := secure("/api/access", "")
	r.AddCookie(cookie)
	if output(t, call(t, s, r, 200))["fleet_allocation_id"] != allocation {
		t.Fatal("allocation grant missing")
	}
	mcp := output(t, call(t, s, secure("/fleet-maintenance", issueTicket("mcp")), 200))
	token := str(mcp, "token")
	if token == "" || mcp["url"] != origin+"/mcp" {
		t.Fatal("bad MCP exchange")
	}
	if output(t, call(t, s, bearer(secure("/mcp", `{"method":"tools/list","id":1}`), token), 200))["scope"] != "device:maintainer" {
		t.Fatal("MCP role lost")
	}
	defer s.CloseAgent()
	for _, browser := range []bool{false, true} {
		asGrant := func(path, body string) *http.Request {
			r := secure(path, body)
			if browser {
				r.AddCookie(cookie)
				return r
			}
			return bearer(r, token)
		}
		status := output(t, call(t, s, asGrant("/api/device-agent", ""), 200))
		if status["can_configure"] != false || has(status, "url") {
			t.Fatal("fleet grant exposed model settings")
		}
		if output(t, call(t, s, asGrant("/api/board-agent", "{}"), 409))["code"] != "maintenance-lease-route-unavailable" {
			t.Fatal("fleet grant started independent work")
		}
		call(t, s, asGrant("/api/device-agent/config", "{}"), 403)
	}
	command := func() *http.Request {
		return bearer(secure("/api/session-send", `{"key":"demo","sid":"serial","data":"x"}`), token)
	}
	call(t, s, command(), 200)
	inactive.Store(true)
	if output(t, call(t, s, command(), 409))["code"] != "maintenance-lease-inactive" {
		t.Fatal("stale lease not refused")
	}
	if writes.Load() != 1 {
		t.Fatal("stale lease reached collector")
	}
	call(t, s, bearer(secure("/api/fleet-node", `{"action":"configure","revision":1,"paused":true,"share_all":true,"shared_serials":[]}`), s.admin()), 200)
	call(t, s, bearer(secure("/api/access", ""), token), 401)
	if b, e := io.ReadAll(w.Result().Body); e != nil || strings.Contains(string(b), leaseToken) {
		t.Fatal("private proof in browser result")
	}
}
