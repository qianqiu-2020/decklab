// Package mcptasks binds the 2026-07-28 Tasks extension to the Go MCP SDK.
// Work, ownership, durable state and cancellation stay with the station.
package mcptasks

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"decklab/mcp-gateway/internal/strictjson"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	version   = "2026-07-28"
	extension = "io.modelcontextprotocol/tasks"
)

// State is a snapshot. Only tasks/get exposes the status-specific payload.
// A nil TTLms represents an unlimited lifetime and must appear as JSON null.
type State struct {
	TaskID         string              `json:"taskId"`
	Status         string              `json:"status"`
	StatusMessage  string              `json:"statusMessage,omitempty"`
	CreatedAt      string              `json:"createdAt"`
	LastUpdatedAt  string              `json:"lastUpdatedAt"`
	TTLms          *int64              `json:"ttlMs"`
	PollIntervalMs int64               `json:"pollIntervalMs,omitempty"`
	Result         *mcp.CallToolResult `json:"result,omitempty"`
	Error          *jsonrpc.Error      `json:"error,omitempty"`
	InputRequests  map[string]any      `json:"inputRequests,omitempty"`
}

// Handler authorizes each operation using the current request headers.
// Manage returns a snapshot for tasks/get and an empty success for writes.
type Handler interface {
	Manage(ctx context.Context, header http.Header, method, taskID string, responses map[string]any) (*State, error)
}

type taskResult struct {
	mcp.ResultBase
	ResultType string `json:"resultType"`
	*State
	Result *completedTool `json:"result,omitempty"`
}

// The SDK sets resultType only for top-level method results. Embed the
// exported fields without the SDK marshaler so a nested CallToolResult also
// conforms to the 2026-07-28 core schema.
type toolFields mcp.CallToolResult
type completedTool struct {
	ResultType string `json:"resultType"`
	toolFields
}

type taskParams struct {
	mcp.ParamsBase
	TaskID         json.RawMessage `json:"taskId"`
	InputResponses json.RawMessage `json:"inputResponses,omitempty"`
}

type scopeKey struct{}

type requestScope struct {
	call, form bool
	header     http.Header
	created    *State
}

// Enabled reports whether this particular tools/call accepts a task.
func Enabled(ctx context.Context) bool {
	s, _ := ctx.Value(scopeKey{}).(*requestScope)
	return s != nil && s.call
}

// Elicitation reports whether this request allows form elicitation.
func Elicitation(ctx context.Context) bool {
	s, _ := ctx.Value(scopeKey{}).(*requestScope)
	return s != nil && s.form
}

// Created replaces the tool response with a task handle. The tool must call
// this before returning, after the handle is durable and immediately readable.
func Created(ctx context.Context, state *State) {
	if s, _ := ctx.Value(scopeKey{}).(*requestScope); s != nil && s.call && state != nil {
		seed := *state
		seed.Result, seed.Error, seed.InputRequests = nil, nil, nil
		s.created = &seed
	}
}

func capabilities(meta map[string]any) (tasks, form bool) {
	if meta[mcp.MetaKeyProtocolVersion] != version {
		return false, false
	}
	caps, _ := meta[mcp.MetaKeyClientCapabilities].(map[string]any)
	extensions, _ := caps["extensions"].(map[string]any)
	_, tasks = extensions[extension].(map[string]any)
	elicitation, ok := caps["elicitation"].(map[string]any)
	_, form = elicitation["form"].(map[string]any)
	// An empty elicitation capability is the original spelling of form-only.
	return tasks, ok && (len(elicitation) == 0 || form)
}

func missingCapability() *jsonrpc.Error {
	return &jsonrpc.Error{
		Code:    mcp.CodeMissingRequiredClientCapabilities,
		Message: "Missing required client capability",
		Data:    json.RawMessage(`{"requiredCapabilities":{"extensions":{"` + extension + `":{}}}}`),
	}
}

// MissingForm is returned when the current request concerns an outstanding
// form but did not declare support for form-mode elicitation.
func MissingForm() *jsonrpc.Error {
	return &jsonrpc.Error{
		Code:    mcp.CodeMissingRequiredClientCapabilities,
		Message: "Missing form elicitation capability",
		Data:    json.RawMessage(`{"requiredCapabilities":{"elicitation":{"form":{}}}}`),
	}
}

func internalError() *jsonrpc.Error {
	return &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "Cannot retrieve task state"}
}

func (s *State) valid() bool {
	if s == nil || s.TaskID == "" || s.CreatedAt == "" || s.LastUpdatedAt == "" ||
		s.PollIntervalMs < 0 || s.TTLms != nil && *s.TTLms < 0 {
		return false
	}
	switch s.Status {
	case "working", "input_required", "completed", "failed", "cancelled":
		return true
	}
	return false
}

// Register keeps the SDK's transport, method dispatch and tool selection.
// Its typed ToolHandler only returns CallToolResult, so the receiving
// middleware substitutes the polymorphic result after the actual tool runs.
func Register(s *mcp.Server, h Handler) error {
	if s == nil || h == nil {
		return errors.New("tasks require a server and handler")
	}
	for _, method := range []string{"tasks/get", "tasks/update", "tasks/cancel"} {
		err := mcp.AddReceivingCustomMethod(s, method, func(ctx context.Context, _ *mcp.ServerSession, p *taskParams) (*taskResult, error) {
			return manage(ctx, h, method, p)
		})
		if err != nil {
			return err
		}
	}
	s.AddReceivingMiddleware(receive)
	return nil
}

func receive(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		switch method {
		case "server/discover":
			res, err := next(ctx, method, req)
			// ServerOptions.Capabilities is shared with legacy initialize.
			if discovery, ok := res.(*mcp.DiscoverResult); ok && err == nil {
				discovery.Capabilities.AddExtension(extension, nil)
			}
			return res, err
		case "tools/call":
			tasks, form := capabilities(req.GetParams().GetMeta())
			if !tasks {
				return next(ctx, method, req)
			}
			scope := &requestScope{call: true, form: form}
			res, err := next(context.WithValue(ctx, scopeKey{}, scope), method, req)
			if err == nil && scope.created != nil {
				if !scope.created.valid() {
					return nil, internalError()
				}
				return &taskResult{ResultType: "task", State: scope.created}, nil
			}
			return res, err
		case "tasks/get", "tasks/cancel", "tasks/update":
			if !mcp.HasParams(req) || req.GetParams().GetMeta()[mcp.MetaKeyProtocolVersion] != version {
				return nil, &jsonrpc.Error{Code: jsonrpc.CodeMethodNotFound, Message: "Tasks extension unavailable"}
			}
			tasks, form := capabilities(req.GetParams().GetMeta())
			if !tasks {
				return nil, missingCapability()
			}
			// The SDK's custom-method callback receives only session and params.
			// Authentication must come from the current request, not its session.
			if req.GetExtra() == nil {
				return nil, internalError()
			}
			ctx = context.WithValue(ctx, scopeKey{}, &requestScope{header: req.GetExtra().Header, form: form})
		}
		return next(ctx, method, req)
	}
}

func manage(ctx context.Context, h Handler, method string, p *taskParams) (*taskResult, error) {
	var taskID string
	if json.Unmarshal(p.TaskID, &taskID) != nil || taskID == "" {
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "Invalid taskId"}
	}
	var responses map[string]any
	if method == "tasks/update" {
		// Decode only writes. A read can never submit an answer, even on retry.
		value, err := strictjson.Decode(p.InputResponses)
		var ok bool
		responses, ok = value.(map[string]any)
		if err != nil || !ok {
			return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "Invalid inputResponses"}
		}
	}
	scope, _ := ctx.Value(scopeKey{}).(*requestScope)
	if scope == nil || scope.header == nil {
		return nil, internalError()
	}
	state, err := h.Manage(ctx, scope.header, method, taskID, responses)
	if err != nil {
		var rpc *jsonrpc.Error
		if errors.As(err, &rpc) {
			return nil, rpc
		}
		return nil, internalError()
	}
	result := &taskResult{ResultType: "complete"}
	if method != "tasks/get" {
		return result, nil
	}
	if !state.valid() || state.TaskID != taskID ||
		(state.Status == "completed") != (state.Result != nil) ||
		(state.Status == "failed") != (state.Error != nil) ||
		(state.Status == "input_required") != (len(state.InputRequests) > 0) {
		return nil, internalError()
	}
	if state.Status == "input_required" && !scope.form {
		return nil, MissingForm()
	}
	result.State = state
	if state.Status == "completed" {
		if state.Result.NeedsInput() || len(state.Result.InputRequests) != 0 || state.Result.RequestState != "" {
			return nil, internalError()
		}
		fields := toolFields(*state.Result)
		if fields.Content == nil {
			fields.Content = []mcp.Content{}
		}
		result.Result = &completedTool{ResultType: "complete", toolFields: fields}
	}
	return result, nil
}
