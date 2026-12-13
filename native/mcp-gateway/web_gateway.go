// The MCP handler is mounted inside the authenticated station Web service.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"

	"decklab/mcp-gateway/internal/hostnetwork"
	"decklab/mcp-gateway/internal/logscan"
	"decklab/mcp-gateway/internal/stationapi"
	"decklab/mcp-gateway/internal/visualframe"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type catalog struct {
	StationURL     string `json:"stationURL"`
	api            *stationapi.Server
	Instructions   string              `json:"instructions"`
	OwnerTools     []string            `json:"ownerTools"`
	ToolExclusions map[string][]string `json:"toolExclusions"`
	Tools          []*mcp.Tool         `json:"tools"`
}

func toolError(message string) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: message}}}
}

func bridgeHandler(tool *mcp.Tool, c *catalog) (mcp.ToolHandler, error) {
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
		if tool.Name == "list_devices" || tool.Name == "get_capabilities" {
			return stationQuery(ctx, c.api, req.Extra.Header, tool.Name, args), nil
		}
		if c.api != nil {
			if result := stationTool(ctx, c.api, req.Extra.Header, tool.Name, args); result != nil {
				return result, nil
			}
		}
		return toolError("Tool unavailable for this credential"), nil
	}, nil
}
func serveCatalog(c catalog) (http.Handler, error) {
	if len(c.Tools) == 0 || c.api == nil || c.StationURL != "" {
		return nil, errors.New("invalid station tool catalog")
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
		handler, err := bridgeHandler(tool, &c)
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
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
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
	return errors.New("unknown station command")
}
