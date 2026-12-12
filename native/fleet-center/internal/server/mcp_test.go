package server

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"decklab/fleet-center/internal/store"
)

type bearerTransport struct{ token string }

func (t bearerTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	request = request.Clone(request.Context())
	request.Header.Set("Authorization", "Bearer "+t.token)
	return http.DefaultTransport.RoundTrip(request)
}

func TestMCPReadsSameBoardInventoryAndAllocationAsREST(t *testing.T) {
	ctx := context.Background()
	storage, err := store.Open(ctx, filepath.Join(t.TempDir(), "center.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { storage.Close() })
	token, err := storage.IssueProjectToken(ctx, "example")
	if err != nil {
		t.Fatal(err)
	}
	httpServer := httptest.NewUnstartedServer(nil)
	_, port, err := net.SplitHostPort(httpServer.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	httpServer.Config.Handler, err = New(storage, Options{Port: port, Version: "1.19.170"})
	if err != nil {
		t.Fatal(err)
	}
	httpServer.Start()
	t.Cleanup(httpServer.Close)
	client := mcp.NewClient(&mcp.Implementation{Name: "fleet acceptance", Version: "1.0"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: httpServer.URL + "/mcp",
		HTTPClient: &http.Client{Transport: bearerTransport{token: token}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })
	t.Run("fixed catalog", func(t *testing.T) {
		caps := session.InitializeResult().Capabilities
		if caps.Tools == nil || caps.Tools.ListChanged || caps.Logging == nil {
			t.Fatalf("unexpected center capabilities: %+v", caps)
		}
	})
	tools, err := session.ListTools(ctx, nil)
	if err != nil || len(tools.Tools) != 18 {
		t.Fatalf("tool catalog: %v, %v", tools, err)
	}
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "request_allocation",
		Arguments: map[string]any{"request_id": "fixture-mcp", "capabilities": []string{"serial"}}})
	if err != nil || result.IsError {
		t.Fatalf("MCP allocation: %v, %v", result, err)
	}
	items, err := storage.Allocations(ctx, token)
	if err != nil || len(items) != 1 || items[0].State != "queued" {
		t.Fatalf("MCP allocation not visible to REST storage: %v, %v", items, err)
	}
}
