//go:build decklab_registry_slice

package main

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationagent"
	"decklab/mcp-gateway/internal/stationapi"
	"decklab/mcp-gateway/internal/stationweb"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func contractMCP(t *testing.T, include func(string) bool) catalog {
	t.Helper()
	var contract struct {
		MCP struct {
			Tools    map[string]*mcp.Tool
			Owners   []string            `json:"owner_tools"`
			Excluded map[string][]string `json:"tool_exclusions"`
		}
	}
	raw, err := os.ReadFile("../../tests/contracts/station-contract.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(raw, &contract); err != nil {
		t.Fatal(err)
	}
	cat := catalog{OwnerTools: contract.MCP.Owners, ToolExclusions: contract.MCP.Excluded}
	for name, tool := range contract.MCP.Tools {
		if include(name) {
			tool.Name = name
			cat.Tools = append(cat.Tools, tool)
		}
	}
	return cat
}

func checkedMCP(t *testing.T, web http.Handler, owner, key string) func(string, string, map[string]any, bool) string {
	t.Helper()
	type object = map[string]any
	return func(token, name string, args object, success bool) string {
		t.Helper()
		method, params := "tools/call", object{"name": name, "arguments": args}
		if name == "" {
			method = "tools/list"
			params = object{}
		}
		raw, _ := json.Marshal(object{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
		r := httptest.NewRequest("POST", "/mcp", strings.NewReader(string(raw)))
		r.TLS = &tls.ConnectionState{}
		r.Host = "example.test"
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", "application/json, text/event-stream")
		r.Header.Set("X-DeckLab-MCP-Owner", "1")
		r.Header.Set("X-DeckLab-MCP-Grant-Scope", "device:maintainer")
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		web.ServeHTTP(w, r)
		s := w.Body.String()
		if strings.Contains(s, key) || strings.Contains(s, owner) || strings.Contains(s, token) {
			t.Error("credential disclosure")
			return ""
		}
		var reply struct{ Result *struct{ IsError bool } }
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &reply) != nil || (reply.Result != nil && !reply.Result.IsError) != success {
			t.Errorf("%s: HTTP %d %.350s", name, w.Code, s)
		}
		return s
	}

}

// Exercise the checked-in public schemas, real HTTP MCP handler and Agent
// store, with a local provider trusted in this test process only.
func TestAgentNativeMCP(t *testing.T) {
	if os.Getenv("DECKLAB_AGENT_MCP_CHILD") != "1" {
		home, err := os.MkdirTemp(os.TempDir(), "am-")
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(home)
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, exe, "-test.run=^TestAgentNativeMCP$")
		cmd.Env = []string{"DECKLAB_AGENT_MCP_CHILD=1", "HOME=" + home, "TMPDIR=" + home, "GOMAXPROCS=2", "NO_PROXY=127.0.0.1"}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("Agent MCP %v\n%s", err, out)
		}
		return
	}
	cat := contractMCP(t, stationapi.AgentTool)
	if len(cat.Tools) != 10 {
		t.Fatal("missing Agent tool")
	}
	base := t.TempDir()
	path := filepath.Join(os.TempDir(), "api")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	collector := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/devices" || r.Header.Get("Authorization") != "" || r.Method != "GET" {
			t.Errorf("unexpected collector request %s", r.URL.Path)
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"devices":[{"key":"port","serial":"board","label":"Sample","connection_id":"link","alive":true},{"key":"foreign","serial":"other","label":"Other","connection_id":"other","alive":true},{"key":"pending","serial":"","connection_id":"uart","alive":true}]}`)
	})}
	done := make(chan struct{})
	go func() { defer close(done); _ = collector.Serve(listener) }()
	defer func() { collector.Close(); <-done }()
	link, err := stationweb.Unix(path)
	if err != nil {
		t.Fatal(err)
	}
	owner, key := stationagent.NewID(), stationagent.NewID()
	partial, finish := make(chan struct{}), make(chan struct{})
	provider := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if r.Header.Get("Authorization") != "Bearer "+key || strings.Contains(string(raw), key) || strings.Contains(string(raw), "Other") {
			t.Error("model isolation")
			w.WriteHeader(400)
			return
		}
		if requests.Add(1) == 1 && strings.Contains(string(raw), "owner request") {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"archived\"}}]}\n\n")
			w.(http.Flusher).Flush()
			close(partial)
			select {
			case <-finish:
			case <-time.After(6 * time.Second):
				return
			}
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\" answer\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		} else {
			io.WriteString(w, `{"choices":[{"message":{"content":"device answer"}}]}`)
		}
	}))
	defer provider.Close()
	cert := filepath.Join(base, "root.pem")
	if err = os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: provider.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SSL_CERT_FILE", cert)
	t.Setenv("SSL_CERT_DIR", base)
	t.Setenv("DECKLAB_DEVICE_AGENT_KEY", key)
	t.Setenv("DECKLAB_DEVICE_AGENT_URL", provider.URL)
	store, err := stationaccess.Open(t.Context(), filepath.Join(base, "access"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	cfg := stationweb.Config{Store: store, Password: owner, RequireLogin: true, Backend: link, StaticRoot: base, PublicOrigin: "https://example.test"}
	if err = stationweb.ConfigureAgent(&cfg, stationweb.AgentOptions{Base: base, Root: base}); err != nil {
		t.Fatal(err)
	}
	web, err := nativeWeb(cfg, cat)
	if err != nil {
		t.Fatal(err)
	}
	defer web.CloseAgent()
	type object = map[string]any
	invoke := checkedMCP(t, web, owner, key)
	chat, turn := stationagent.NewID(), stationagent.NewID()
	send := object{"chat_id": chat, "request_id": turn, "message": "owner request"}
	result := make(chan string, 1)
	go func() { result <- invoke(owner, "send_device_agent_message", send, true) }()
	select {
	case <-partial:
	case <-time.After(4 * time.Second):
		t.Fatal("missing model stream")
	}
	liveArgs := object{"chat_id": chat, "turn_id": turn}
	for deadline := time.Now().Add(3 * time.Second); ; {
		trace := invoke(owner, "read_device_agent_turn", liveArgs, true)
		if strings.Contains(trace, "archived") && strings.Contains(trace, "running") && strings.Contains(trace, "call_model") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("missing live answer or model step")
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !strings.Contains(invoke(owner, "send_device_agent_message", send, true), "running") {
		t.Fatal("in-flight retry did not find turn")
	}
	invoke(owner, "send_device_agent_message", object{"chat_id": chat, "request_id": turn, "message": "owner request", "share_serial": true}, false)
	close(finish)
	if !strings.Contains(<-result, "archived answer") {
		t.Fatal("no streamed answer")
	}
	invoke(owner, "send_device_agent_message", send, true)
	if requests.Load() != 1 {
		t.Fatal("model request repeated on replay")
	}
	for name, args := range map[string]object{"list_device_agent_chats": {}, "read_device_agent_chat": {"chat_id": chat}, "read_device_agent_turn": {"chat_id": chat, "turn_id": turn}} {
		if !strings.Contains(invoke(owner, name, args, true), chat) {
			t.Fatal(name)
		}
	}
	c, err := stationagent.OpenChats(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	chat, turn = stationagent.NewID(), stationagent.NewID()
	if err = c.Begin(t.Context(), object{"chat_id": chat, "turn_id": turn, "source": "web", "principal": "web", "message": "snapshot"}); err != nil {
		t.Fatal(err)
	}
	png := base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\nsource frame"))
	if ok, err := c.SaveFrame(t.Context(), turn, object{"id": "original"}, png); !ok || err != nil {
		t.Fatal(err)
	}
	if err = c.Finish(t.Context(), turn, object{"answer": "done"}, 200); err != nil {
		t.Fatal(err)
	}
	frame := object{"chat_id": chat, "turn_id": turn, "frame_id": "original"}
	image := invoke(owner, "get_device_agent_frame", frame, true)
	if strings.Contains(image, "png_base64") || !strings.Contains(image, "image/png") || strings.Count(image, png) != 1 {
		t.Fatal("MCP original image")
	}
	diagnose := object{"device": "port", "connection_id": "link", "message": "inspect device"}
	invoke(owner, "diagnose_board", diagnose, false)
	for _, scope := range []string{"device", "all", "connection"} {
		for _, role := range []string{"maintainer", "observer", "operator"} {
			tok, _, err := store.Issue(t.Context(), stationaccess.GrantRequest{Scope: scope, Role: role, Serial: "board", Key: "port", Connection: "link"})
			if err != nil {
				t.Fatal(err)
			}
			visible := invoke(tok, "", nil, true)
			allow := (scope == "device" || scope == "all") && role == "maintainer"
			if strings.Contains(visible, "get_device_agent_frame") || strings.Contains(visible, "diagnose_board") != allow {
				t.Fatal(scope, role)
			}
			invoke(tok, "get_device_agent_frame", frame, false)
			res := invoke(tok, "diagnose_board", diagnose, allow)
			if allow {
				if !strings.Contains(res, "device answer") {
					t.Fatal("missing reply")
				}
				invoke(tok, "diagnose_board", object{"device": "foreign", "connection_id": "other", "message": "second board"}, scope == "all")
				invoke(tok, "diagnose_board", object{"device": "foreign", "connection_id": "link", "message": "stale connection"}, false)
				invoke(tok, "diagnose_board", object{"device": "pending", "connection_id": "uart", "message": "unidentified port"}, false)
			}
		}
	}
	// Owner request, one single-board diagnostic and two station diagnostics.
	const admitted = 4
	if requests.Load() != admitted {
		t.Fatal("model admission mismatch")
	}
	var state struct {
		Result struct{ StructuredContent object }
	}
	if err = json.Unmarshal([]byte(invoke(owner, "get_device_agent_runtime", object{}, true)), &state); err != nil {
		t.Fatal(err)
	}
	status := state.Result.StructuredContent
	if status["configured"] != true || status["url"] != provider.URL+"/chat/completions" || status["config_revision"] == nil {
		t.Fatal("MCP model status")
	}
	save := object{"url": provider.URL, "expected_url": status["url"], "expected_revision": status["config_revision"], "key": key}
	invoke(owner, "configure_device_agent_model_endpoint", save, true)
	invoke(owner, "configure_device_agent_model_endpoint", save, false)
	invoke(owner, "retry_device_agent_runtime", object{}, true)
	// Text alone cannot confirm vision or tool calling.
	if !strings.Contains(invoke(owner, "check_device_agent_model", object{}, true), "visual-contract") || requests.Load() != admitted+1 {
		t.Fatal("model contract check missing")
	}
}
