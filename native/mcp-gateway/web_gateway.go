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
	"decklab/mcp-gateway/internal/mcptasks"
	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationapi"
	"decklab/mcp-gateway/internal/visualframe"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type taskBridge interface {
	mcptasks.Handler
	begin(context.Context, http.Header, string, json.RawMessage, stationapi.Object, bool) *mcp.CallToolResult
}

type catalog struct {
	StationURL     string `json:"stationURL"`
	api            *stationapi.Server
	tasks          taskBridge
	Instructions   string              `json:"instructions"`
	OwnerTools     []string            `json:"ownerTools"`
	ToolExclusions map[string][]string `json:"toolExclusions"`
	Tools          []*mcp.Tool         `json:"tools"`
	FlashPrompt    *flashPrompt        `json:"flashPrompt,omitempty"`
}

type flashPrompt struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Text        string `json:"text"`
}

const flashGuideURI = "decklab://guides/flash"

func (p *flashPrompt) get(_ context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
	if len(req.Params.Arguments) != 0 {
		return nil, errors.New("decklab-flash takes no arguments")
	}
	return &mcp.GetPromptResult{Description: p.Description, Messages: []*mcp.PromptMessage{
		{Role: "user", Content: &mcp.TextContent{Text: p.Text}},
	}}, nil
}

func (p *flashPrompt) read(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
	// The SDK matches the registered URI and fills in its URI and MIME type.
	return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{Text: p.Text}}}, nil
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
			return invalidArguments(tool.Name, &schema, instance), nil
		}
		if req.Extra == nil || req.Extra.Header.Get("Authorization") == "" {
			return toolError("Missing request credential"), nil
		}
		structuredOnly := req.Params.Meta["io.decklab/structuredOnly"] == true
		if c.tasks != nil && mcptasks.Enabled(ctx) {
			fields, _ := instance.(stationapi.Object)
			if result := c.tasks.begin(ctx, req.Extra.Header, tool.Name, args, fields, structuredOnly); result != nil {
				return result, nil
			}
		}
		if tool.Name == "list_devices" || tool.Name == "get_capabilities" {
			return stationQuery(ctx, c.api, req.Extra.Header, tool.Name, args), nil
		}
		if c.api != nil {
			if result := stationTool(ctx, c.api, req.Extra.Header, tool.Name, args); result != nil {
				return toolPresentation(tool.Name, result, structuredOnly), nil
			}
		}
		return toolError("Tool unavailable for this credential"), nil
	}, nil
}

// Only the consuming client can opt out of the duplicate JSON text. Keep
// errors, non-JSON content and the output schema on both execution paths.
func toolPresentation(name string, result *mcp.CallToolResult, structuredOnly bool) *mcp.CallToolResult {
	switch name {
	case "get_task", "list_tasks", "get_team_test_round", "get_flash_events":
		if result != nil && structuredOnly && !result.IsError && len(result.Content) == 1 {
			raw, ok := result.StructuredContent.(json.RawMessage)
			text, isText := result.Content[0].(*mcp.TextContent)
			if ok && isText && text.Text == string(raw) {
				result.Content = []mcp.Content{}
			}
		}
	}
	return result
}

func serveCatalog(c catalog) (http.Handler, error) {
	if len(c.Tools) == 0 || c.api == nil || c.StationURL != "" {
		return nil, errors.New("invalid station tool catalog")
	}
	impl := &mcp.Implementation{Name: "DeckLab", Version: "0.1.0"}
	// The prompt and the resource expose the same static guide to the same callers.
	canFlash := slices.ContainsFunc(c.Tools, func(t *mcp.Tool) bool { return t.Name == "start_flash" })
	newServer := func(scope string) *mcp.Server {
		caps := &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}, Logging: &mcp.LoggingCapabilities{}}
		instructions := c.Instructions
		p := c.FlashPrompt
		if scope == stationaccess.CaseMCP {
			instructions = "Team case definitions only. Search by name and read options before creation. Present the steps and expected results for confirmation. A definition may take effect immediately. Scripts, reviews and devices are not authorized. For ambiguous writes query the original receipt, never resubmit."
		} else if scope == stationaccess.CaseDebugMCP {
			instructions = "Single personal board for TitanX case development. Start with list_devices. Read options and search by name before creating. Keep the create request_id as creation_request_id for editing or submitting that case. You may also edit the existing case authorized by the owner. Read the current revision before updates. Confirm changes, reboots and automatic merges with the user. Check verification using the submit request_id and verify_id, then check the merge and run a separate plan. Host scripts require an exact owner-approved code and digest. Query original receipts after ambiguous writes. Never repeat an uncertain submission."
		} else if p != nil && p.Name == "decklab-flash" && p.Text != "" && canFlash &&
			!slices.Contains(c.ToolExclusions[scope], "start_flash") &&
			(scope == "owner" || !slices.Contains(c.OwnerTools, "start_flash")) {
			caps.Prompts = &mcp.PromptCapabilities{}
			caps.Resources = &mcp.ResourceCapabilities{}
			instructions += " Before planning a flash or OTA test, read this server's MCP resource " + flashGuideURI +
				" once per session unless the decklab-flash guide is already loaded. If unavailable, follow the tool descriptions."
		}
		server := mcp.NewServer(impl, &mcp.ServerOptions{Instructions: instructions, Capabilities: caps})
		if caps.Prompts != nil {
			server.AddPrompt(&mcp.Prompt{Name: p.Name, Description: p.Description}, p.get)
			server.AddResource(&mcp.Resource{
				URI: flashGuideURI, Name: p.Name, Description: p.Description,
				MIMEType: "text/markdown", Size: int64(len(p.Text)),
			}, p.read)
		}
		return server
	}
	scoped, owner := newServer(""), newServer("owner")
	// Fleet grants are device maintainers for the existing board tools.
	// They do not convey access to locally configured station probes.
	fleet := newServer("device:maintainer")
	authors := newServer(stationaccess.CaseMCP)
	debuggers := newServer(stationaccess.CaseDebugMCP)
	serversByGrant := make(map[string]*mcp.Server)
	for scope, excluded := range c.ToolExclusions {
		if scope != "owner" && len(excluded) > 0 {
			serversByGrant[scope] = newServer(scope)
		}
	}
	if c.tasks != nil {
		servers := []*mcp.Server{owner, scoped, authors, debuggers, fleet}
		for _, server := range serversByGrant {
			servers = append(servers, server)
		}
		for _, server := range servers {
			if err := mcptasks.Register(server, c.tasks); err != nil {
				return nil, err
			}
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
		if stationaccess.CaseTool(tool.Name) {
			authors.AddTool(tool, handler)
		}
		if stationaccess.CaseDebugTool(tool.Name) {
			debuggers.AddTool(tool, handler)
		}
		if !restricted[tool.Name] {
			if !stationapi.ChannelTool(tool.Name) {
				scoped.AddTool(tool, handler)
				if !slices.Contains(c.ToolExclusions["device:maintainer"], tool.Name) {
					fleet.AddTool(tool, handler)
				}
			}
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
		if r.Header.Get("X-DeckLab-MCP-Grant-Scope") == stationaccess.CaseMCP {
			return authors
		}
		if r.Header.Get("X-DeckLab-MCP-Grant-Scope") == stationaccess.CaseDebugMCP {
			return debuggers
		}
		if r.Header.Get("X-DeckLab-MCP-Fleet") == "1" && r.Header.Get("X-DeckLab-MCP-Grant-Scope") == "device:maintainer" {
			return fleet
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
		limit := int64(65536)
		scope := r.Header.Get("X-DeckLab-MCP-Grant-Scope")
		if r.Header.Get("X-DeckLab-MCP-Owner") == "1" || scope == stationaccess.CaseDebugMCP || scope == stationaccess.CaseMCP || scope == "all:maintainer" || scope == "device:maintainer" {
			// The authenticated Web proxy has already checked the tool name.
			limit = 512 << 10
		}
		r.Body = http.MaxBytesReader(w, r.Body, limit)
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
