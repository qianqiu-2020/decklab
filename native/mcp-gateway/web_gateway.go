// Command decklab-mcp-gateway serves the authenticated Web process on loopback.
// The control process retains board leases, device checks and tool implementations.
package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/hostnetwork"
	"decklab/mcp-gateway/internal/logscan"
	"decklab/mcp-gateway/internal/visualframe"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type bridge struct {
	base, key string
	client    *http.Client
}

type toolBridge interface {
	post(context.Context, string, []byte, http.Header, any, int64) error
}

func newBridge(base, key string) (*bridge, error) {
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || len(key) < 32 {
		return nil, errors.New("invalid private bridge configuration")
	}
	return &bridge{base: base, key: key, client: &http.Client{
		Transport:     &http.Transport{},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Timeout:       3610 * time.Second,
	}}, nil
}

const maxBridgeResult = 8 << 20

// The visual API permits a 6 MiB Base64 screenshot and another 6 MiB
// of input observations. MCP carries both in structuredContent and text.
const maxVisualScreenshotResult = maxBridgeResult + 4*(6<<20)

func (b *bridge) post(ctx context.Context, path string, payload []byte, headers http.Header, out any, limit int64) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, b.base+path, bytes.NewReader(payload))
	if err != nil {
		return errors.New("invalid private bridge URL")
	}
	request.Header.Set("X-DeckLab-Bridge-Key", b.key)
	request.Header.Set("Content-Type", "application/json")
	for _, name := range []string{"Authorization", "X-DeckLab-MCP-Owner"} {
		if value := headers.Get(name); value != "" {
			request.Header.Set(name, value)
		}
	}
	response, err := b.client.Do(request)
	if err != nil {
		return errors.New("DeckLab control bridge unavailable; check the original operation before retrying")
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil || int64(len(data)) > limit || response.StatusCode != http.StatusOK || json.Unmarshal(data, out) != nil {
		return errors.New("invalid DeckLab control bridge reply; check the original operation before retrying")
	}
	return nil
}

type catalog struct {
	Instructions   string              `json:"instructions"`
	OwnerTools     []string            `json:"ownerTools"`
	ToolExclusions map[string][]string `json:"toolExclusions"`
	Tools          []*mcp.Tool         `json:"tools"`
}

func toolError(message string) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: message}}}
}

func bridgeHandler(b toolBridge, tool *mcp.Tool) (mcp.ToolHandler, error) {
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
		if err := b.post(ctx, "/call", payload, req.Extra.Header, &raw, limit); err != nil {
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

func service(b toolBridge, proxyKey string) (http.Handler, error) {
	var c catalog
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := b.post(ctx, "/catalog", nil, nil, &c, maxBridgeResult); err != nil {
		return nil, err
	}
	if len(c.Tools) == 0 || len(proxyKey) < 32 {
		return nil, errors.New("missing control tool catalog or gateway key")
	}
	impl := &mcp.Implementation{Name: "DeckLab", Version: "0.1.0"}
	options := &mcp.ServerOptions{Instructions: c.Instructions}
	scoped, owner := mcp.NewServer(impl, options), mcp.NewServer(impl, options)
	serversByGrant := make(map[string]*mcp.Server)
	for _, scope := range []string{"all", "device", "connection"} {
		if len(c.ToolExclusions[scope]) > 0 {
			serversByGrant[scope] = mcp.NewServer(impl, options)
		}
	}
	restricted := make(map[string]bool)
	for _, name := range c.OwnerTools {
		restricted[name] = true
	}
	for _, tool := range c.Tools {
		handler, err := bridgeHandler(b, tool)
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
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-DeckLab-Gateway-Key")), []byte(proxyKey)) != 1 ||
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
	if *ready == "" || flag.NArg() != 0 {
		return errors.New("a private readiness file from DeckLab is required")
	}
	var b toolBridge
	parentDone := make(chan struct{})
	if *pipe {
		channel := newPipeBridge(os.Stdin, os.Stdout)
		b = channel
		parentDone = channel.done
	} else {
		legacy, err := newBridge(os.Getenv("DECKLAB_MCP_BRIDGE_URL"), os.Getenv("DECKLAB_MCP_BRIDGE_KEY"))
		if err != nil {
			return err
		}
		b = legacy
		go func() {
			// Earlier Web processes hold the write end until exit.
			_, _ = io.Copy(io.Discard, os.Stdin)
			close(parentDone)
		}()
	}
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
		<-parentDone
		_ = srv.Close()
	}()
	err = srv.Serve(listener)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
