//go:build decklab_registry_slice && (linux || darwin)

package stationweb

import (
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationagent"
	"decklab/mcp-gateway/internal/stationapi"
	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/stationupdate"
)

// These tests run each provider in a fresh child. Trust only its fixture
// certificate there, including on macOS where SSL_CERT_FILE is not used.
func trustTestProvider(provider *httptest.Server) {
	roots := x509.NewCertPool()
	roots.AddCert(provider.Certificate())
	x509.SetFallbackRoots(roots)
}

// Exercise the independent worker with a real Unix socket and a TLS-only
// provider fixture. Isolate root certificates and proxy variables from the host.
func isolatedProvider(t *testing.T) bool {
	t.Helper()
	if os.Getenv("DECKLAB_AGENT_TEST_CHILD") != "1" {
		exe, e := os.Executable()
		if e != nil {
			t.Fatal(e)
		}
		home, e := os.MkdirTemp(os.TempDir(), "aw-")
		if e != nil {
			t.Fatal(e)
		}
		defer os.RemoveAll(home)
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, exe, "-test.run=^"+t.Name()+"$")
		cmd.Dir = home
		cmd.Env = []string{"DECKLAB_AGENT_TEST_CHILD=1", "HOME=" + home, "TMPDIR=" + home, "GOMAXPROCS=2", "NO_PROXY=127.0.0.1", "GODEBUG=x509usefallbackroots=1"}
		if out, e := cmd.CombinedOutput(); e != nil {
			t.Fatalf("isolated worker %v\n%s", e, out)
		}
		return false
	}
	return true
}
func TestAgentPrivateLiveAndArchived(t *testing.T) {
	if !isolatedProvider(t) {
		return
	}
	base := t.TempDir()
	o := AgentOptions{Base: base, Root: base, Socket: filepath.Join(os.TempDir(), "a.sock")}
	png := []byte("\x89PNG\r\n\x1a\noriginal pixels")
	image := base64.StdEncoding.EncodeToString(png)
	var opened, captured, stopped, called atomic.Int32
	s := agentFixture(t, o, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get(runnerOwner) != "" || r.Header.Get("Cookie") != "" {
			t.Error("public principal forwarded to collector")
		}
		switch r.URL.Path {
		case "/api/devices":
			reply(w, 200, object{"devices": []object{{"key": "board", "serial": "ok", "alive": true, "connection_id": "link", "label": "Sample"}, {"key": "foreign", "serial": "other", "alive": true, "connection_id": "other", "label": "Other"}}})
		case "/api/desktop/open":
			opened.Add(1)
			if r.Header.Get("X-DeckLab-Connection") != "" || !strings.HasPrefix(r.Header.Get("X-DeckLab-Actor"), "shared-agent/") {
				t.Error("incorrect desktop grant")
			}
			d, e := readObject(r.Body, 65536)
			if e != nil || d["serial"] != "ok" || d["connection_id"] != "link" {
				t.Error("missing live identity")
			}
			reply(w, 200, object{"session": object{"id": "gui", "serial": "ok"}})
		case "/api/desktop/frame":
			captured.Add(1)
			if r.URL.Query().Get("sid") != "gui" || r.URL.Query().Get("connection_id") != "link" {
				t.Error("frame not pinned")
			}
			reply(w, 200, object{"session": object{"id": "gui", "serial": "ok"}, "frame": object{"id": "f1", "width": 100, "height": 50}, "png_base64": image})
		case "/api/agent-revoke":
			stopped.Add(1)
			d, e := readObject(r.Body, 65536)
			if e != nil || !strings.HasPrefix(str(d, "actor"), "shared-agent/") {
				t.Error("wrong grant revoked")
			}
			d["sessions_closed"] = true
			reply(w, 200, d)
		default:
			t.Errorf("unexpected collector request %s", r.URL.Path)
			w.WriteHeader(404)
		}
	})
	key := stationagent.NewID()
	partial, complete := make(chan struct{}), make(chan struct{})
	provider := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if r.Header.Get("Authorization") != "Bearer "+key || strings.Contains(string(raw), key) || strings.Contains(string(raw), "execution_lease") {
			t.Error("invalid model isolation")
			w.WriteHeader(400)
			return
		}
		body, e := decode(raw)
		if e != nil {
			w.WriteHeader(400)
			return
		}
		calls := called.Add(1)
		tools := map[string]bool{}
		for _, item := range body["tools"].([]any) {
			tools[str(agentObject(agentObject(item)["function"]), "name")] = true
		}
		if tools["click_desktop"] || tools["run_board_command"] || tools["start_visual_case_run"] {
			t.Error("unexpected model permissions")
		}
		msg := object{}
		switch calls {
		case 1:
			if !tools["capture_desktop"] {
				t.Error("missing declared screenshot")
			}
			msg["tool_calls"] = []object{{"id": "screenshot", "function": object{"name": "capture_desktop", "arguments": `{"reason":"read the screen"}`}}}
		case 2:
			if !strings.Contains(string(raw), image) || !strings.Contains(string(raw), "frame ID f1") {
				t.Error("missing original frame")
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"observed\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
			return
		case 3:
			if len(tools) != 3 || tools["capture_desktop"] {
				t.Error("diagnostic grant expanded")
			}
			msg["tool_calls"] = []object{{"id": "listing", "function": object{"name": "list_devices", "arguments": "{}"}}}
		case 4:
			if strings.Contains(string(raw), "Other") || !strings.Contains(string(raw), "Sample") {
				t.Error("diagnostics leaked another board")
			}
			msg["content"] = "complete"
		case 5:
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n")
			w.(http.Flusher).Flush()
			close(partial)
			select {
			case <-complete:
			case <-time.After(4 * time.Second):
				return
			}
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\" done\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
			return
		default:
			t.Error("unexpected model callback")
			w.WriteHeader(400)
			return
		}
		_ = json.NewEncoder(w).Encode(object{"choices": []object{{"message": msg}}})
	}))
	defer provider.Close()
	trustTestProvider(provider)
	t.Setenv("DECKLAB_DEVICE_AGENT_URL", provider.URL)
	t.Setenv("DECKLAB_DEVICE_AGENT_KEY", key)
	stop := startPrivateAgent(t, s, o)
	if info, e := os.Stat(o.Socket); e != nil || info.Mode().Perm() != 0600 {
		t.Fatal("socket permissions")
	}
	pid := os.Getpid()
	if !stationupdate.CheckAgentIdle(o.Socket, pid) || stationupdate.CheckAgentIdle(o.Socket, os.Getppid()) {
		t.Fatal("idle worker PID mismatch")
	}
	waitIdle := func() {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for !stationupdate.CheckAgentIdle(o.Socket, pid) {
			if time.Now().After(deadline) {
				t.Fatal("worker still busy after turn completion")
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	assertBusy := func() {
		t.Helper()
		// A timeout also makes CheckAgentIdle return false. Require a real
		// health response while the provider is still waiting for the test.
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		link := s.cfg.Agent.link
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, link.origin+"/healthz", nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := link.transport.RoundTrip(req)
		if err != nil {
			t.Fatal("busy worker blocked health request", err)
		}
		defer res.Body.Close()
		data, err := readObject(res.Body, 1024)
		if err != nil || res.StatusCode != 200 || data["idle"] != false || data["ok"] != true || data["role"] != "agent" || fmt.Sprint(data["pid"]) != fmt.Sprint(pid) || stationupdate.CheckAgentIdle(o.Socket, pid) || ctx.Err() != nil {
			t.Fatal("worker did not promptly confirm active work")
		}
	}
	chat, id := stationagent.NewID(), stationagent.NewID()
	data := object{"chat_id": chat, "request_id": id, "key": "board", "connection_id": "link", "message": "inspect", "desktop": "observe", "browser_execution": true, "stream_answer": true}
	post := func(path string, v object, status int) object {
		return output(t, call(t, s, bearer(request(path, agentBody(v)), s.admin()), status))
	}
	start := post("/api/device-agent", data, 202)
	token := str(start, "browser_token")
	if token == "" || start["browser_method"] != "model" {
		t.Fatal("private turn start")
	}
	assertBusy()
	var last object
	for n, method := range []string{"model", "tools/call", "model"} {
		params := object{"request_id": id, "token": token, "step": n, "method": method}
		for range 2 {
			last = post("/api/device-agent/step", params, 200)
		}
		if n == 1 {
			live := output(t, call(t, s, bearer(request("/api/device-agent/chats?chat_id="+chat+"&turn_id="+id, ""), s.admin()), 200))
			if agentObject(live["turn"])["state"] != "running" || !strings.Contains(agentBody(live), "replay_frame") {
				t.Fatal("live receipts unavailable")
			}
		}
	}
	if last["answer"] != "observed" || last["desktop_cleanup_confirmed"] != true || opened.Load() != 1 || captured.Load() != 1 || stopped.Load() != 1 || called.Load() != 2 {
		t.Fatal("step replay or cleanup mismatch")
	}
	waitIdle()
	if post("/api/device-agent", data, 202)["answer"] != "observed" {
		t.Fatal("completed browser replay mismatch")
	}
	agent := issue(t, s, "device", "maintainer")
	result := output(t, call(t, s, bearer(request("/api/board-agent", `{"key":"board","connection_id":"link","message":"inspect"}`), agent), 200))
	if result["answer"] != "complete" || called.Load() != 4 {
		t.Fatal("board diagnostics")
	}
	// Drop the Web process' upstream connection mid-turn. The replacement
	// Web reads live and finished evidence through the shared archive.
	chat2, id2 := stationagent.NewID(), stationagent.NewID()
	r := bearer(request("/api/device-agent", agentBody(object{"chat_id": chat2, "request_id": id2, "message": "report", "stream_answer": true})), s.admin())
	parent, cancel := context.WithCancel(r.Context())
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); s.ServeHTTP(httptest.NewRecorder(), r.WithContext(parent)) }()
	select {
	case <-partial:
	case <-time.After(4 * time.Second):
		t.Fatal("missing worker progress")
	}
	assertBusy()
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Web did not detach")
	}
	restarted := agentFixture(t, o, nil)
	waitFor := func(state, text string) {
		t.Helper()
		path := "/api/device-agent/chats?chat_id=" + chat2 + "&turn_id=" + id2
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			v := output(t, call(t, restarted, bearer(request(path, ""), restarted.admin()), 200))
			turn := agentObject(v["turn"])
			if turn["state"] == state && turn["answer"] == text {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal("worker did not retain the original turn", state)
	}
	waitFor("running", "partial")
	assertBusy()
	close(complete)
	waitFor("completed", "partial done")
	waitIdle()
	if called.Load() != 5 {
		t.Fatal("Web restart replayed the turn")
	}
	stop()
	if stationupdate.CheckAgentIdle(o.Socket, pid) {
		t.Fatal("missing worker reported idle")
	}
	if _, e := os.Stat(o.Socket); !os.IsNotExist(e) {
		t.Fatal("worker socket left behind")
	}
	reader := stationapi.InProcess(s).Session("Bearer "+s.admin(), "web", "")
	args := object{"chat_id": chat, "turn_id": id, "frame_id": "f1"}
	saved, e := reader.Agent(t.Context(), "read_device_agent_turn", args)
	if e != nil || agentObject(saved["turn"])["answer"] != "observed" || strings.Contains(agentBody(saved), key) {
		t.Fatal("MCP archive mismatch", e)
	}
	frame, e := reader.Agent(t.Context(), "get_device_agent_frame", args)
	if e != nil || frame["png_base64"] != image {
		t.Fatal("MCP image mismatch", e)
	}
}

func TestAgentMaintainerOrdinaryChat(t *testing.T) {
	if !isolatedProvider(t) {
		return
	}
	base := t.TempDir()
	o := AgentOptions{Base: base, Root: base, Socket: filepath.Join(os.TempDir(), "maintainer.sock")}
	s := agentFixture(t, o, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/devices" || r.Header.Get("X-DeckLab-Owner") != "0" {
			t.Error("unexpected board operation or identity")
		}
		reply(w, 200, object{"devices": []object{
			{"key": "board", "serial": "ok", "alive": true, "connection_id": "link"},
			{"key": "other", "serial": "other", "alive": true, "connection_id": "other"},
		}})
	})
	var calls atomic.Int32
	failed := stationagent.NewID()
	provider := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		d, _ := readObject(r.Body, 65536)
		tools := agentBody(object{"tools": d["tools"]})
		if n == 4 {
			messages := agentBody(object{"messages": d["messages"]})
			for _, want := range []string{"ready", "检查安装界面", failed, "failed", "get_device_status", "继续"} {
				if !strings.Contains(messages, want) {
					t.Error("continuation missing context", want)
				}
			}
			if strings.Contains(messages, "serial_capture_paused") || strings.Contains(tools, "run_board_command") || strings.Contains(tools, "read_shared_terminal") {
				t.Error("raw output or previous permissions carried over")
			}
			reply(w, 200, object{"choices": []object{{"message": object{"content": "continued"}}}})
			return
		}
		if strings.Contains(tools, "start_visual_case_run") || strings.Contains(tools, "capture_desktop") ||
			!strings.Contains(tools, "run_board_command") || !strings.Contains(tools, "read_shared_terminal") {
			t.Error("unexpected ordinary chat tools")
		}
		switch n {
		case 1:
			reply(w, 200, object{"choices": []object{{"message": object{"content": "ready"}}}})
		case 2:
			read := object{"id": "status", "function": object{"name": "get_device_status", "arguments": "{}"}}
			reply(w, 200, object{"choices": []object{{"message": object{"tool_calls": []object{read}}}}})
		case 3:
			if !strings.Contains(agentBody(d), "serial_capture_paused") {
				t.Error("missing observation before interruption")
			}
			w.WriteHeader(http.StatusBadGateway)
		default:
			t.Error("unexpected action after interruption")
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer provider.Close()
	trustTestProvider(provider)
	t.Setenv("DECKLAB_DEVICE_AGENT_URL", provider.URL)
	t.Setenv("DECKLAB_DEVICE_AGENT_KEY", stationagent.NewID())
	startPrivateAgent(t, s, o)
	agent := issue(t, s, "device", "maintainer")
	const path = "/api/device-agent"
	post := func(route string, data object, status int) object {
		return output(t, call(t, s, bearer(request(path+route, agentBody(data)), agent), status))
	}
	chat, turn := stationagent.NewID(), stationagent.NewID()
	data := object{"chat_id": chat, "request_id": turn, "message": "status", "browser_execution": true,
		"key": "board", "connection_id": "link", "share_serial": true, "allow_board_commands": true,
		"stream_answer": true, "desktop": "none", "share_terminal": true, "allow_visual_cases": true}
	post("", data, 400)
	data["allow_visual_cases"] = false
	data["key"], data["connection_id"] = "other", "other"
	post("", data, 409)
	data["key"], data["connection_id"] = "board", "link"
	start := post("", data, 202)
	step := object{"request_id": turn, "token": start["browser_token"], "step": 0, "method": "model"}
	for range 2 {
		if post("/step", step, 200)["answer"] != "ready" {
			t.Fatal("missing answer")
		}
	}
	trace := path + "/chats?chat_id=" + chat + "&turn_id=" + turn
	saved := output(t, call(t, s, bearer(request(trace, ""), agent), 200))
	if calls.Load() != 1 || agentObject(saved["turn"])["answer"] != "ready" || !strings.Contains(agentBody(saved), "call_model") {
		t.Fatal("missing or duplicated turn")
	}
	call(t, s, bearer(request(trace, ""), issue(t, s, "device", "maintainer")), 404)

	// The model fails after a tool finishes. Reload the original turn and
	// continue in the same chat with a new ID and fewer permissions.
	data["request_id"], data["message"] = failed, "检查安装界面"
	next := post("", data, 202)
	for i, method := range []string{"model", "tools/call", "model"} {
		status := 200
		if i == 2 {
			status = 502
		}
		post("/step", object{"request_id": failed, "token": next["browser_token"], "step": i, "method": method}, status)
	}
	archived := path + "/chats?chat_id=" + chat + "&turn_id=" + failed
	record := output(t, call(t, s, bearer(request(archived, ""), agent), 200))
	if agentObject(record["turn"])["state"] != "failed" || !strings.Contains(agentBody(record), "get_device_status") {
		t.Fatal("lost failed turn")
	}
	data["request_id"], data["message"] = stationagent.NewID(), "继续"
	data["allow_board_commands"], data["share_terminal"], data["share_serial"] = false, false, false
	next = post("", data, 202)
	step = object{"request_id": data["request_id"], "token": next["browser_token"], "step": 0, "method": "model"}
	if post("/step", step, 200)["answer"] != "continued" || calls.Load() != 4 {
		t.Fatal("continuation did not use archived progress")
	}
}

// An ordinary browser authenticates to Web. Case editing reuses its normal
// authenticated routes even when the private graphical runner is enabled.
func TestAgentCaseWebAndPrivateRunner(t *testing.T) {
	if !isolatedProvider(t) {
		return
	}
	base := t.TempDir()
	o := AgentOptions{Base: base, Root: base, Socket: filepath.Join(os.TempDir(), "cases.sock")}
	var writes, calls atomic.Int32
	const id = "shell-11223344556677889900aabb"
	s := agentFixture(t, o, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Error("forwarded owner credentials")
		}
		switch r.URL.Path {
		case "/api/devices":
			reply(w, 200, object{"devices": []object{{"key": "board", "serial": "test", "connection_id": "link", "alive": true}}})
		case "/api/board-test-cases":
			a, e := readObject(r.Body, 8192)
			if r.Method != "POST" || e != nil || a["script"] != "echo private-marker" || a["key"] != nil || a["reason"] != nil {
				t.Error("unexpected local edit", e)
			}
			writes.Add(1)
			a["id"], a["revision"], a["kind"] = id, 1, "shell"
			reply(w, 200, object{"case": a})
		default:
			t.Errorf("unexpected backend %s", r.URL.Path)
			w.WriteHeader(404)
		}
	})
	key := stationagent.NewID()
	p := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if r.Header.Get("Authorization") != "Bearer "+key || !strings.Contains(string(raw), "save_local_test_case") ||
			strings.Contains(string(raw), "case_approval") || strings.Contains(string(raw), "run_board_command") {
			t.Error("wrong model scope")
		}
		msg := object{}
		switch calls.Add(1) {
		case 1:
			msg["tool_calls"] = []object{{"id": "save", "type": "function", "function": object{"name": "save_local_test_case", "arguments": agentBody(object{"name": "small", "script": "echo private-marker", "target": "board", "timeout": 10})}}}
		case 2:
			if !strings.Contains(string(raw), id) {
				t.Error("missing write receipt")
			}
			msg["content"] = "saved"
		default:
			t.Error("unexpected model retry")
		}
		json.NewEncoder(w).Encode(object{"choices": []object{{"message": msg}}})
	}))
	defer p.Close()
	trustTestProvider(p)
	t.Setenv("DECKLAB_DEVICE_AGENT_URL", p.URL)
	t.Setenv("DECKLAB_DEVICE_AGENT_KEY", key)
	startPrivateAgent(t, s, o)
	const path = "/api/device-agent"
	chat, turn := stationagent.NewID(), stationagent.NewID()
	data := object{"key": "board", "connection_id": "link", "message": "create a test", "request_id": turn, "chat_id": chat, "allow_case_tools": true, "browser_execution": true, "stream_answer": true}
	post := func(route string, d object, status int) object {
		return output(t, call(t, s, bearer(request(path+route, agentBody(d)), s.admin()), status))
	}
	for _, k := range []string{"allow_board_commands", "allow_visual_cases", "share_serial", "share_terminal", "resume_only"} {
		data[k] = true
		code := 400
		if k == "resume_only" {
			code = 404
		}
		post("", data, code)
		delete(data, k)
	}
	ordinary := issue(t, s, "device", "maintainer")
	call(t, s, bearer(request(path, agentBody(data)), ordinary), 403)
	status := output(t, call(t, s, bearer(request(path, ""), s.admin()), 200))
	if status["case_tools"] != true {
		t.Fatal("missing case capability")
	}
	// The private worker is idle here. A managed Mac must still protect
	// the Web turn, including while it waits for approval or a refresh.
	pathLock := filepath.Join(base, ".macos", "cutover.lock")
	if err := os.Mkdir(filepath.Dir(pathLock), 0700); err != nil {
		t.Fatal(err)
	}
	s.cfg.Updates = &stationupdate.Service{Platform: "darwin", Base: base, MacSubmit: func(context.Context, string, bool) error { return nil }}
	cutover := func(busy bool) {
		t.Helper()
		gate, err := stationowner.AcquireFile(pathLock)
		if err == nil {
			gate.Close()
		}
		if busy && err != stationowner.ErrBusy || !busy && err != nil {
			t.Fatal("cutover busy", busy, err)
		}
	}
	gate, err := stationowner.AcquireFile(pathLock)
	if err != nil {
		t.Fatal(err)
	}
	post("", data, 423)
	gate.Close()
	data["resume_only"] = true
	post("", data, 404)
	delete(data, "resume_only")
	cutover(false)
	start := post("", data, 202)
	cutover(true)
	if s.agentIdle() || !stationupdate.CheckAgentIdle(o.Socket, os.Getpid()) {
		t.Fatal("case assistant must stay in Web while the private Agent is idle")
	}
	advance := object{"request_id": turn, "allow_case_tools": true, "method": "model", "step": 0, "token": start["browser_token"]}
	proposed := post("/step", advance, 200)
	proof := str(agentObject(proposed["case_approval"]), "approval_id")
	data["resume_only"] = true
	resumed := post("", data, 202)
	if proof == "" || agentObject(resumed["case_approval"])["approval_id"] != proof || writes.Load() != 0 {
		t.Fatal("original approval did not survive refresh")
	}
	advance["step"], advance["method"] = 1, "tools/call"
	post("/step", advance, 409)
	advance["case_approval_id"] = proof
	advance["script"] = "changed"
	post("/step", advance, 400)
	delete(advance, "script")
	for range 2 {
		post("/step", advance, 200)
	}
	if writes.Load() != 1 {
		t.Fatal("edit count", writes.Load())
	}
	delete(advance, "case_approval_id")
	advance["step"], advance["method"] = 2, "model"
	result := post("/step", advance, 200)
	history := agentBody(output(t, call(t, s, bearer(request(path+"/chats?chat_id="+chat+"&turn_id="+turn, ""), s.admin()), 200)))
	if result["answer"] != "saved" || !strings.Contains(history, id) || strings.Contains(history, "private-marker") || strings.Contains(history, proof) || calls.Load() != 2 {
		t.Fatal("missing or unsanitized history")
	}
	cutover(false)
	delete(data, "resume_only")
	for range 2 {
		data["chat_id"], data["request_id"] = stationagent.NewID(), stationagent.NewID()
		post("", data, 202)
		cutover(true)
	}
	s.CloseAgent() // expire both unfinished turns without submitting a step
	cutover(false)
}

func TestAgentManagedPortTurn(t *testing.T) {
	if !isolatedProvider(t) {
		return
	}
	base := t.TempDir()
	o := AgentOptions{Base: base, Root: base, Socket: filepath.Join(os.TempDir(), "port.sock")}
	chat, id := stationagent.NewID(), stationagent.NewID()
	var writes, calls atomic.Int32
	s := agentFixture(t, o, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/devices":
			reply(w, 200, object{"devices": []object{
				{"key": "uart", "management_mode": "port", "connection_id": "link", "alive": true, "serial": ""},
				{"key": "pending", "management_mode": "board", "connection_id": "link2", "alive": true, "serial": ""},
			}})
		case "/api/session":
			q := r.URL.Query()
			if q.Get("key") != "uart" || q.Get("connection_id") != "link" || q.Get("sid") != "serial" {
				t.Error("unbound read")
			}
			line := "=> "
			if writes.Load() > 0 {
				line += "version\r\nU-Boot demo\r\n=> "
			}
			reply(w, 200, object{"key": "uart", "sid": "serial", "off": len(line), "data_b64": base64.StdEncoding.EncodeToString([]byte(line))})
		case "/api/session-send":
			d, e := readObject(r.Body, 8192)
			if e != nil || d["actor"] != "device-agent/"+chat || d["connection_id"] != "link" || d["key"] != "uart" || d["serial"] != "" || d["sid"] != "serial" || d["data"] != "version\r" {
				t.Error("unexpected serial input", d)
			}
			writes.Add(1)
			reply(w, 200, object{"key": "uart", "written": 8, "ok": true})
		default:
			t.Error("unexpected collector request", r.URL.Path)
			w.WriteHeader(404)
		}
	})
	provider := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		d, _ := decode(raw)
		tools := agentBody(object{"tools": d["tools"]})
		if !strings.Contains(tools, "run_board_command") || !strings.Contains(tools, `"enum":["serial"]`) || strings.Contains(tools, "manage_terminal_input") || strings.Contains(tools, "read_shared_terminal") {
			t.Error("incorrect tools", tools)
		}
		msg := object{}
		switch calls.Add(1) {
		case 1, 3:
			msg["tool_calls"] = []object{{"id": fmt.Sprint("read", calls.Load()), "function": object{"name": "read_serial", "arguments": "{}"}}}
			if calls.Load() == 3 && (!strings.Contains(string(raw), "acknowledged") || strings.Contains(string(raw), "exit_code")) {
				t.Error("wrong write receipt")
			}
		case 2:
			msg["tool_calls"] = []object{{"id": "line", "function": object{"name": "run_board_command", "arguments": `{"command":"version","channel":"serial","reason":"read firmware version"}`}}}
		case 4:
			if !strings.Contains(string(raw), "U-Boot demo") {
				t.Error("missing response from firmware")
			}
			msg["content"] = "firmware verified"
		default:
			t.Error("replayed input")
		}
		json.NewEncoder(w).Encode(object{"choices": []object{{"message": msg}}})
	}))
	defer provider.Close()
	trustTestProvider(provider)
	t.Setenv("DECKLAB_DEVICE_AGENT_URL", provider.URL)
	t.Setenv("DECKLAB_DEVICE_AGENT_KEY", stationagent.NewID())
	startPrivateAgent(t, s, o)
	const path = "/api/device-agent"
	post := func(route string, d object, status int) object {
		return output(t, call(t, s, bearer(request(path+route, agentBody(d)), s.admin()), status))
	}
	data := object{"key": "uart", "connection_id": "link", "chat_id": chat, "request_id": id, "message": "check firmware", "allow_board_commands": true, "share_serial": true, "browser_execution": true}
	for k, v := range (object{"desktop": "interact", "share_terminal": true, "allow_visual_cases": true}) {
		data[k] = v
		post("", data, 409)
		delete(data, k)
	}
	data["key"], data["connection_id"] = "pending", "link2"
	post("", data, 409)
	data["key"], data["connection_id"] = "uart", "link"
	call(t, s, bearer(request(path, agentBody(data)), issue(t, s, "device", "maintainer")), 409)
	token := post("", data, 202)["browser_token"]
	for step, method := range []string{"model", "tools/call", "model", "tools/call", "model", "tools/call", "model"} {
		params := object{"step": step, "request_id": id, "method": method, "token": token}
		for range 2 {
			post("/step", params, 200)
		}
		if step < 3 {
			continue
		}
		archive := output(t, call(t, s, bearer(request(path+"/chats?chat_id="+chat+"&turn_id="+id, ""), s.admin()), 200))
		trace := agentBody(archive)
		if !strings.Contains(trace, `"written":8`) || !strings.Contains(trace, `"connection_id":"link"`) || !strings.Contains(trace, "acknowledged") || strings.Contains(trace, "version") {
			t.Fatal("missing or unsafe trace", trace)
		}
	}
	if writes.Load() != 1 || calls.Load() != 4 {
		t.Fatal(writes.Load(), calls.Load())
	}
}
