package server

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"decklab/fleet-center/internal/store"
)

//go:embed tools.json
var toolsJSON []byte

type maintenanceTransportKey struct{}

type toolDefinition struct {
	Name        string             `json:"name"`
	Description string             `json:"description"`
	Schema      *jsonschema.Schema `json:"inputSchema"`
	Operation   string             `json:"operation"`
}

func (s *Server) mcp() (http.Handler, error) {
	var catalog []toolDefinition
	if err := json.Unmarshal(toolsJSON, &catalog); err != nil {
		return nil, err
	}
	protocol := mcp.NewServer(&mcp.Implementation{Name: "DeckLab Fleet", Version: s.options.Version}, &mcp.ServerOptions{Capabilities: &mcp.ServerCapabilities{
		Tools: &mcp.ToolCapabilities{}, Logging: &mcp.LoggingCapabilities{},
	}})
	for _, entry := range catalog {
		if entry.Name == "request_maintenance_access" && s.options.Maintenance == nil {
			continue
		}
		if entry.Name == "" || entry.Schema == nil {
			return nil, errors.New("invalid center tool catalog")
		}
		validator, err := entry.Schema.Resolve(nil)
		if err != nil {
			return nil, err
		}
		protocol.AddTool(&mcp.Tool{Name: entry.Name, Description: entry.Description, InputSchema: entry.Schema},
			func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				raw := req.Params.Arguments
				if len(raw) == 0 {
					raw = json.RawMessage("{}")
				}
				var args map[string]any
				if json.Unmarshal(raw, &args) != nil || validator.Validate(args) != nil {
					return mcpError("Invalid tool arguments"), nil
				}
				if req.Extra == nil {
					return mcpError("Missing request credential"), nil
				}
				token, err := bearer(&http.Request{Header: req.Extra.Header})
				if err != nil {
					return mcpError("Missing request credential"), nil
				}
				decoder := json.NewDecoder(bytes.NewReader(raw))
				decoder.UseNumber()
				if err := decoder.Decode(&args); err != nil {
					return mcpError("Invalid tool arguments"), nil
				}
				value, err := s.callTool(ctx, token, entry, args, raw)
				if err != nil {
					var known *store.Error
					if errors.As(err, &known) {
						return mcpError(known.Code), nil
					}
					s.options.Logger.Error("fleet tool failed", "tool", entry.Name, "error", err)
					return mcpError("internal-error"), nil
				}
				data, err := json.Marshal(value)
				if err != nil {
					return nil, err
				}
				return &mcp.CallToolResult{StructuredContent: value,
					Content: []mcp.Content{&mcp.TextContent{Text: string(data)}}}, nil
			})
	}
	transport := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return protocol },
		&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, err := bearer(r)
		if err == nil {
			_, err = s.store.Project(r.Context(), token)
		}
		if err != nil {
			s.respond(w, nil, err)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, defaultBodyLimit)
		transport.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), maintenanceTransportKey{}, r.TLS != nil)))
	}), nil
}

func mcpError(message string) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: message}}}
}

func (s *Server) callTool(ctx context.Context, token string, entry toolDefinition, args map[string]any, raw json.RawMessage) (envelope, error) {
	id, _ := args["allocation_id"].(string)
	switch entry.Name {
	case "request_maintenance_access":
		var input maintenanceRequest
		if err := json.Unmarshal(raw, &input); err != nil {
			return nil, &store.Error{Status: 400, Code: "invalid-fields"}
		}
		secure, _ := ctx.Value(maintenanceTransportKey{}).(bool)
		return s.issueMaintenance(ctx, secure, token, input)
	case "list_nodes":
		items, err := s.store.Nodes(ctx, token)
		return envelope{"nodes": items}, err
	case "list_resources":
		items, err := s.store.Resources(ctx, token)
		return envelope{"resources": items}, err
	case "list_allocations":
		items, err := s.store.Allocations(ctx, token)
		return envelope{"allocations": items}, err
	case "request_allocation":
		var request store.AllocationRequest
		if err := json.Unmarshal(raw, &request); err != nil {
			return nil, &store.Error{Status: 400, Code: "invalid-fields"}
		}
		item, err := s.store.Allocate(ctx, token, request)
		return envelope{"allocation": item}, err
	case "get_allocation":
		item, err := s.store.Allocation(ctx, token, id)
		return envelope{"allocation": item}, err
	case "list_operations":
		items, err := s.store.Commands(ctx, token, id)
		return envelope{"commands": items}, err
	case "get_operation":
		cid, _ := args["command_id"].(string)
		item, err := s.store.Result(ctx, token, id, cid)
		return envelope{"command": item}, err
	default:
		if entry.Operation == "" {
			return nil, errors.New("missing tool operation")
		}
		requestID, _ := args["request_id"].(string)
		delete(args, "allocation_id")
		delete(args, "request_id")
		item, err := s.store.Submit(ctx, token, id, store.CommandRequest{RequestID: requestID, Kind: entry.Operation, Args: args})
		return envelope{"command": item}, err
	}
}
