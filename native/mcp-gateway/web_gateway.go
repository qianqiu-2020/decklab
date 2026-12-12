// Command decklab-mcp-gateway serves the authenticated Web process on loopback.
// The control process retains board leases, device checks and tool implementations.
package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/hostnetwork"
	"decklab/mcp-gateway/internal/logscan"
	"decklab/mcp-gateway/internal/stationapi"
	"decklab/mcp-gateway/internal/visualframe"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const maxBridgeResult = 8 << 20

// The visual API permits a 6 MiB Base64 screenshot and another 6 MiB
// of input observations. MCP carries both in structuredContent and text.
const maxVisualScreenshotResult = maxBridgeResult + 4*(6<<20)

type catalog struct {
	StationURL     string `json:"stationURL"`
	api            *stationapi.Server
	StationQueries bool                `json:"stationQueries"`
	Instructions   string              `json:"instructions"`
	OwnerTools     []string            `json:"ownerTools"`
	ToolExclusions map[string][]string `json:"toolExclusions"`
	Tools          []*mcp.Tool         `json:"tools"`
}

func toolError(message string) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: message}}}
}

func bridgeHandler(b *pipeBridge, tool *mcp.Tool, c *catalog) (mcp.ToolHandler, error) {
	data, err := json.Marshal(tool.InputSchema)
	if err != nil {
		return nil, err
	}
	var schema jsonschema.Schema
	if err := json.Unmarshal(data, &schema); err != nil {
		return nil, err
	}
	validator, err := schema.Resolve(nil)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.Params.Arguments
		if len(args) == 0 {
			args = json.RawMessage("{}")
		}
		var instance any
		if json.Unmarshal(args, &instance) != nil || validator.Validate(instance) != nil {
			return toolError("Invalid arguments for " + tool.Name + "; see the tool's input schema"), nil
		}
		if req.Extra == nil || req.Extra.Header.Get("Authorization") == "" {
			return toolError("Missing request credential"), nil
		}
		if c.StationQueries && (tool.Name == "list_devices" || tool.Name == "get_capabilities") {
			return stationQuery(ctx, b, c.api, req.Extra.Header, tool.Name, args), nil
		}
		if c.api != nil {
			if result := stationTool(ctx, b, c.api, req.Extra.Header, tool.Name, args); result != nil {
				return result, nil
			}
		}
		if b == nil {
			return toolError("Tool unavailable for this credential"), nil
		}
		payload, err := json.Marshal(struct {
			Name string          `json:"name"`
			Args json.RawMessage `json:"arguments"`
		}{tool.Name, args})
		if err != nil {
			return nil, err
		}
		limit := int64(maxBridgeResult)
		if arguments, ok := instance.(map[string]any); ok && tool.Name == "run_board_visual_test" && arguments["include_screenshot"] == true {
			limit = maxVisualScreenshotResult
		}
		var raw json.RawMessage
		if err := b.request(ctx, "call", payload, req.Extra.Header, &raw, limit); err != nil {
			return toolError(err.Error()), nil
		}
		var result mcp.CallToolResult
		if err := json.Unmarshal(raw, &result); err != nil {
			return nil, errors.New("invalid control tool result")
		}
		// Preserve 64-bit offsets and counters when relaying structured JSON.
		if result.StructuredContent != nil {
			var exact struct {
				Data json.RawMessage `json:"structuredContent"`
			}
			if err := json.Unmarshal(raw, &exact); err != nil {
				return nil, err
			}
			result.StructuredContent = exact.Data
		}
		return &result, nil
	}, nil
}

func service(b *pipeBridge, proxyKey string) (http.Handler, error) {
	var c catalog
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := b.request(ctx, "catalog", nil, nil, &c, maxBridgeResult); err != nil {
		return nil, err
	}
	return serveCatalog(b, c, proxyKey)
}

func serveCatalog(b *pipeBridge, c catalog, proxyKey string) (http.Handler, error) {
	if len(c.Tools) == 0 || (b != nil && len(proxyKey) < 32) || (b == nil && c.api == nil) {
		return nil, errors.New("missing control tool catalog or gateway key")
	}
	if b != nil && c.StationURL != "" {
		// A remote adapter or an older Web process may only support the
		// original pipe. Select the transport once, never on a request error.
		c.api, _ = stationapi.Local(c.StationURL)
	}
	impl := &mcp.Implementation{Name: "DeckLab", Version: "0.1.0"}
	// The catalog is fixed at startup. Do not infer listChanged from AddTool.
	options := &mcp.ServerOptions{Instructions: c.Instructions, Capabilities: &mcp.ServerCapabilities{
		Tools: &mcp.ToolCapabilities{}, Logging: &mcp.LoggingCapabilities{},
	}}
	scoped, owner := mcp.NewServer(impl, options), mcp.NewServer(impl, options)
	serversByGrant := make(map[string]*mcp.Server)
	for scope, excluded := range c.ToolExclusions {
		if scope != "owner" && len(excluded) > 0 {
			serversByGrant[scope] = mcp.NewServer(impl, options)
		}
	}
	restricted := make(map[string]bool)
	for _, name := range c.OwnerTools {
		restricted[name] = true
	}
	for _, tool := range c.Tools {
		handler, err := bridgeHandler(b, tool, &c)
		if err != nil {
			return nil, fmt.Errorf("invalid tool schema for %s: %w", tool.Name, err)
		}
		if !slices.Contains(c.ToolExclusions["owner"], tool.Name) {
			owner.AddTool(tool, handler)
		}
		if !restricted[tool.Name] {
			scoped.AddTool(tool, handler)
			for scope, server := range serversByGrant {
				if !slices.Contains(c.ToolExclusions[scope], tool.Name) {
					server.AddTool(tool, handler)
				}
			}
		}
	}
	mcpHandler := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		if r.Header.Get("X-DeckLab-MCP-Owner") == "1" {
			return owner
		}
		if server := serversByGrant[r.Header.Get("X-DeckLab-MCP-Grant-Scope")]; server != nil {
			return server
		}
		return scoped
	}, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mcp" || r.URL.RawQuery != "" {
			http.NotFound(w, r)
			return
		}
		if (b != nil && subtle.ConstantTimeCompare([]byte(r.Header.Get("X-DeckLab-Gateway-Key")), []byte(proxyKey)) != 1) ||
			!strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "DeckLab credential required", http.StatusUnauthorized)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 65536)
		mcpHandler.ServeHTTP(w, r)
	}), nil
}

func runWeb() error {
	if len(os.Args) == 2 && os.Args[1] == "interface-addresses" {
		addresses, err := hostnetwork.Addresses()
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(addresses)
	}
	if len(os.Args) > 1 && os.Args[1] == "--check-visual-frame" {
		return visualframe.Run(os.Stdin, os.Stdout, os.Args[2:])
	}
	if len(os.Args) > 1 && os.Args[1] == "archive-boots" {
		return logscan.Boots(os.Stdin, os.Stdout, os.Args[2:])
	}
	if len(os.Args) > 1 && os.Args[1] == "archive-search" {
		return logscan.Run(os.Stdin, os.Stdout, os.Args[2:])
	}
	if len(os.Args) == 2 && os.Args[1] == "--tool-pipe-version" {
		_, err := fmt.Fprintln(os.Stdout, "1")
		return err
	}
	ready := flag.String("ready-file", "", "private host readiness file")
	pipe := flag.Bool("tool-pipe", false, "use inherited pipes for private DeckLab tool calls")
	flag.Parse()
	if *ready == "" || !*pipe || flag.NArg() != 0 {
		return errors.New("a private readiness file and tool pipes from DeckLab are required")
	}
	b := newPipeBridge(os.Stdin, os.Stdout)
	handler, err := service(b, os.Getenv("DECKLAB_MCP_GATEWAY_KEY"))
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer listener.Close()
	info, err := json.Marshal(map[string]any{"host": "127.0.0.1", "port": listener.Addr().(*net.TCPAddr).Port})
	if err != nil {
		return err
	}
	if err := os.WriteFile(*ready+".tmp", info, 0600); err != nil {
		return err
	}
	if err := os.Rename(*ready+".tmp", *ready); err != nil {
		return err
	}
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second}
	go func() {
		<-b.done
		_ = srv.Close()
	}()
	err = srv.Serve(listener)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
