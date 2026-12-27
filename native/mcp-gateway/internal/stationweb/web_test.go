//go:build decklab_registry_slice

package stationweb

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationupdate"
)

func TestIdentifyLoginProfilePermissions(t *testing.T) {
	s := fixture(t, nil, nil)
	for _, tc := range []struct {
		scope, role   string
		hint, allowed bool
	}{
		{"device", "maintainer", false, true},
		{"device", "maintainer", true, false},
		{"connection", "maintainer", true, false},
		{"all", "maintainer", true, true},
		{"all", "viewer", true, false},
	} {
		grant := &stationaccess.Grant{Scope: tc.scope, Role: tc.role, Serial: "BOARD-A"}
		c := &invocation{principal: principal{grant: grant, actor: "shared-agent/1234567890abcdef"}, name: "task-start", headers: make(http.Header),
			payload: object{"kind": "identify", "key": "fixture", "connection_id": "original", "request_id": "identify-demo"}}
		if tc.hint {
			c.payload["login_os"] = "debian"
		}
		issue := s.bindAction(httptest.NewRequest(http.MethodPost, "/api/task-start", nil), c, false)
		if (issue == nil) != tc.allowed || issue != nil && issue.status != 403 {
			t.Errorf("%+v: unexpected decision %+v", tc, issue)
		}
	}
}

type backendFn func(*http.Request) (*http.Response, error)

func (b backendFn) RoundTrip(r *http.Request) (*http.Response, error) { return b(r) }

// The Mac access response reads the installed components from the collector.
// Only allow its unprivileged feature query in fixtures without a collector.
func serveAccessFeatures(w http.ResponseWriter, r *http.Request) bool {
	if runtime.GOOS != "darwin" || r.Method != "GET" || r.URL.RequestURI() != "/api/capabilities" ||
		r.Header.Get("X-DeckLab-Owner") != "" || r.Header.Get("Authorization") != "" || r.Header.Get("X-DeckLab-Fleet") != "" {
		return false
	}
	reply(w, 200, object{"features": object{"flashing": true, "adb": true, "desktop": true, "usb_topology": true}})
	return true
}

func fixture(t *testing.T, backend http.HandlerFunc, configure func(*Config)) *Server {
	t.Helper()
	d := t.TempDir()
	store, e := stationaccess.Open(t.Context(), filepath.Join(d, "access"))
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { store.Close() })
	l := &Link{origin: "http://localhost", transport: backendFn(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		if backend != nil {
			backend(w, r)
		} else if !serveAccessFeatures(w, r) {
			t.Error("unexpected collector call")
			w.WriteHeader(500)
		}
		return w.Result(), nil
	})}
	cfg := Config{Store: store, Password: "test password only", RequireLogin: true, Backend: l, StaticRoot: d, Version: "fixture"}
	if configure != nil {
		configure(&cfg)
	}
	s, e := New(cfg)
	if e != nil {
		t.Fatal(e)
	}
	return s
}

func request(path, body string) *http.Request {
	method := "GET"
	if body != "" {
		method = "POST"
	}
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.RemoteAddr = "127.0.0.1:34001"
	addr := &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 8898}
	r = r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, addr))
	r.Host = addr.String()
	r.Header.Set("Content-Type", "application/json")
	return r
}
func call(t *testing.T, s *Server, r *http.Request, status int) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != status {
		t.Fatalf("%s %s got %d, expected %d", r.Method, r.URL.Path, w.Code, status)
	}
	return w
}
func output(t *testing.T, w *httptest.ResponseRecorder) object {
	t.Helper()
	m, e := decode(w.Body.Bytes())
	if e != nil {
		t.Fatal(e)
	}
	return m
}
func bearer(r *http.Request, token string) *http.Request {
	r.Header.Set("Authorization", "Bearer "+token)
	return r
}

func TestHTTPSMultiplexesTerminalAndAPI(t *testing.T) {
	disconnected := make(chan struct{})
	backend, stop := DemoLink(t.Context(), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/session-events" {
			t.Errorf("unexpected collector request %s", r.URL.Path)
			w.WriteHeader(404)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "id: 1\ndata: {\"off\":1}\n\n")
		http.NewResponseController(w).Flush()
		<-r.Context().Done()
		close(disconnected)
	}))
	t.Cleanup(stop)
	s := fixture(t, nil, func(c *Config) { c.Backend = backend })
	origin, cert := testLocalHTTPS(t, s, t.TempDir(), testHTTPSPort(t))
	roots := x509.NewCertPool()
	roots.AddCert(cert)
	// An open event stream must not prevent other requests on this connection.
	client := http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: roots}, ForceAttemptHTTP2: true, MaxConnsPerHost: 1,
	}}
	defer client.CloseIdleConnections()
	get := func(path string, authenticated bool, status int) io.ReadCloser {
		t.Helper()
		r, _ := http.NewRequest("GET", origin+path, nil)
		if authenticated {
			bearer(r, s.admin())
		}
		resp, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		if resp.ProtoMajor != 2 || resp.StatusCode != status {
			resp.Body.Close()
			t.Fatalf("%s got %s %s, want HTTP/2 %d", path, resp.Proto, resp.Status, status)
		}
		return resp.Body
	}
	events := get("/api/session-events?key=demo&sid=serial", true, 200)
	first := make([]byte, len("id: 1\n"))
	if _, err := io.ReadFull(events, first); err != nil || string(first) != "id: 1\n" {
		t.Fatalf("first event was not flushed: %q, %v", first, err)
	}
	get("/healthz", false, 401).Close()
	get("/healthz", true, 200).Close()
	events.Close()
	select {
	case <-disconnected:
	case <-time.After(2 * time.Second):
		t.Fatal("closing the terminal stream did not reach the collector")
	}
	get("/healthz", true, 200).Close()
}

func TestSerialInputDerivesOwnerBeforeReportingBlockingTask(t *testing.T) {
	const id = "0123456789abcdef01234567"
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		m := object{"ok": false, "error": "UART identification requires recovery"}
		switch r.Header.Get("X-DeckLab-Owner") {
		case "1":
			m["blocking_task_id"] = id
		case "0":
		default:
			t.Error("serial owner status not sent to collector")
		}
		reply(w, 423, m)
	}, nil)
	token, _, err := s.cfg.Store.Invite(t.Context(), "Guest", "operator", false, 3600)
	if err != nil {
		t.Fatal(err)
	}
	member := call(t, s, request("/share/"+token, ""), 303).Result().Cookies()[0]
	for _, path := range []string{"/api/session-send", "/api/send"} {
		body := `{"key":"pending","sid":"serial","data":"\u0003"}`
		owner := bearer(request(path, body), s.admin())
		owner.Header.Set("X-DeckLab-Owner", "0")
		if output(t, call(t, s, owner, 423))["blocking_task_id"] != id {
			t.Error("missing original task", path)
		}
		guest := request(path, body)
		guest.AddCookie(member)
		guest.Header.Set("X-DeckLab-Owner", "1")
		if has(output(t, call(t, s, guest, 423)), "blocking_task_id") {
			t.Error("member received private task id", path)
		}
	}
}
func issue(t *testing.T, s *Server, scope, role string) string {
	t.Helper()
	token, _, e := s.cfg.Store.Issue(t.Context(), stationaccess.GrantRequest{Scope: scope, Role: role, Serial: "ok", Key: "port", Connection: "link"})
	if e != nil {
		t.Fatal(e)
	}
	return token
}

func TestCaseAuthorRequiresOwnerSession(t *testing.T) {
	s := fixture(t, nil, nil)
	const body = `{"scope":"team-cases","role":"author","name":"case author","ttl":999999}`
	owner, err := s.cfg.Store.OpenAdmin(t.Context(), s.admin())
	if err != nil {
		t.Fatal(err)
	}
	issue := func(tlsOn bool) *http.Request {
		r := request("/api/agent-share", body)
		scheme := "http"
		if tlsOn {
			r.TLS = &tls.ConnectionState{}
			scheme = "https"
		}
		r.Header.Set("Origin", scheme+"://"+r.Host)
		r.AddCookie(&http.Cookie{Name: s.cookieName(r, "admin"), Value: owner})
		return r
	}
	call(t, s, issue(false), 403)
	call(t, s, bearer(issue(true), s.admin()), 403)
	foreign := issue(true)
	foreign.Header.Set("Sec-Fetch-Site", "cross-site")
	call(t, s, foreign, 403)
	result := output(t, call(t, s, issue(true), 200))
	token := str(result, "token")
	g, err := s.cfg.Store.Lookup(t.Context(), token, "mcp", nil)
	if err != nil || g.Scope != stationaccess.CaseScope || g.Expires == nil || *g.Expires-g.Created != stationaccess.CaseTTL {
		t.Fatal("unexpected case grant", err)
	}
	call(t, s, bearer(issue(true), token), 401)
}

func TestSetupLoginLogoutAndCookieBoundaries(t *testing.T) {
	var saved string
	s := fixture(t, nil, func(c *Config) { c.Password = ""; c.SavePassword = func(v string) error { saved = v; return nil } })
	if call(t, s, request("/", ""), 303).Header().Get("Location") != "/setup" {
		t.Fatal("first visit")
	}
	call(t, s, request("/api/access", ""), 428)
	form := func(path string) *http.Request {
		r := request(path, "password=local+test+example&confirm=local+test+example")
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", "http://"+r.Host)
		return r
	}
	remote := form("/setup")
	remote.RemoteAddr = "192.0.2.1:1"
	call(t, s, remote, 403)
	forwarded := form("/setup")
	forwarded.Header.Set("X-Forwarded-For", "127.0.0.1")
	call(t, s, forwarded, 403)
	first := form("/setup")
	w := call(t, s, first, 303)
	if saved != "local test example" || w.Header().Get("Location") != "/?setup=workstation" {
		t.Fatal("setup")
	}
	call(t, s, form("/setup"), 403)
	cookie := w.Result().Cookies()[0]
	if cookie.Name != "decklab_admin" || cookie.Secure || !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.MaxAge != 48*3600 {
		t.Fatal("cookie scope")
	}
	check := request("/api/access", "")
	check.AddCookie(cookie)
	if output(t, call(t, s, check, 200))["admin_browser_session"] != true {
		t.Fatal("admin")
	}
	check.Header.Set("Authorization", "Bearer invalid")
	call(t, s, check, 401)
	check.Header.Del("Authorization")
	write := request("/api/share-link", "{}")
	write.AddCookie(cookie)
	call(t, s, write, 403)
	logout := form("/logout")
	logout.AddCookie(cookie)
	call(t, s, logout, 303)
	call(t, s, check, 401)
	login := form("/login?setup=wiring")
	login.TLS = &tls.ConnectionState{}
	login.Header.Set("Origin", "https://"+login.Host)
	after := call(t, s, login, 303)
	if after.Header().Get("Location") != "/?setup=wiring" {
		t.Fatal("lost onboarding step")
	}
	secure := after.Result().Cookies()[0]
	if secure.Name != "decklab_tls_admin" || !secure.Secure || !secure.HttpOnly || secure.SameSite != http.SameSiteStrictMode || secure.MaxAge != 48*3600 {
		t.Fatal("HTTPS login cookie scope")
	}
}

func TestMemberBoundsAndDurableGrantRevocation(t *testing.T) {
	var sent atomic.Int32
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/devices":
			reply(w, 200, object{"devices": []object{{"alive": true, "connection_id": "link", "key": "port"}}})
		case "/api/agent-revoke":
			m, _ := readObject(r.Body, 4096)
			m["sessions_closed"] = true
			if sent.Add(1) == 1 {
				m["revocation_generation"] = 0
			}
			reply(w, 200, m)
		default:
			t.Error(r.URL.Path)
		}
	}, nil)
	owner := func(path, body string) *http.Request { return bearer(request("/api/"+path, body), s.admin()) }
	invite := output(t, call(t, s, owner("collaborators", `{"action":"invite","name":"Test","role":"operator"}`), 201))
	member := call(t, s, request(str(invite, "path"), ""), 303).Result().Cookies()[0]
	user := func(n, body string) *http.Request { r := request("/api/"+n, body); r.AddCookie(member); return r }
	call(t, s, user("agent-share", `{"scope":"connection","key":"port","connection_id":"other"}`), 409)
	call(t, s, user("agent-share", `{"scope":"all","role":"maintainer"}`), 403)
	grant := output(t, call(t, s, user("agent-share", `{"scope":"connection","key":"port","connection_id":"link"}`), 200))
	g := grant["grant"].(object)
	if str(g, "role") != "operator" || str(g, "issuer") == "" {
		t.Fatal("delegation")
	}
	call(t, s, bearer(request("/api/devices", ""), str(grant, "token")), 200)
	data := fmt.Sprintf(`{"id":%q}`, g["id"])
	if output(t, call(t, s, user("agent-revoke", data), 200))["revocation_pending"] != true {
		t.Fatal("false confirmation")
	}
	call(t, s, bearer(request("/api/devices", ""), str(grant, "token")), 401)
	if output(t, call(t, s, owner("agent-revoke", data), 200))["sessions_closed"] != true {
		t.Fatal("missing stop")
	}
	call(t, s, owner("agent-revoke", data), 200)
	if sent.Load() != 2 {
		t.Fatal("duplicate stop")
	}
}

func TestDirectoryScopesAndConnectionRead(t *testing.T) {
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" || r.Header.Get("X-DeckLab-Owner") == "1" || r.Header.Get("X-DeckLab-Actor") == "fake" {
			t.Error("untrusted header")
		}
		if r.URL.Path == "/api/devices" {
			reply(w, 200, object{"registry_degraded": true, "usb_serial_warnings": []string{"other"}, "devices": []object{
				{"serial": "ok", "alive": true, "connection_id": "link", "capture_events": []object{{"connection_id": "other"}, {"connection_id": "link"}}},
				{"serial": "other", "alive": true, "connection_id": "other"},
			}})
		} else {
			q := r.URL.Query()
			if q.Has("serial") || q.Get("connection_id") != "link" || r.Header.Get("X-DeckLab-Connection") != "link" {
				t.Error("attachment")
			}
			reply(w, 200, object{})
		}
	}, nil)
	for _, scope := range []string{"device", "connection"} {
		token := issue(t, s, scope, "operator")
		r := bearer(request("/api/devices", ""), token)
		r.Header.Set("X-DeckLab-Owner", "1")
		r.Header.Set("X-DeckLab-Actor", "fake")
		r.AddCookie(&http.Cookie{Name: "other", Value: "test"})
		m := output(t, call(t, s, r, 200))
		if m["registry_degraded"] != true || has(m, "usb_serial_warnings") || len(m["devices"].([]any)) != 1 {
			t.Fatal(scope)
		}
		if scope == "connection" {
			if len(m["devices"].([]any)[0].(object)["capture_events"].([]any)) != 1 {
				t.Fatal("event")
			}
			call(t, s, bearer(request("/api/serial?key=port&connection_id=wrong&serial=bad", ""), token), 200)
			call(t, s, bearer(request("/api/task-start", `{"kind":"adb-connect","key":"port"}`), token), 403)
		}
		call(t, s, bearer(request("/api/control-slots", ""), token), 403)
		call(t, s, bearer(request("/api/task-start", `{"kind":"file-copy","key":"port"}`), token), 403)
	}
}

func TestSharedTaskReadersRequireCollectorScope(t *testing.T) {
	var scoped bool
	var count int
	id := strings.Repeat("a", 24)
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-DeckLab-Owner") != "0" {
			t.Error("owner")
		}
		if scoped {
			w.Header().Set("X-DeckLab-Task-Scope", "2")
		}
		switch r.URL.Path {
		case "/api/tasks":
			count++
			if r.URL.Query().Get("limit") != "2" || r.URL.Query().Get("offset") != "1" {
				t.Error("pagination was rewritten")
			}
			rows := []object{{"id": "B"}, {"id": "C"}}
			if !scoped {
				rows[0] = object{"kind": "hardware-enter-download", "result": object{"operation": "identify-batch"}}
			}
			reply(w, 200, object{"tasks": rows})
		case "/api/task":
			if scoped {
				reply(w, 404, object{"error": "task not found"})
				return
			}
			reply(w, 200, object{"task": object{"id": id, "kind": "hardware-enter-download", "flash": object{"identify_batch": object{}}}})
		default:
			t.Error("unexpected action")
		}
	}, nil)
	value, _, e := s.cfg.Store.Invite(t.Context(), "test", "operator", false, 300)
	if e != nil {
		t.Fatal(e)
	}
	asMember := func(path, body string) *http.Request {
		r := request(path, body)
		r.AddCookie(&http.Cookie{Name: "decklab_share", Value: value})
		return r
	}
	const page = "/api/tasks?offset=1&limit=2"
	for _, path := range []string{page, "/api/task?id=" + id} {
		response := call(t, s, asMember(path, ""), 503)
		if strings.Contains(response.Body.String(), "identify") {
			t.Fatal("unscoped task data returned")
		}
	}
	if count != 1 {
		t.Fatal("retried unscoped pagination")
	}
	call(t, s, asMember("/api/task-cancel", `{"id":"`+id+`"}`), 404)
	scoped = true
	result := output(t, call(t, s, asMember(page, ""), 200))
	got, _ := json.Marshal(result["tasks"])
	if string(got) != `[{"id":"B"},{"id":"C"}]` || count != 2 {
		t.Fatalf("unexpected pagination %s reads=%d", got, count)
	}
	call(t, s, asMember("/api/task?id="+id, ""), 404)
	call(t, s, asMember("/api/task-cancel", `{"id":"`+id+`"}`), 404)
}

func TestReadBoundaryAndMCP(t *testing.T) {
	marker := ""
	var count int
	s := fixture(t, nil, func(c *Config) {
		c.MCP = func(w http.ResponseWriter, r *http.Request, who Caller) {
			count++
			if r.Header.Get("Cookie") != "" || r.Header.Get("X-DeckLab-MCP-Owner") != "" || who.Scope != "device:maintainer" {
				t.Error("scope")
			}
			current := r.Header.Get("X-DeckLab-MCP-Caller")
			if !strings.HasPrefix(current, "mcpc-") || current == "mcpc-fake" || marker != "" && current != marker {
				t.Error("marker")
			}
			marker = current
			reply(w, 200, object{})
		}
	})
	token := issue(t, s, "device", "maintainer")
	call(t, s, bearer(request("/mcp", "{}"), s.admin()), 401)
	for i := range 20 {
		w := call(t, s, bearer(request("/mcp", fmt.Sprintf(`{"method":"subscriptions/listen","id":%d}`, i)), token), 200)
		if !strings.Contains(w.Body.String(), "subscriptions-unsupported") {
			t.Fatal("listen")
		}
	}
	for range 2 {
		r := bearer(request("/mcp", `{"method":"tools/call"}`), token)
		r.Header.Set("X-DeckLab-MCP-Owner", "1")
		r.Header.Set("X-DeckLab-MCP-Caller", "mcpc-fake")
		call(t, s, r, 200)
	}
	if count != 2 || len(s.mcpSlots) != 0 {
		t.Fatal("MCP slots")
	}
	r := bearer(request("/mcp", "{}"), token)
	r.Header.Set("Origin", "https://other.example.test")
	call(t, s, r, 403)
}

func TestLoopbackHTTPSAndRefusal(t *testing.T) {
	secret := strings.Repeat("q", 40)
	for _, host := range []string{"https://example.test:443", "https://192.0.2.1:8899", "http://127.0.0.1:8899", "https://127.0.0.1"} {
		if _, err := loopbackHTTPS(host, secret, ""); err == nil {
			t.Fatal("accepted invalid local origin", host)
		}
	}
	var sent atomic.Int32
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent.Add(1)
		if r.Header.Get("Authorization") != "Bearer "+secret || r.Header.Get("Cookie") != "" || r.Header.Get("X-Seriald-Actor") != "" || r.Header.Get("X-DeckLab-Actor") != "web" {
			t.Error("invalid backend headers")
		}
		if r.URL.Path == "/api/tasks" {
			w.Header().Set("Location", "/api/devices")
			w.WriteHeader(307)
			return
		}
		w.WriteHeader(401)
	}))
	defer upstream.Close()
	cert := filepath.Join(t.TempDir(), "ca.pem")
	if e := os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: upstream.Certificate().Raw}), 0600); e != nil {
		t.Fatal(e)
	}
	link, e := loopbackHTTPS(upstream.URL, secret, cert)
	if e != nil {
		t.Fatal(e)
	}
	s := fixture(t, nil, func(c *Config) { c.Backend = link })
	r := bearer(request("/api/tasks", ""), s.admin())
	r.AddCookie(&http.Cookie{Name: "one", Value: "dummy"})
	if call(t, s, r, 307).Header().Get("Location") != "" {
		t.Fatal("forwarded redirect")
	}
	call(t, s, bearer(request("/api/devices", ""), s.admin()), 503)
	if sent.Load() != 2 {
		t.Fatal("unexpected retry")
	}
}

func TestAssetsContentHashAndNegotiation(t *testing.T) {
	s := fixture(t, nil, nil)
	path := filepath.Join(s.cfg.StaticRoot, "index.html")
	fetch := func(etag string) *http.Request {
		r := bearer(request("/", ""), s.admin())
		r.TLS = &tls.ConnectionState{}
		r.Header.Set("Accept-Encoding", "gzip,identity;q=0.2")
		r.Header.Set("If-None-Match", etag)
		return r
	}
	var prev string
	stamp := time.Now().Add(-2 * time.Hour)
	for _, content := range []string{"test A", "test B"} {
		os.WriteFile(path, []byte(content), 0600)
		os.Chtimes(path, stamp, stamp)
		w := call(t, s, fetch(prev), 200)
		prev = w.Header().Get("ETag")
		z, e := gzip.NewReader(bytes.NewReader(w.Body.Bytes()))
		if e != nil {
			t.Fatal(e)
		}
		b, e := io.ReadAll(z)
		z.Close()
		if e != nil || string(b) != content {
			t.Fatal("wrong asset")
		}
		call(t, s, fetch(prev), 304)
	}
	r := fetch("")
	r.Header.Set("Accept-Encoding", "*;q=0")
	call(t, s, r, 406)
	call(t, s, bearer(request("/"+url.PathEscape("access"), ""), s.admin()), 404)
}

func TestRetiredClientDownloads(t *testing.T) {
	for _, packaged := range []bool{false, true} {
		t.Run(fmt.Sprintf("packaged=%t", packaged), func(t *testing.T) {
			paths := []string{"decklabctl.py", "serialctl.py", "client-downloads.json"}
			s := fixture(t, nil, func(cfg *Config) {
				for _, name := range paths[:2] {
					if err := os.WriteFile(filepath.Join(cfg.StaticRoot, name), []byte("legacy-client-source"), 0600); err != nil {
						t.Fatal(err)
					}
				}
				if packaged {
					cfg.Updates = &stationupdate.Service{Root: cfg.StaticRoot}
					for _, root := range []string{cfg.StaticRoot, filepath.Join(cfg.StaticRoot, "_internal")} {
						if err := os.MkdirAll(root, 0700); err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(filepath.Join(root, "client-downloads.json"), []byte(`{"decklabctl.py":"legacy-client-bundle"}`), 0600); err != nil {
							t.Fatal(err)
						}
					}
				}
			})
			for _, name := range paths {
				for _, method := range []string{"GET", "HEAD"} {
					for _, owner := range []bool{false, true} {
						req := request("/"+name, "")
						req.Method = method
						want := http.StatusUnauthorized
						if owner {
							bearer(req, s.admin())
							want = http.StatusNotFound
						}
						reply := call(t, s, req, want)
						if reply.Header().Get("Content-Disposition") != "" || strings.Contains(reply.Body.String(), "legacy-client-") {
							t.Fatalf("served retired client via %s /%s", method, name)
						}
					}
				}
			}
		})
	}
}

func TestCaseDebugGrantRequiresLiveIdentifiedBoard(t *testing.T) {
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/devices" {
			t.Error(r.URL)
		}
		reply(w, 200, object{"devices": []object{
			{"key": "port", "serial": "ok", "connection_id": "live", "alive": true},
			{"key": "loose", "serial": "unverified", "connection_id": "live", "management_mode": "port", "alive": true},
			{"key": "unplugged", "serial": "gone", "connection_id": "live", "alive": false},
		}})
	}, nil)
	owner, err := s.cfg.Store.OpenAdmin(t.Context(), s.admin())
	if err != nil {
		t.Fatal(err)
	}
	const body = `{"scope":"team-cases","role":"debugger","key":"port","serial":"ok","connection_id":"live","confirmed":true,"case_code":"CASE_1","ttl":99999}`
	issue := func(data string, status int) object {
		t.Helper()
		r := request("/api/agent-share", data)
		r.TLS = &tls.ConnectionState{}
		r.Header.Set("Origin", "https://"+r.Host)
		r.AddCookie(&http.Cookie{Name: s.cookieName(r, "admin"), Value: owner})
		return output(t, call(t, s, r, status))
	}
	issue(strings.Replace(body, "true", "false", 1), 400)
	issue(strings.Replace(body, "live", "old", 1), 409)
	issue(strings.Replace(body, "ok", "missing", 1), 409)
	issue(strings.NewReplacer("port", "loose", "ok", "unverified").Replace(body), 409)
	issue(strings.NewReplacer("port", "unplugged", "ok", "gone").Replace(body), 409)
	result := issue(body, 200)
	g, err := s.cfg.Store.Lookup(t.Context(), str(result, "token"), "mcp", nil)
	if err != nil || g.Scope != stationaccess.CaseScope || g.Role != stationaccess.CaseDebugRole || g.Serial != "ok" || g.Connection != "" || g.Key != "" || g.CaseCode != "CASE_1" || g.Expires == nil || *g.Expires-g.Created != stationaccess.CaseTTL {
		t.Fatal(err, g)
	}
}
