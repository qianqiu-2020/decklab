package main

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"decklab/mcp-gateway/internal/stationapi"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Keep the human-readable text for clients that ignore structuredContent.
// Do not forward the raw station error body or the caller's arguments.
func toolError(message string) *mcp.CallToolResult {
	return toolFailure(errors.New(message))
}

func toolFailure(err error) *mcp.CallToolResult {
	fields, message := failureDetails(err)
	return &mcp.CallToolResult{IsError: true, StructuredContent: fields, Content: []mcp.Content{&mcp.TextContent{Text: message}}}
}

func failureDetails(err error) (stationapi.Object, string) {
	code, message, hint := "tool-error", err.Error(), ""
	plain := message
	fields := stationapi.Object{}
	var f *stationapi.Failure
	if errors.As(err, &f) {
		if f.Status > 0 {
			fields["status"] = f.Status
			code = fmt.Sprintf("http-%d", f.Status)
		}
		if err == f {
			plain = strings.TrimPrefix(f.Message, fmt.Sprintf("HTTP %d: ", f.Status))
		}
		if c, _ := f.Detail["code"].(string); c != "" {
			code = c
		}
		for _, k := range []string{"field", "blocking_task_id", "target_id", "target_generation", "available", "outcome", "written", "task_id"} {
			if v, ok := f.Detail[k]; ok {
				fields[k] = v
			}
		}
		switch code {
		case "channel-unconfirmed":
			fields["request_id"] = f.Detail["request_id"]
			hint = "Use get_channel_request with the original request_id and the same credential."
		case "serial-input-held":
			hint = "Check list_terminal_sessions on this board. After confirming work stopped, close your own desktop if it owns input, or return your own keyboard with manage_terminal_input(sid=serial, action=release, connection_id, observed=serial_input_owner.id). Never take over another controller. Verify serial_input_owner is null, then recheck get_input_owner and the original generation before recovery."
		case "lease-unconfirmed":
			hint = "Check get_input_owner and the original operation. If free, use claim_board again. Do not repeat an uncertain write. After work stops you can still return your own serial input via list_terminal_sessions and manage_terminal_input(action=release), or close your own desktop. Never restart or change credentials to clear a lease."
		case "lease-proof-unavailable":
			hint = "Check get_input_owner. If the requested resource is free, use claim_board again. For board recovery use expected_generation=input_owner.generation. For a command session select the exact entry in channel_owners and use its channel and generation. Only an authorized maintainer or owner, after the operator confirms the original process stopped, may use recover_board_lease with process_stopped_confirmed=true and a reason. Never take over active or center-managed work."
		case "stream-prepare-required":
			hint = "Check flash_capabilities, then use prepare_stream_flash with binding_revision. Review result.stream_preparation and its new USB generation before confirmation."
		case "removable-media-unavailable":
			hint = "Check flash_capabilities on the current USB attachment. Require a verified target.serial and removable_media_supported=true. Never substitute an internal disk."
		case "storage-not-found", "storage-default-unavailable":
			hint = "Check inspect_flash_disks on the current target. Review result.storage_inventory.storages[].id before choosing a disk."
		case "invalid-arguments":
			hint = "Check the named field in the tool input schema."
			if field, _ := fields["field"].(string); strings.HasPrefix(field, "target.target_") {
				hint = "Copy target_id and target_generation together from the relevant verified USB receipt."
			}
		default:
			if f.Status == 423 && fields["blocking_task_id"] != nil {
				hint = "Check the blocking task with get_task. Do not repeat a write."
			} else if f.Detail["outcome"] == "unknown" || strings.HasSuffix(code, "-unconfirmed") {
				hint = "Inspect the original operation before taking further action. Do not repeat an uncertain write."
			}
		}
	}
	fields["ok"], fields["code"], fields["message"], fields["hint"] = false, code, plain, hint
	if hint != "" {
		message += " " + hint
	}
	return fields, message
}

// Only run this diagnostic after the full schema rejected the request. Use
// schema-defined names, never a validator error containing input values.
func invalidArguments(name string, schema *jsonschema.Schema, instance any) *mcp.CallToolResult {
	field, reason := argumentProblem(schema, instance, "")
	return toolFailure(&stationapi.Failure{
		Message: fmt.Sprintf("Invalid arguments for %s: %s %s", name, field, reason),
		Detail:  stationapi.Object{"code": "invalid-arguments", "field": field},
	})
}

func argumentProblem(s *jsonschema.Schema, value any, prefix string) (string, string) {
	if items, ok := value.([]any); ok && s.Items != nil {
		if check, err := s.Items.Resolve(nil); err == nil {
			for i, v := range items {
				if check.Validate(v) != nil {
					return argumentProblem(s.Items, v, fmt.Sprintf("%s[%d].", strings.TrimSuffix(prefix, "."), i))
				}
			}
		}
	}
	if m, ok := value.(map[string]any); ok {
		// An optional object (such as get_flash_events.target) can be
		// wrapped in anyOf with null. Diagnose its fields, not the wrapper.
		if s.Type == "" {
			for _, branch := range s.AnyOf {
				if branch.Type == "object" {
					return argumentProblem(branch, m, prefix)
				}
			}
		}
		for _, name := range s.Required {
			if _, has := m[name]; !has {
				return prefix + name, "is required"
			}
		}
		if _, batch := m["targets"]; !batch && s.Properties["targets"] != nil && s.Else != nil {
			for _, name := range s.Else.Required {
				if _, has := m[name]; !has {
					return prefix + name, "is required for a single target"
				}
			}
		}
		if prefix == "target." && len(s.AnyOf) > 0 {
			_, id := m["target_id"]
			_, generation := m["target_generation"]
			if id && !generation {
				return prefix + "target_generation", "is required with target_id"
			}
			if generation && !id {
				return prefix + "target_id", "is required with target_generation"
			}
		}
		for _, name := range slices.Sorted(maps.Keys(s.Properties)) {
			v, has := m[name]
			if !has {
				continue
			}
			child := s.Properties[name]
			if check, err := child.Resolve(nil); err == nil && check.Validate(v) != nil {
				return argumentProblem(child, v, prefix+name+".")
			}
		}
	}
	field := strings.TrimSuffix(prefix, ".")
	if field == "" {
		return "arguments", "must be an object matching the listed fields"
	}
	if field == "target" {
		if len(s.AnyOf) > 0 {
			return field, "must be an object with device or both target_id and target_generation"
		}
		return field, "must be a USB object with target_id and target_generation"
	}
	if s.Type != "" && len(s.Enum) == 0 {
		return field, "must match type " + s.Type
	}
	return field, "does not match the listed choices or type"
}
