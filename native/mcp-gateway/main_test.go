package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestPrivateDispatch(t *testing.T) {
	key := strings.Repeat("k", 32)
	var dispatched atomic.Int32
	control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-DeckLab-Bridge-Key") != key {
			t.Error("missing bridge authentication")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/catalog":
			_, _ = w.Write([]byte(`{"ownerTools":["admin"],"tools":[{"name":"read","inputSchema":{"type":"object","properties":{"limit":{"type":"integer"}}}},{"name":"admin","inputSchema":{"type":"object"}}]}`))
		case "/call":
			if r.Header.Get("Authorization") != "Bearer client" || r.Header.Get("X-DeckLab-MCP-Owner") != "" {
				t.Error("unexpected caller credential")
			}
			dispatched.Add(1)
			_, _ = w.Write([]byte(`{"structuredContent":{"offset":9223372036854775807},"content":[{"type":"text","text":"ok"}]}`))
		}
	}))
	defer control.Close()
	b, err := newBridge(control.URL, key)
	if err != nil {
		t.Fatal(err)
	}
	handler, err := service(b, key)
	if err != nil {
		t.Fatal(err)
	}
	post := func(message, gatewayKey string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/mcp", strings.NewReader(message))
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Mcp-Protocol-Version", "2025-11-25")
		req.Header.Set("Authorization", "Bearer client")
		req.Header.Set("X-DeckLab-Gateway-Key", gatewayKey)
		reply := httptest.NewRecorder()
		handler.ServeHTTP(reply, req)
		return reply
	}
	read := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"read","arguments":{"limit":1}}}`
	if resp := post(read, ""); resp.Code != http.StatusUnauthorized {
		t.Fatalf("private listener accepted unauthenticated caller: %d", resp.Code)
	}
	invalid := strings.Replace(read, `"limit":1`, `"limit":"string"`, 1)
	if resp := post(invalid, key); !strings.Contains(resp.Body.String(), `"isError":true`) {
		t.Fatalf("bad input accepted: %s", resp.Body)
	}
	if resp := post(strings.Replace(read, `"name":"read"`, `"name":"admin"`, 1), key); !strings.Contains(resp.Body.String(), `"error"`) {
		t.Fatalf("scoped credential called owner tool: %s", resp.Body)
	}
	if dispatched.Load() != 0 {
		t.Fatal("a rejected call reached the adapter")
	}
	got := post(read, key)
	if got.Code != http.StatusOK || !json.Valid(got.Body.Bytes()) || !strings.Contains(got.Body.String(), `"offset":9223372036854775807`) || dispatched.Load() != 1 {
		t.Fatalf("unexpected tool reply: %d %s", got.Code, got.Body)
	}
}
