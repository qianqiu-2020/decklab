package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"

	"decklab/mcp-gateway/internal/stationapi"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A station reader returns one authorized API response. It never sees any
// presentation options. Old control processes do not advertise this operation.
func stationQuery(ctx context.Context, b *pipeBridge, server *stationapi.Server, h http.Header, name string, args json.RawMessage) *mcp.CallToolResult {
	route := "/api/capabilities"
	if name == "list_devices" {
		route = "/api/devices"
	}
	raw, err := stationRead(ctx, b, server, h, route)
	if err != nil {
		return toolError(err.Error())
	}
	if name == "list_devices" {
		var opts stationapi.DirectoryOptions
		if json.Unmarshal(args, &opts) != nil {
			return toolError("Invalid tool arguments")
		}
		if opts.Device != "" || opts.Compact {
			result, err := stationapi.Decode(raw)
			if err != nil {
				return toolError(err.Error())
			}
			result, err = stationapi.Directory(result, opts)
			if err != nil {
				return toolError(err.Error())
			}
			return stationResult(result)
		}
	}
	return stationResult(raw)
}

func stationRead(ctx context.Context, b *pipeBridge, server *stationapi.Server, h http.Header, route string) (json.RawMessage, error) {
	if b == nil {
		if server == nil {
			return nil, errors.New("station unavailable")
		}
		session := server.Session(h.Get("Authorization"), "web", h.Get("X-DeckLab-MCP-Caller"))
		data, err := session.Get(ctx, stationapi.Attachment{}, route, nil)
		if err != nil {
			return nil, err
		}
		return json.Marshal(data)
	}
	query, _ := json.Marshal(route)
	var reply struct {
		Data    json.RawMessage `json:"data"`
		IsError bool            `json:"isError"`
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := b.request(ctx, "station-query", query, h, &reply, maxVisualScreenshotResult); err != nil {
		return nil, err
	}
	if reply.IsError && len(reply.Content) > 0 {
		return nil, errors.New(reply.Content[0].Text)
	}
	if reply.IsError || len(reply.Data) == 0 {
		return nil, errors.New("Invalid station query result")
	}
	return reply.Data, nil
}

func stationAttachment(ctx context.Context, b *pipeBridge, server *stationapi.Server, h http.Header, args stationapi.Object) (stationapi.Attachment, error) {
	selector, _ := args["device"].(string)
	if selector == "" {
		return stationapi.Attachment{}, nil
	}
	raw, err := stationRead(ctx, b, server, h, "/api/devices")
	if err != nil {
		return stationapi.Attachment{}, err
	}
	directory, err := stationapi.Decode(raw)
	if err != nil {
		return stationapi.Attachment{}, err
	}
	return stationapi.Select(directory, selector)
}

type boardQuery func(*stationapi.Session, context.Context, stationapi.Attachment, stationapi.Object) (stationapi.Object, error)

// The catalogue determines visibility and validates the public schema first.
// These operations all resolve exactly one live directory row before use.
var boardQueries = map[string]boardQuery{
	"list_logs":                 (*stationapi.Session).Logs,
	"read_boot":                 (*stationapi.Session).Boot,
	"search_boots":              (*stationapi.Session).SearchBoots,
	"read_archive_log":          (*stationapi.Session).ArchiveLog,
	"read_log_preview":          (*stationapi.Session).LogPreview,
	"read_live_log_preview":     (*stationapi.Session).LivePreview,
	"read_task_serial_log":      (*stationapi.Session).TaskLog,
	"get_log_download":          (*stationapi.Session).LogDownload,
	"create_log_line_link":      (*stationapi.Session).LogLine,
	"list_archived_commands":    (*stationapi.Session).ArchivedCommands,
	"list_recorded_commands":    (*stationapi.Session).RecordedCommands,
	"get_input_owner":           (*stationapi.Session).InputOwner,
	"list_terminal_sessions":    (*stationapi.Session).Sessions,
	"read_terminal":             (*stationapi.Session).Terminal,
	"read_terminal_screen":      (*stationapi.Session).Screen,
	"read_command_serial":       (*stationapi.Session).CommandSerial,
	"get_activity":              (*stationapi.Session).Activity,
	"hardware_actions":          (*stationapi.Session).Hardware,
	"verify_adb_wiring":         (*stationapi.Session).VerifyADB,
	"get_serial_capture_events": (*stationapi.Session).CaptureEvents,
	"get_board_usage_history":   (*stationapi.Session).Usage,
}

var callerID = regexp.MustCompile(`^mcpc-[0-9a-f]{16}$`)

// Return nil only for operations not yet routed to this adapter or a parent
// without caller markers. A dispatched request always returns a final result.
func stationTool(ctx context.Context, b *pipeBridge, server *stationapi.Server, h http.Header, name string, raw json.RawMessage) *mcp.CallToolResult {
	caller := h.Get("X-DeckLab-MCP-Caller")
	if !callerID.MatchString(caller) {
		return nil
	}
	actor := "decklab-mcp"
	if h.Get("X-DeckLab-MCP-Owner") == "1" {
		actor = "web"
	}
	session := server.Session(h.Get("Authorization"), actor, caller)
	var data stationapi.Object
	var err error
	if read := boardQueries[name]; read != nil {
		args, e := stationapi.Decode(raw)
		if e != nil {
			return toolError("Invalid tool arguments")
		}
		a, e := stationAttachment(ctx, b, server, h, args)
		if e == nil {
			e = a.Current(args)
		}
		if e != nil {
			return toolError(e.Error())
		}
		result, e := read(session, ctx, a, args)
		if e != nil {
			return toolError(e.Error())
		}
		return stationResult(a.WithSelection(result))
	}
	if b == nil && stationapi.TitanXTool(name) {
		args, e := stationapi.Decode(raw)
		if e != nil {
			return toolError("Invalid tool arguments")
		}
		result, err := session.TitanX(ctx, name, args)
		if err != nil {
			return toolError(err.Error())
		}
		return stationResult(result)
	}
	if b == nil && stationapi.AgentTool(name) {
		return agentResult(ctx, session, name, raw)
	}
	if b == nil && stationapi.VisualTool(name) {
		return visualResult(ctx, session, name, raw)
	}
	if b == nil && stationapi.DesktopTool(name) {
		return desktopResult(ctx, session, name, raw)
	}
	if b == nil && stationapi.FlashTool(name) {
		args, e := stationapi.Decode(raw)
		if e != nil {
			return toolError("Invalid tool arguments")
		}
		result, e := session.Flash(ctx, name, args)
		if e != nil {
			return toolError(e.Error())
		}
		return stationResult(result)
	}
	if b == nil && (stationapi.IsAction(name) || stationapi.CaseTool(name)) {
		args, e := stationapi.Decode(raw)
		if e != nil {
			return toolError("Invalid tool arguments")
		}
		a, e := stationAttachment(ctx, b, server, h, args)
		if e != nil {
			return toolError(e.Error())
		}
		run := session.Action
		if stationapi.CaseTool(name) {
			run = session.Case
		}
		result, e := run(ctx, a, name, args)
		if e != nil {
			return toolError(e.Error())
		}
		if name == "get_artifact" && result["download_path"] != nil {
			if path, ok := result["download_path"].(string); ok {
				result["download_url"] = h.Get("X-DeckLab-MCP-Origin") + path
			}
		}
		return stationResult(a.WithSelection(result))
	}
	switch name {
	case "compare_boots":
		args, e := stationapi.Decode(raw)
		if e != nil {
			return toolError("Invalid tool arguments")
		}
		directoryRaw, e := stationRead(ctx, b, server, h, "/api/devices")
		if e != nil {
			return toolError(e.Error())
		}
		directory, e := stationapi.Decode(directoryRaw)
		if e != nil {
			return toolError(e.Error())
		}
		baseline, _ := args["baseline_device"].(string)
		target, _ := args["target_device"].(string)
		if baseline == "" || target == "" {
			return toolError("Boot comparison requires identified boards")
		}
		left, e := stationapi.Select(directory, baseline)
		if e != nil {
			return toolError(e.Error())
		}
		right, e := stationapi.Select(directory, target)
		if e != nil {
			return toolError(e.Error())
		}
		if left.Serial == "" || right.Serial == "" {
			return toolError("Boot comparison requires identified boards")
		}
		data, err = session.Get(ctx, stationapi.Attachment{}, "/api/boot-compare", stationapi.Object{
			"left_key": left.Key, "left_serial": left.Serial, "left_id": args["baseline_boot"],
			"right_key": right.Key, "right_serial": right.Serial, "right_id": args["target_boot"],
		})
		if err == nil {
			if left.Alias != nil && right.Alias != nil && args["baseline_device"] != args["target_device"] {
				if _, ok := data["resolved_devices"]; !ok {
					data["resolved_devices"] = []stationapi.Object{left.Alias, right.Alias}
				}
			} else {
				left.WithSelection(data)
				right.WithSelection(data)
			}
		}
	case "get_usb_diagnostics":
		if actor != "web" {
			return toolError("forbidden: Owner credential required")
		}
		args, e := stationapi.Decode(raw)
		if e != nil {
			return toolError("Invalid tool arguments")
		}
		path := "/api/usb-topology"
		if args["view"] == "throughput" {
			path = "/api/usb-throughput"
		}
		data, err = session.Get(ctx, stationapi.Attachment{}, path, nil)
	case "get_task", "list_tasks":
		args, e := stationapi.Decode(raw)
		if e != nil {
			return toolError("Invalid tool arguments")
		}
		a, e := stationAttachment(ctx, b, server, h, args)
		if e != nil {
			return toolError(e.Error())
		}
		if name == "get_task" {
			data, err = session.GetTask(ctx, a, args)
		} else {
			data, err = session.ListTasks(ctx, a, args)
		}
	case "identify_board_at_control_slot", "identify_boards_at_control_slots":
		if b != nil {
			return nil
		}
		args, e := stationapi.Decode(raw)
		if e != nil {
			return toolError("Invalid tool arguments")
		}
		data, err = session.IdentifySlots(ctx, args, name == "identify_boards_at_control_slots")
	case "list_control_slots", "scan_home_assistant_slots":
		args, e := stationapi.Decode(raw)
		if e != nil {
			return toolError("Invalid tool arguments")
		}
		if name == "list_control_slots" {
			serial, _ := args["serial"].(string)
			data, err = session.ListWiring(ctx, serial)
		} else {
			data, err = session.ReadWiring(ctx, args)
		}
	case "enter_bound_board_download", "verify_control_slot":
		var d stationapi.Download
		if json.Unmarshal(raw, &d) != nil {
			return toolError("Invalid tool arguments")
		}
		data, err = session.DownloadBoard(ctx, d, name == "verify_control_slot")
	default:
		return nil
	}
	if err != nil {
		return toolError(err.Error())
	}
	return stationResult(data)
}

func stationResult(v any) *mcp.CallToolResult {
	raw, err := json.Marshal(v)
	if err != nil {
		return toolError("Invalid station result")
	}
	// The bridge limit applies to both renditions together, including quotes
	// escaped in the text view, as it does for all legacy tool responses.
	text := string(raw)
	quoted, _ := json.Marshal(text)
	if len(quoted)+len(raw)+64 > maxBridgeResult {
		return toolError("DeckLab control tool result exceeded the service limit")
	}
	return &mcp.CallToolResult{
		StructuredContent: json.RawMessage(raw),
		Content:           []mcp.Content{&mcp.TextContent{Text: text}},
	}
}
