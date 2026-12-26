package mcptasks

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// CheckHeaders runs on the authenticated HTTP request before the Web proxy
// flattens headers. The SDK knows the core Mcp-Name mappings but not the
// extension's taskId mapping. Reject mismatches here to return HTTP 400.
// A false return means the response has already been written.
func CheckHeaders(w http.ResponseWriter, r *http.Request, request map[string]any) bool {
	if r.Method != http.MethodPost {
		return true
	}
	id, hasID := request["id"]
	reject := func(err *jsonrpc.Error) bool {
		response := map[string]any{"jsonrpc": "2.0", "error": err}
		if hasID && id != nil {
			response["id"] = id
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(response)
		return false
	}
	if request == nil && r.Header.Get("Mcp-Protocol-Version") == version && taskMethod(r.Header.Get("Mcp-Method")) {
		// An ambiguous document (e.g. two taskId keys) has no safe routing key.
		return reject(&jsonrpc.Error{Code: jsonrpc.CodeInvalidRequest, Message: "Invalid task request"})
	}
	method, _ := request["method"].(string)
	params, _ := request["params"].(map[string]any)
	meta, _ := params["_meta"].(map[string]any)
	if !hasID || meta[mcp.MetaKeyProtocolVersion] != version && r.Header.Get("Mcp-Protocol-Version") != version {
		return true
	}
	notifications, _ := params["notifications"].(map[string]any)
	_, taskIDs := notifications["taskIds"]
	tasks, _ := capabilities(meta)
	if !taskMethod(method) && !(method == "subscriptions/listen" && taskIDs) && !(method == "tools/call" && tasks) {
		return true
	}
	// The SDK accepts a fractional number via its legacy float fallback and
	// rounds the ID before dispatch. Reject it before a write can be admitted.
	if !validRequestID(id) {
		id = nil
		return reject(&jsonrpc.Error{Code: jsonrpc.CodeInvalidRequest, Message: "Invalid request id"})
	}
	if method == "tools/call" {
		// Its header mapping is already enforced by the SDK.
		return true
	}
	headerMismatch := func() bool {
		return reject(&jsonrpc.Error{Code: mcp.CodeHeaderMismatch, Message: "Missing or mismatched MCP task header"})
	}
	if _, ok := meta[mcp.MetaKeyProtocolVersion].(string); !ok {
		return reject(&jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "Missing request protocol version"})
	}
	if values := r.Header.Values("Mcp-Protocol-Version"); len(values) != 1 || values[0] != version || values[0] != meta[mcp.MetaKeyProtocolVersion] {
		return headerMismatch()
	}
	if values := r.Header.Values("Mcp-Method"); len(values) != 1 || values[0] != method {
		return headerMismatch()
	}
	if _, ok := meta[mcp.MetaKeyClientCapabilities].(map[string]any); !ok {
		return reject(&jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "Missing client capabilities"})
	}
	if method == "subscriptions/listen" {
		// DeckLab answers this method at the Web edge before SDK dispatch.
		if !tasks {
			return reject(missingCapability())
		}
		return true
	}
	if taskID, ok := params["taskId"].(string); ok && taskID != "" {
		names := r.Header.Values("Mcp-Name")
		if len(names) != 1 || !matchesName(names[0], taskID) {
			return headerMismatch()
		}
	}
	return true
}

func validRequestID(id any) bool {
	switch v := id.(type) {
	case string, int, int64:
		return true
	case json.Number: // strictjson.Decode preserves large integer IDs.
		_, err := v.Int64()
		return err == nil
	case float64:
		return float64(int64(v)) == v
	}
	return false
}

func taskMethod(method string) bool {
	return method == "tasks/get" || method == "tasks/update" || method == "tasks/cancel"
}

func matchesName(name, taskID string) bool {
	if strings.TrimSpace(name) != name {
		return false
	}
	for _, c := range name {
		if c < 0x20 || c > 0x7e {
			return false
		}
	}
	if strings.HasPrefix(name, "=?base64?") && strings.HasSuffix(name, "?=") {
		raw, err := base64.StdEncoding.DecodeString(strings.TrimSuffix(strings.TrimPrefix(name, "=?base64?"), "?="))
		return err == nil && string(raw) == taskID
	}
	return name == taskID
}
