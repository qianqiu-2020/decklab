//go:build decklab_registry_slice

package stationweb

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationagent"
	"decklab/mcp-gateway/internal/stationcases"
)

func agentBody(v object) string { b, _ := json.Marshal(v); return string(b) }
func agentSettings(t *testing.T) {
	t.Helper()
	for _, k := range []string{"KEY", "MODEL", "URL", "HTTPS_PROXY"} {
		t.Setenv("DECKLAB_DEVICE_AGENT_"+k, "")
	}
}
func agentFixture(t *testing.T, o AgentOptions, backend http.HandlerFunc) *Server {
	t.Helper()
	agentSettings(t)
	s := fixture(t, backend, func(c *Config) {
		store, e := stationaccess.Open(t.Context(), filepath.Join(o.Base, "agent-grants.sqlite3"))
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { store.Close() })
		c.Store = store
		if e = ConfigureAgent(c, o); e != nil {
			t.Fatal(e)
		}
	})
	t.Cleanup(s.CloseAgent)
	return s
}
func startPrivateAgent(t *testing.T, s *Server, o AgentOptions) func() {
	t.Helper()
	return startPrivateAgentWith(t, s, o, nil)
}
func startPrivateAgentWith(t *testing.T, s *Server, o AgentOptions, local *LocalAgent) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	ready := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- ServeAgent(ctx, o, Config{Backend: s.cfg.Backend, LocalAgent: local}, func() { close(ready) })
	}()
	select {
	case <-ready:
	case e := <-done:
		cancel()
		t.Fatal("private worker startup", e)
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("private worker unavailable")
	}
	stopped := false
	closeWorker := func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		select {
		case e := <-done:
			if e != nil {
				t.Error(e)
			}
		case <-time.After(5 * time.Second):
			t.Error("worker did not exit")
		}
	}
	t.Cleanup(closeWorker)
	return closeWorker
}
func TestSetupWorkerRequiresPrivateRoute(t *testing.T) {
	link := stationcases.SetupBinding{Plan: strings.Repeat("d", 24), Step: 3, Profile: "GUI-02", Device: "demo:3", Key: "demo", Serial: "sample", Connection: "current", Boot: "00000000-0000-0000-0000-000000000001"}
	for _, internal := range []bool{false, true} {
		s := &Server{}
		calls := 0
		s.cfg.Agent.link = &Link{origin: "https://worker.example.test", transport: backendFn(func(req *http.Request) (*http.Response, error) {
			calls++
			var got stationcases.SetupBinding
			if internal {
				if req.URL.Path != setupVisualRun || json.Unmarshal([]byte(req.Header.Get(setupHeader)), &got) != nil || got != link {
					t.Fatal("lost reviewed setup binding")
				}
			} else if req.URL.Path != usbVisualRun || len(req.Header.Values(setupHeader)) != 0 {
				t.Fatal("forwarded a client assertion")
			}
			// Simulate an older worker. Never fall back to ordinary USB.
			w := httptest.NewRecorder()
			w.WriteHeader(404)
			return w.Result(), nil
		})}
		r := request("/api/visual-case-run", agentBody(object{"stage": "team-setup", "desktop_transport": "usb"}))
		r.Header.Set(setupHeader, agentBody(object{"Plan": link.Plan}))
		if internal {
			r = r.WithContext(stationcases.WithSetupBinding(r.Context(), link))
		}
		out := httptest.NewRecorder()
		s.agentProxy(out, r, principal{owner: true})
		if out.Code != 404 || calls != 1 {
			t.Fatal("unexpected fallback", out.Code, calls)
		}
	}
}

func TestAgentWorkerTLSAndPrincipalMatrix(t *testing.T) {
	// Reserve the test certificate and port locally. The worker then opens its
	// own HTTPS listener with a per-run token and the same private trust root.
	cert := httptest.NewTLSServer(nil)
	roots := x509.NewCertPool()
	roots.AddCert(cert.Certificate())
	base := t.TempDir()
	o := AgentOptions{Base: base, Root: base, URL: cert.URL, Token: stationagent.NewID(), TLS: cert.TLS.Clone(), RootCAs: roots}
	cert.Close()
	s := agentFixture(t, o, nil)
	stop := startPrivateAgent(t, s, o)
	client := http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}, DisableKeepAlives: true}}
	for _, test := range []struct {
		path, token string
		status      int
	}{{"/healthz", "", 403}, {"/healthz", o.Token, 200}, {"/api/device-agent", o.Token, 403}, {"/api/devices", o.Token, 403}} {
		r, _ := http.NewRequest("GET", o.URL+test.path, nil)
		r.Header.Set(runnerToken, test.token)
		res, e := client.Do(r)
		if e != nil {
			t.Fatal(e)
		}
		res.Body.Close()
		if res.StatusCode != test.status {
			t.Fatal("private worker authentication", res.StatusCode)
		}
	}
	owner := s.admin()
	if v := output(t, call(t, s, bearer(request("/api/device-agent", ""), owner), 200)); v["visual_cases"] != false || v["case_tools"] != true {
		t.Fatal("missing graphical runner should not disable case authoring")
	}
	exe := "decklab-visual-runner"
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	if err := os.WriteFile(filepath.Join(base, exe), nil, 0700); err != nil {
		t.Fatal(err)
	}
	maintainer := issue(t, s, "device", "maintainer")
	all := issue(t, s, "all", "maintainer")
	observer := issue(t, s, "device", "observer")
	operator := issue(t, s, "device", "operator")
	connection := issue(t, s, "connection", "maintainer")
	for _, test := range []struct {
		token   string
		status  int
		manager bool
	}{{owner, 200, true}, {maintainer, 200, false}, {all, 200, false}, {observer, 403, false}, {operator, 403, false}, {connection, 403, false}} {
		r := bearer(request("/api/device-agent", ""), test.token)
		// An external runner assertion must not promote the authenticated caller.
		r.Header.Set(runnerOwner, "1")
		r.Header.Set(runnerToken, o.Token)
		v := output(t, call(t, s, r, test.status))
		if (v["port_commands"] == true) != (test.token == owner || test.token == all) {
			t.Fatal("incorrect port command scope")
		}
		if has(v, "url") != test.manager || has(v, "config_revision") != test.manager {
			t.Fatal("model settings exposed")
		}
		if test.status == 200 {
			// This fixture has no bundled Mac desktop worker.
			if runtime.GOOS == "darwin" && v["desktop_available"] != false ||
				v["visual_cases"] != (test.manager && runtime.GOOS != "darwin") || v["case_tools"] != test.manager ||
				v["board_commands"] != true || v["terminal_observe"] != true {
				t.Fatal("assistant tools do not reflect the caller and installed components", v)
			}
		}
		if !test.manager {
			for _, path := range []string{"/api/device-agent/config", "/api/device-agent/runtime"} {
				call(t, s, bearer(request(path, "{}"), test.token), 403)
			}
		}
	}
	if err := os.WriteFile(filepath.Join(base, "visual-cases.json"), []byte(`{"gui_checks":[{"id":"OTHER","title":"Other","steps":"Observe","assertion":"Visible","session":"desktop","desktop":"observe"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	body := agentBody(object{"stage": "team-setup", "desktop_transport": "usb"})
	for _, token := range []string{owner, maintainer, all} {
		catalogue := output(t, call(t, s, bearer(request("/api/visual-case-catalog", ""), token), 200))
		if catalogue["desktop_usb_supported"] != true || catalogue["session_handoff_supported"] != true || catalogue["pinyin_input_supported"] != true || catalogue["debian_release_k1_login"] != false ||
			catalogue["desktop_checks_supported"] != false || has(catalogue, "desktop_workflows") {
			t.Fatal("unexpected USB capability", catalogue)
		}
		// A new worker must route the private path to visual board validation.
		r := bearer(request("/api/visual-case-run", body), token)
		r.Header.Set(sequenceHeader, "not a trusted link")
		r.Header.Set(setupHeader, "not a trusted link")
		out := output(t, call(t, s, r, 400))
		if out["error"] != "请选择在线板卡及当前连接" {
			t.Fatal("USB launch did not reach the worker", out)
		}
	}
	for _, token := range []string{operator, observer, connection} {
		call(t, s, bearer(request("/api/visual-case-catalog", ""), token), 403)
		call(t, s, bearer(request("/api/visual-case-run", body), token), 403)
	}
	linked := bearer(request("/api/visual-case-run", body), owner)
	ctx := stationcases.WithLoginSequence(linked.Context(), stationcases.LoginSequence{Plan: strings.Repeat("a", 24), Step: 1, Handoff: "lock"})
	linked.Header.Set(sequenceHeader, "do not forward")
	if got := output(t, call(t, s, linked.WithContext(ctx), 400)); got["error"] != "请选择在线板卡及当前连接" {
		t.Fatal("trusted sequence did not reach worker", got)
	}
	setup := stationcases.SetupBinding{Plan: strings.Repeat("c", 24), Step: 2, Profile: "GUI-01", Device: "demo:3", Serial: "board", Connection: "current", Key: "example"}
	linked = bearer(request("/api/visual-case-run", body), owner)
	linked.Header.Set(setupHeader, "do not forward")
	if got := output(t, call(t, s, linked.WithContext(stationcases.WithSetupBinding(linked.Context(), setup)), 400)); got["error"] != "请选择在线板卡及当前连接" {
		t.Fatal("trusted setup did not reach worker", got)
	}
	mixed := bearer(request("/api/visual-case-run", body), owner)
	call(t, s, mixed.WithContext(stationcases.WithSetupBinding(ctx, setup)), 409)
	pinyin := bearer(request("/api/visual-case-run", agentBody(object{"stage": "team-login-desktop", "desktop_transport": "usb"})), owner)
	pin := stationcases.LoginSequence{Plan: strings.Repeat("e", 24), Step: 2, Release: &stationcases.LoginBinding{Profile: stationcases.PinyinCheck, Serial: "demo", Device: "demo:1", Connection: "current", Key: "sample"}}
	if got := output(t, call(t, s, pinyin.WithContext(stationcases.WithLoginSequence(pinyin.Context(), pin)), 400)); got["error"] != "请选择在线板卡及当前连接" {
		t.Fatal("private login did not reach worker", got)
	}
	if agentPath(usbVisualRun) || agentPath(sequenceVisualRun) || agentPath(setupVisualRun) || agentPath(releaseLoginRun) {
		t.Fatal("private launch was added as a public route")
	}
	state := output(t, call(t, s, bearer(request("/api/device-agent", ""), owner), 200))
	key := stationagent.NewID()
	rev := stationagent.NewID()
	data := object{"url": "https://models.example.test", "expected_revision": state["config_revision"], "request_id": rev, "key": key}
	remote := bearer(request("/api/device-agent/config", agentBody(data)), owner)
	remote.RemoteAddr = "192.0.2.1:1024"
	call(t, s, remote, 403)
	saved := call(t, s, bearer(request("/api/device-agent/config", agentBody(data)), owner), 200)
	if strings.Contains(saved.Body.String(), key) || output(t, saved)["config_revision"] != rev {
		t.Fatal("credential exposure or missing save")
	}
	if output(t, call(t, s, bearer(request("/api/device-agent/config", agentBody(data)), owner), 409))["code"] != "model-endpoint-changed" {
		t.Fatal("stale save was accepted")
	}
	token, m, e := s.cfg.Store.Invite(t.Context(), "helper", "maintainer", false, 3600)
	if e != nil {
		t.Fatal(e)
	}
	member := func(path, body string) *http.Request {
		r := request(path, body)
		r.AddCookie(&http.Cookie{Name: "decklab_share", Value: token})
		return r
	}
	if output(t, call(t, s, member("/api/device-agent", ""), 200))["can_configure"] != false {
		t.Fatal("member configuration")
	}
	cross := member("/api/device-agent", "{}")
	cross.Header.Set("Sec-Fetch-Site", "cross-site")
	call(t, s, cross, 403)
	c, e := stationagent.OpenChats(t.Context(), base)
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	chat, turn := stationagent.NewID(), stationagent.NewID()
	doc := object{"principal": "collaborator/" + m.ID, "principal_name": m.Name, "chat_id": chat, "turn_id": turn, "message": "demo", "source": "web"}
	if e = c.Begin(t.Context(), doc); e != nil {
		t.Fatal(e)
	}
	png := []byte("\x89PNG\r\n\x1a\n")
	if ok, e := c.SaveFrame(t.Context(), turn, object{"id": "frame"}, base64.StdEncoding.EncodeToString(png)); e != nil || !ok {
		t.Fatal("frame save", e)
	}
	query := fmt.Sprintf("?chat_id=%s&turn_id=%s", chat, turn)
	if agentObject(output(t, call(t, s, member("/api/device-agent/chats"+query, ""), 200))["turn"])["state"] != "running" {
		t.Fatal("live turn")
	}
	for _, path := range []string{"/api/device-agent/chats" + query, "/api/device-agent/frame" + query + "&frame_id=frame"} {
		call(t, s, bearer(request(path, ""), maintainer), 404)
	}
	if e = c.Finish(t.Context(), turn, object{"answer": "done"}, 200); e != nil {
		t.Fatal(e)
	}
	stop()
	if agentObject(output(t, call(t, s, bearer(request("/api/device-agent/chats"+query, ""), owner), 200))["turn"])["answer"] != "done" {
		t.Fatal("archive unavailable during worker restart")
	}
	if w := call(t, s, member("/api/device-agent/frame"+query+"&frame_id=frame", ""), 200); w.Header().Get("Content-Type") != "image/png" || w.Body.String() != string(png) {
		t.Fatal("original screenshot unavailable")
	}
	if _, e = s.cfg.Store.Change(t.Context(), m, true); e != nil {
		t.Fatal(e)
	}
	call(t, s, member("/api/device-agent/chats"+query, ""), 401)
	call(t, s, bearer(request("/api/device-agent", ""), owner), 503)
	if _, e = os.Stat(filepath.Join(base, "fleet-node.sqlite3")); !os.IsNotExist(e) {
		t.Fatal("worker started a second registration")
	}
}
func TestAgentAdmissionAndRequestScope(t *testing.T) {
	base := t.TempDir()
	s := agentFixture(t, AgentOptions{Base: base, Root: base}, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/devices" {
			t.Fatal("unexpected board change")
		}
		reply(w, 200, object{"devices": []object{{"key": "board", "serial": "other", "connection_id": "link", "alive": true}}})
	})
	maintainer := issue(t, s, "device", "maintainer")
	call(t, s, bearer(request("/api/device-agent/check", `{"key":"board","connection_id":"link"}`), maintainer), 404)
	call(t, s, bearer(request("/api/board-agent", `{"key":"board","connection_id":"link","message":"status"}`), s.admin()), 403)
	for _, extra := range []object{{"desktop": "interact"}, {"allow_board_commands": true}, {"share_terminal": true}, {"allow_visual_cases": true}, {"browser_execution": true}, {"stream_answer": true}, {"include_screenshot": true}, {"chat_id": stationagent.NewID()}} {
		extra["key"] = "board"
		extra["connection_id"] = "link"
		extra["message"] = "inspect"
		call(t, s, bearer(request("/api/board-agent", agentBody(extra)), maintainer), 400)
	}
	for _, msg := range []string{`{"message":" " }`, `{"message":"test","desktop":123}`, `{"message":"test","key":false}`, `{"message":"a","message":"b"}`, `{"message":"test","share_serial":"true"}`} {
		call(t, s, bearer(request("/api/device-agent", msg), s.admin()), 400)
	}
	v := output(t, call(t, s, bearer(request("/api/device-agent/check", "{}"), s.admin()), 200))
	if v["ready"] != false || v["runtime"] != "unconfigured" {
		t.Fatal("unconfigured runtime")
	}
}

func TestReleaseLoginWorkerCannotDowngrade(t *testing.T) {
	binding := &stationcases.LoginBinding{Key: "demo", Serial: "sample", Device: "demo:3", Connection: "current", Profile: "GUI-27"}
	link := stationcases.LoginSequence{Plan: strings.Repeat("e", 24), Step: 2, Handoff: "verify-empty", Release: binding}
	for _, test := range []struct {
		mode, route string
		status      int
	}{
		{"normal", releaseLoginRun, 404},
		{"injected", usbVisualRun, 404},
		{"ambiguous", "", 409},
		{"wrong-stage", "", 409},
	} {
		t.Run(test.mode, func(t *testing.T) {
			s := &Server{}
			calls := 0
			s.cfg.Agent.link = &Link{origin: "https://worker.example.test", transport: backendFn(func(req *http.Request) (*http.Response, error) {
				calls++
				if req.URL.Path != test.route || req.Header.Get(setupHeader) != "" {
					t.Fatal(req.URL.Path)
				}
				var got stationcases.LoginSequence
				if test.mode == "normal" {
					if json.Unmarshal([]byte(req.Header.Get(sequenceHeader)), &got) != nil || !got.ValidRelease() || *got.Release != *binding || got.Plan != link.Plan {
						t.Fatal("lost login binding")
					}
				} else if req.Header.Get(sequenceHeader) != "" {
					t.Fatal("forwarded untrusted header")
				}
				w := httptest.NewRecorder()
				w.WriteHeader(404)
				return w.Result(), nil
			})}
			stage := "team-login"
			if test.mode == "wrong-stage" {
				stage = "team-login-desktop"
			}
			r := request("/api/visual-case-run", agentBody(object{"stage": stage, "desktop_transport": "usb"}))
			r.Header.Set(sequenceHeader, "untrusted")
			if test.mode != "injected" {
				r = r.WithContext(stationcases.WithLoginSequence(r.Context(), link))
			}
			if test.mode == "ambiguous" {
				r = r.WithContext(stationcases.WithSetupBinding(r.Context(), stationcases.SetupBinding{}))
			}
			w := httptest.NewRecorder()
			s.agentProxy(w, r, principal{owner: true})
			if w.Code != test.status || calls > 1 || (calls == 0) != (test.route == "") {
				t.Fatal("unexpected fallback", w.Code, calls)
			}
		})
	}
}
