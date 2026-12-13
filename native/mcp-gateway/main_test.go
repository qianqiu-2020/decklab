package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationapi"
)

func TestPrivateDispatch(t *testing.T) {
	const key = "Bearer client"
	var dispatched atomic.Int32
	var c catalog
	if err := json.Unmarshal([]byte(`{"ownerTools":["admin"],"tools":[{"name":"get_capabilities","inputSchema":{"type":"object","properties":{"limit":{"type":"integer"}}}},{"name":"admin","inputSchema":{"type":"object"}}]}`), &c); err != nil {
		t.Fatal(err)
	}
	c.api = stationapi.InProcess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != key || r.URL.Path != "/api/capabilities" {
			t.Error("unexpected caller credential or route")
		}
		dispatched.Add(1)
		io.WriteString(w, `{"offset":9223372036854775807}`)
	}))
	handler, err := serveCatalog(c)
	if err != nil {
		t.Fatal(err)
	}
	post := func(message, auth string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/mcp", strings.NewReader(message))
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Mcp-Protocol-Version", "2025-11-25")
		req.Header.Set("Authorization", auth)
		reply := httptest.NewRecorder()
		handler.ServeHTTP(reply, req)
		return reply
	}
	t.Run("fixed catalog", func(t *testing.T) {
		server := httptest.NewServer(handler)
		defer server.Close()
		client := &http.Client{Timeout: time.Second}
		for _, method := range []string{"initialize", "server/discover", "subscriptions/listen"} {
			version := "2026-07-28"
			meta := `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28",
				"io.modelcontextprotocol/clientInfo":{"name":"test","version":"1"},
				"io.modelcontextprotocol/clientCapabilities":{}}`
			params := "{" + meta + "}"
			switch method {
			case "subscriptions/listen":
				params = "{" + meta + `,"notifications":{"toolsListChanged":true}}`
			case "initialize":
				version = "2025-11-25"
				params = `{"protocolVersion":"2025-11-25","clientInfo":{"name":"test","version":"1"},"capabilities":{}}`
			}
			req, err := http.NewRequest("POST", server.URL+"/mcp", strings.NewReader(
				`{"jsonrpc":"2.0","id":1,"method":"`+method+`","params":`+params+`}`))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Accept", "application/json, text/event-stream")
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Mcp-Protocol-Version", version)
			req.Header.Set("Mcp-Method", method)
			req.Header.Set("Authorization", "Bearer client")
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(method, err)
			}
			body, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil || resp.StatusCode != 200 {
				t.Fatalf("%s: %d %s %v", method, resp.StatusCode, body, err)
			}
			if method == "subscriptions/listen" {
				if !strings.Contains(string(body), `"result"`) || strings.Contains(string(body), `"toolsListChanged":true`) {
					t.Fatalf("expected finite empty subscription: %s", body)
				}
				continue
			}
			var reply struct {
				Result struct{ Capabilities map[string]json.RawMessage }
			}
			if json.Unmarshal(body, &reply) != nil || string(reply.Result.Capabilities["tools"]) != "{}" || string(reply.Result.Capabilities["logging"]) != "{}" {
				t.Fatalf("%s: %s", method, body)
			}
		}
	})
	if resp := post(strings.Repeat(" ", 65537), key); resp.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized request: %d", resp.Code)
	}
	read := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_capabilities","arguments":{"limit":1}}}`
	if resp := post(read, ""); resp.Code != http.StatusUnauthorized {
		t.Fatalf("private listener accepted unauthenticated caller: %d", resp.Code)
	}
	invalid := strings.Replace(read, `"limit":1`, `"limit":"string"`, 1)
	if resp := post(invalid, key); !strings.Contains(resp.Body.String(), `"isError":true`) {
		t.Fatalf("bad input accepted: %s", resp.Body)
	}
	if resp := post(strings.Replace(read, `"name":"get_capabilities"`, `"name":"admin"`, 1), key); !strings.Contains(resp.Body.String(), `"error"`) {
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
