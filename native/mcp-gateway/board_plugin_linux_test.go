//go:build decklab_registry_slice

package main

import (
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationweb"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestBoardPluginNativeMCP(t *testing.T) {
	dir, e := os.MkdirTemp("", "plugin-")
	if e != nil {
		t.Fatal(e)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "api")
	listener, e := net.Listen("unix", path)
	if e != nil {
		t.Fatal(e)
	}
	var calls atomic.Int32
	backend := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/plugins/board-control" || r.Header.Get("X-DeckLab-Owner") != "1" || r.Header.Get("Authorization") != "" {
			t.Error("invalid backend scope")
		}
		// List once, probe the collector before installation, then issue
		// exactly one POST even on mixed Web/collector versions.
		n := calls.Add(1)
		if n > 3 || n <= 2 && (r.Method != "GET" || r.ContentLength != 0) || n == 3 && r.Method != "POST" {
			t.Errorf("collector request %d: unexpected %s", n, r.Method)
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Method == "POST" {
			var body map[string]any
			if json.NewDecoder(r.Body).Decode(&body) != nil || len(body) != 1 || body["id"] != "modbus-driver" {
				t.Error("unexpected plugin payload")
			}
			w.WriteHeader(202)
			io.WriteString(w, `{"id":"modbus-driver","state":"installing"}`)
		} else {
			io.WriteString(w, `{"available":true,"plugins":[{"id":"modbus-driver"}]}`)
		}
	})}
	stopped := make(chan struct{})
	go func() { defer close(stopped); _ = backend.Serve(listener) }()
	defer func() { backend.Close(); <-stopped }()
	store, e := stationaccess.Open(t.Context(), filepath.Join(dir, "access"))
	if e != nil {
		t.Fatal(e)
	}
	defer store.Close()
	link, e := stationweb.Unix(path)
	if e != nil {
		t.Fatal(e)
	}
	var key [24]byte
	rand.Read(key[:])
	password := hex.EncodeToString(key[:])
	cfg := stationweb.Config{Store: store, Password: password, RequireLogin: true, Backend: link, StaticRoot: dir, PublicOrigin: "https://example.test"}
	names := []string{"list_board_control_plugins", "install_board_control_plugin"}
	cat := catalog{OwnerTools: names}
	for _, name := range names {
		if !nativeTool(name) {
			t.Fatal("native plugin tool missing")
		}
		cat.Tools = append(cat.Tools, &mcp.Tool{Name: name, InputSchema: map[string]any{"type": "object"}})
	}
	web, e := nativeWeb(cfg, cat)
	if e != nil {
		t.Fatal(e)
	}
	for i, name := range names {
		args := map[string]any{}
		if i == 1 {
			args["plugin_id"] = "modbus-driver"
		}
		raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": name, "arguments": args}})
		r := httptest.NewRequest("POST", "/mcp", strings.NewReader(string(raw)))
		r.Host = "example.test"
		r.TLS = &tls.ConnectionState{}
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", "application/json, text/event-stream")
		r.Header.Set("Authorization", "Bearer "+password)
		w := httptest.NewRecorder()
		web.ServeHTTP(w, r)
		if w.Code != 200 || !strings.Contains(w.Body.String(), "modbus-driver") || strings.Contains(w.Body.String(), password) || calls.Load() != []int32{1, 3}[i] {
			t.Fatalf("MCP request failed: HTTP %d calls %d", w.Code, calls.Load())
		}
	}
}
