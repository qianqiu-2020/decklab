//go:build decklab_registry_slice

package stationweb

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationagent"
	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/stationupdate"
	"decklab/mcp-gateway/internal/stationvisual"
)

func TestVisualNativeWebAuthorization(t *testing.T) {
	board := object{"key": "demo", "serial": "BOARD", "connection_id": "current", "alive": true}
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/devices" {
			t.Error("unexpected route", r.URL.Path)
		}
		reply(w, 200, object{"devices": []object{board}})
	}, func(c *Config) {
		if e := ConfigureAgent(c, AgentOptions{Base: c.StaticRoot, Root: c.StaticRoot}); e != nil {
			t.Fatal(e)
		}
	})
	defer s.CloseAgent()
	if e := os.WriteFile(filepath.Join(s.cfg.Agent.Base, "visual-cases.json"), []byte(`{"gui_checks":[{"id":"UI","title":"Read","steps":"Observe","assertion":"Visible","session":"desktop","desktop":"observe"}]}`), 0600); e != nil {
		t.Fatal(e)
	}
	grant := func(serial, role string) string {
		tok, _, e := s.cfg.Store.Issue(t.Context(), stationaccess.GrantRequest{Scope: "device", Serial: serial, Role: role})
		if e != nil {
			t.Fatal(e)
		}
		return tok
	}
	user := grant("BOARD", "")
	maintainer := grant("BOARD", "maintainer")
	all := issue(t, s, "all", "maintainer")
	other := grant("OTHER", "maintainer")
	owner := s.admin()
	api := func(auth, path string, d object, status int) object {
		body := ""
		if d != nil {
			b, _ := json.Marshal(d)
			body = string(b)
		}
		r := request(path, body)
		r.Header.Set("Authorization", "Bearer "+auth)
		return output(t, call(t, s, r, status))
	}
	path := "/api/visual-login-account"
	get := path + "?key=demo&connection_id=current"
	p := object{"key": "demo", "connection_id": "current", "action": "save", "username": "demo", "password": stationagent.NewID(), "allow_mcp": true, "expected_revision": ""}
	api(user, get, nil, 403)
	api(other, get, nil, 409)
	api(user, path, p, 403)
	api(other, path, p, 409)
	api(all, get+"&serial=OTHER", nil, 409)
	saved := api(maintainer, path, p, 200)
	if saved["username"] != "demo" || saved["password"] != nil || len(str(saved, "revision")) != 64 {
		t.Fatal("missing private revision or password leak")
	}
	api(owner, path, p, 409)
	view := api(maintainer, get, nil, 200)
	legacy := agentObject(view["saved_account"])
	if view["username"] != stationvisual.TestUser || view["revision"] == saved["revision"] || view["password"] != nil || view["allow_mcp"] != true ||
		legacy["username"] != "demo" || legacy["revision"] != saved["revision"] || legacy["password"] != nil || legacy["allow_mcp"] != true || legacy["can_edit"] == false {
		t.Fatal("incorrect maintainer account summary")
	}
	p["expected_revision"] = saved["revision"]
	p["allow_mcp"] = false
	if summary := api(all, path, p, 200); summary["username"] != "demo" || summary["password"] != nil || summary["allow_mcp"] != false || summary["revision"] == saved["revision"] {
		t.Fatal("all-device maintainer could not update the account safely")
	}
	if api(user, "/api/visual-case-catalog", nil, 200)["can_edit"] != false {
		t.Fatal("device can edit catalogue")
	}
	api(user, "/api/visual-case-definition", object{"action": "save"}, 403)
	id := stationagent.NewID()
	run := object{"run_id": id, "board": board, "stage": "desktop", "state": "completed", "cases": []object{{"id": "UI", "title": "Read"}}, "results": []object{}, "created": 1, "principal": "different", "case_turns": object{}}
	raw, _ := json.Marshal(run)
	dir := filepath.Join(s.cfg.Agent.Base, "visual-runs", id)
	if e := os.MkdirAll(dir, 0700); e != nil {
		t.Fatal(e)
	}
	if e := stationowner.ReplacePrivate(filepath.Join(dir, "run.json"), raw, nil); e != nil {
		t.Fatal(e)
	}
	route := "/api/visual-case-run?run_id=" + id
	api(user, route, nil, 404)
	api(other, route, nil, 404)
	data := api(maintainer, route, nil, 200)
	if data["state"] != "completed" || data["principal"] != nil || data["case_turns"] != nil {
		t.Fatal("archive scope leak")
	}
	api(other, "/api/visual-case-run?serial=BOARD", nil, 403)
	api(maintainer, "/api/visual-case-run?serial=BOARD", nil, 200)
	api(all, "/api/visual-case-run?serial=BOARD", nil, 200)
	api(all, route, nil, 200)
	api(all, "/api/board-visual-test?chat_id="+id+"&turn_id="+id, nil, 400)
	replay := "/api/visual-case-replay?run_id=" + id + "&case_id=UI"
	api(other, replay, nil, 404)
	api(user, replay, nil, 200)
	api(owner, "/api/board-visual-test?chat_id="+id+"&turn_id="+id, nil, 403)
	secretPayload, _ := json.Marshal(p)
	unsafe := request(path, string(secretPayload))
	unsafe.RemoteAddr = "192.0.2.10:4096"
	unsafe.Header.Set("Authorization", "Bearer "+owner)
	rejection := call(t, s, unsafe, 403)
	if bytes.Contains(rejection.Body.Bytes(), []byte(str(p, "password"))) {
		t.Fatal("password echoed by refusal")
	}
}

// Web may read finished history from disk. A running receipt needs the
// private Agent's active map, including after Web or the Agent restarts.
func TestVisualHistoryPrivateAgent(t *testing.T) {
	base := t.TempDir()
	board := object{"key": "port", "serial": "ok", "connection_id": "link", "alive": true}
	s := agentFixture(t, AgentOptions{Base: base, Root: base}, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/api/devices" {
			t.Errorf("replayed an operation: %s", r.URL.Path)
		}
		reply(w, 200, object{"devices": []object{board}})
	})
	connect := func() (*stationvisual.Service, func()) {
		t.Helper()
		cfg := s.cfg
		if err := ConfigureAgent(&cfg, AgentOptions{Base: base, Root: base, worker: true}); err != nil {
			t.Fatal(err)
		}
		worker, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(worker.CloseAgent)
		server := httptest.NewServer(http.HandlerFunc(worker.agentPrivate))
		t.Cleanup(server.Close)
		s.cfg.Agent.link = &Link{origin: server.URL, transport: server.Client().Transport}
		return worker.visualService(), server.Close
	}
	private, stop := connect()
	catalog := `{"gui_checks":[{"id":"UI","title":"Read","steps":"Observe","assertion":"Visible","session":"desktop","desktop":"observe"}]}`
	if err := os.WriteFile(filepath.Join(base, "visual-cases.json"), []byte(catalog), 0600); err != nil {
		t.Fatal(err)
	}
	data, err := private.Catalogue()
	if err != nil {
		t.Fatal(err)
	}
	id := stationagent.NewID()
	in := object{"key": "port", "connection_id": "link", "stage": "desktop", "case_id": "UI", "run_id": id, "revision": data["revision"]}
	unblock, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	if _, err := private.Start(in, "web", board, false, nil, func(context.Context) (*stationvisual.Model, error) {
		<-unblock.Done()
		return nil, unblock.Err()
	}); err != nil {
		t.Fatal(err)
	}
	const path = "/api/visual-case-run"
	token := issue(t, s, "device", "maintainer")
	query := func(q string, status int) object {
		t.Helper()
		return output(t, call(t, s, bearer(request(path+"?"+q, ""), token), status))
	}
	check := func(state string) {
		t.Helper()
		runs := query("serial=ok", 200)["runs"].([]any)
		if len(runs) != 1 || agentObject(runs[0])["run_id"] != id || agentObject(runs[0])["state"] != state || query("run_id="+id, 200)["state"] != state {
			t.Fatal("history and detail disagree", state, runs)
		}
	}
	check("running")
	chats, err := stationagent.OpenChats(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	defer chats.Close()
	turn := stationagent.NewID()
	if err := chats.Begin(t.Context(), object{"chat_id": id, "turn_id": turn, "source": "visual", "message": "Read"}); err != nil {
		t.Fatal(err)
	}
	if err := chats.Partial(t.Context(), turn, "partial"); err != nil {
		t.Fatal(err)
	}
	if err := chats.Event(t.Context(), turn, object{"step": 1, "tool": "capture_desktop"}); err != nil {
		t.Fatal(err)
	}
	chat := "/api/device-agent/chats?chat_id=" + id
	checkChat := func(state string) {
		t.Helper()
		for _, suffix := range []string{"", "&turn_id=" + turn} {
			data := output(t, call(t, s, bearer(request(chat+suffix, ""), s.admin()), 200))
			row := agentObject(data["turn"])
			if suffix == "" {
				row = agentObject(data["turns"].([]any)[0])
			}
			if data["visual_run_state"] != state || row["state"] != state || row["id"] != turn || row["answer"] != "partial" || len(row["events"].([]any)) != 1 {
				t.Errorf("assistant archive = %s/%s, want %s and partial evidence", data["visual_run_state"], row["state"], state)
			}
		}
	}
	checkChat("running")
	query("serial=foreign", 403)
	file := filepath.Join(base, "visual-runs", id, "run.json")
	running, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	for deadline := time.Now().Add(4 * time.Second); !private.Idle(); {
		if time.Now().After(deadline) {
			t.Fatal("worker did not stop")
		}
		time.Sleep(time.Millisecond)
	}
	stop()
	check("failed") // the completed archive is readable without a worker
	failed, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate losing the worker after the initial durable receipt.
	if err := stationowner.ReplacePrivate(file, running, nil); err != nil {
		t.Fatal(err)
	}
	query("serial=foreign", 403)
	query("serial=ok", 503)
	query("run_id="+id, 503)
	body := agentBody(in)
	call(t, s, bearer(request(path, body), s.admin()), 503)
	// The replacement process has no desktop worker. It can recover a
	// previous request but must not register a new one.
	s.cfg.Updates = &stationupdate.Service{Platform: "darwin", Root: base}
	next, _ := connect()
	check("interrupted")
	checkChat("interrupted")
	reread := output(t, call(t, s, bearer(request(path, body), s.admin()), 202))
	if reread["run_id"] != id || reread["state"] != "interrupted" || !next.Idle() {
		t.Fatal("replayed an interrupted run")
	}
	for _, stage := range []string{"desktop", "team-desktop"} {
		in["run_id"], in["stage"] = stationagent.NewID(), stage
		if stage == "team-desktop" {
			in["case_id"], in["visual_sha256"] = "TX-42", data["revision"]
		}
		if got := output(t, call(t, s, bearer(request(path, agentBody(in)), s.admin()), 409)); got["code"] != "desktop-component-missing" || !next.Idle() {
			t.Fatal("submitted a new run without a desktop worker", got["code"])
		}
	}
	check("interrupted")
	// A missing worker cannot confirm a live or interrupted turn. Check
	// access and the requested turn locally before contacting it once.
	calls := 0
	s.cfg.Agent.link.transport = backendFn(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method != "GET" || r.URL.RequestURI() != chat {
			t.Fatal("unexpected request during recovery")
		}
		return nil, context.DeadlineExceeded
	})
	call(t, s, bearer(request(chat, ""), token), 404)
	call(t, s, bearer(request(chat+"&turn_id="+stationagent.NewID(), ""), s.admin()), 404)
	call(t, s, bearer(request(chat, ""), s.admin()), 503)
	// Restoring a finished archive needs no worker, even for partial output.
	if err := chats.Finish(t.Context(), turn, object{"answer": "partial"}, 500); err != nil {
		t.Fatal(err)
	}
	if err := stationowner.ReplacePrivate(file, failed, nil); err != nil {
		t.Fatal(err)
	}
	checkChat("failed")
	// Older visual chats may not have a corresponding suite archive.
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	legacy := output(t, call(t, s, bearer(request(chat+"&turn_id="+turn, ""), s.admin()), 200))
	if legacy["visual_run_state"] != nil || agentObject(legacy["turn"])["answer"] != "partial" {
		t.Fatal("lost a saved turn without a suite record")
	}
	if calls != 1 {
		t.Fatalf("worker requests = %d, want 1", calls)
	}
}

func TestVisualMacMissingDesktopPreview(t *testing.T) {
	board := object{"key": "port", "serial": "ok", "connection_id": "link", "alive": true}
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/api/devices" {
			t.Errorf("unexpected request: %s", r.URL.Path)
		}
		reply(w, 200, object{"devices": []object{board}})
	}, func(c *Config) {
		c.Updates = &stationupdate.Service{Platform: "darwin", Root: c.StaticRoot}
		if err := ConfigureAgent(c, AgentOptions{Base: c.StaticRoot, Root: c.StaticRoot}); err != nil {
			t.Fatal(err)
		}
	})
	defer s.CloseAgent()
	catalog := `{"gui_checks":[{"id":"UI","title":"Read","steps":"Observe","assertion":"Visible","session":"desktop","desktop":"observe"}]}`
	if err := os.WriteFile(filepath.Join(s.cfg.Agent.Base, "visual-cases.json"), []byte(catalog), 0600); err != nil {
		t.Fatal(err)
	}
	auth := s.admin()
	cat := output(t, call(t, s, bearer(request("/api/visual-case-catalog", ""), auth), 200))
	if cat["desktop_available"] != false || cat["desktop_usb_supported"] != true || cat["session_handoff_supported"] != true {
		t.Fatal("a missing desktop worker must not change protocol support")
	}
	preview := func(step object, status int) object {
		t.Helper()
		body := object{"key": "port", "serial": "ok", "connection_id": "link", "action": "preview", "plan": object{"name": "demo", "steps": []object{step}}}
		return output(t, call(t, s, bearer(request("/api/case-plans", agentBody(body)), auth), status))
	}
	d := preview(object{"kind": "visual", "case_id": "UI", "stage": "desktop", "catalogue_revision": cat["revision"]}, 409)
	if d["error"] != "此工位尚未安装桌面组件" {
		t.Fatal("missing desktop worker not reported", d["error"])
	}
	preview(object{"kind": "check", "channels": []string{"serial"}, "systems": []string{"debian"}}, 200)
	device := issue(t, s, "device", "")
	task := object{"key": "port", "connection_id": "link", "message": "Observe", "assertion": "Visible", "desktop": "observe",
		"execution_lease": object{"id": stationagent.NewID(), "generation": 1, "token": stationagent.NewID()}}
	if got := output(t, call(t, s, bearer(request("/api/board-visual-test", agentBody(task)), device), 409)); got["code"] != "desktop-component-missing" {
		t.Fatal("ad hoc desktop request did not fail at admission", got["code"])
	}
}
