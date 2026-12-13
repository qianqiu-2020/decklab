//go:build decklab_registry_slice

package stationweb

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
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
	"decklab/mcp-gateway/internal/stationupdate"
)

// Exercise the independent worker with a real Unix socket and a TLS-only
// provider fixture. Isolate root certificates and proxy variables from the host.
func TestAgentPrivateLiveAndArchived(t *testing.T) {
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
		cmd := exec.CommandContext(ctx, exe, "-test.run=^TestAgentPrivateLiveAndArchived$")
		cmd.Dir = home
		cmd.Env = []string{"DECKLAB_AGENT_TEST_CHILD=1", "HOME=" + home, "TMPDIR=" + home, "GOMAXPROCS=2", "NO_PROXY=127.0.0.1"}
		if out, e := cmd.CombinedOutput(); e != nil {
			t.Fatalf("isolated worker %v\n%s", e, out)
		}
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
	cert := filepath.Join(base, "fixture.pem")
	if e := os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: provider.Certificate().Raw}), 0600); e != nil {
		t.Fatal(e)
	}
	t.Setenv("SSL_CERT_FILE", cert)
	t.Setenv("SSL_CERT_DIR", base)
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
