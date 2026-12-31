package main

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"reflect"
	"regexp"
	"strings"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationapi"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A station reader returns one authorized API response. It never sees any
// presentation options.
func stationQuery(ctx context.Context, server *stationapi.Server, h http.Header, name string, args json.RawMessage) *mcp.CallToolResult {
	route := "/api/capabilities"
	if name == "list_devices" {
		route = "/api/devices"
	}
	result, err := stationRead(ctx, server, h, route)
	if err != nil {
		return toolFailure(err)
	}
	if name == "list_devices" {
		// Omission should not replay recent console output, settings and
		// diagnostics for every board. Explicit compact=false keeps the
		// original full listing, also when restricted to a single device.
		opts := stationapi.DirectoryOptions{Compact: true}
		if json.Unmarshal(args, &opts) != nil {
			return toolError("Invalid tool arguments")
		}
		result, err = stationapi.Directory(result, opts)
		if err != nil {
			return toolFailure(err)
		}
	}
	return stationResult(result)
}

func stationRead(ctx context.Context, server *stationapi.Server, h http.Header, route string) (stationapi.Object, error) {
	if server == nil {
		return nil, errors.New("station unavailable")
	}
	session := server.Session(h.Get("Authorization"), "web", h.Get("X-DeckLab-MCP-Caller"))
	return session.Get(ctx, stationapi.Attachment{}, route, nil)
}

func stationAttachment(ctx context.Context, server *stationapi.Server, h http.Header, args stationapi.Object) (stationapi.Attachment, error) {
	selector, _ := args["device"].(string)
	if selector == "" {
		return stationapi.Attachment{}, nil
	}
	directory, err := stationRead(ctx, server, h, "/api/devices")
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

func stationSession(server *stationapi.Server, h http.Header, name string) (*stationapi.Session, *mcp.CallToolResult) {
	caller := h.Get("X-DeckLab-MCP-Caller")
	actor := "decklab-mcp"
	if h.Get("X-DeckLab-MCP-Owner") == "1" {
		actor = "web"
	} else if h.Get("X-DeckLab-MCP-Grant-Scope") == stationaccess.CaseMCP {
		if !stationaccess.CaseTool(name) {
			return nil, toolError("Case definition grant required for this operation")
		}
		actor = stationaccess.CaseMCP
	} else if h.Get("X-DeckLab-MCP-Grant-Scope") == stationaccess.CaseDebugMCP {
		if !stationaccess.CaseDebugTool(name) {
			return nil, toolError("Tool unavailable for a case debugger")
		}
		actor = stationaccess.CaseDebugMCP
	}
	session := server.Session(h.Get("Authorization"), actor, caller)
	scope := h.Get("X-DeckLab-MCP-Grant-Scope")
	session.CaseMaintainer = scope == "all:maintainer" || scope == "device:maintainer"
	return session, nil
}

// Return nil only for operations not yet routed to this adapter or a parent
// without caller markers. A dispatched request always returns a final result.
func stationTool(ctx context.Context, server *stationapi.Server, h http.Header, name string, raw json.RawMessage) *mcp.CallToolResult {
	caller := h.Get("X-DeckLab-MCP-Caller")
	if !callerID.MatchString(caller) {
		return nil
	}
	session, denied := stationSession(server, h, name)
	if denied != nil {
		return denied
	}
	var data stationapi.Object
	var err error
	if read := boardQueries[name]; read != nil {
		args, e := stationapi.Decode(raw)
		if e != nil {
			return toolError("Invalid tool arguments")
		}
		a, e := stationAttachment(ctx, server, h, args)
		if e == nil {
			e = a.Current(args)
		}
		if e != nil {
			return toolFailure(e)
		}
		status, e := a.ObservationStatus(args)
		if e != nil {
			return toolFailure(e)
		}
		result, e := read(session, ctx, a, args)
		if e != nil {
			return toolFailure(e)
		}
		if status != nil {
			result["device_status"] = status
		}
		return stationResult(a.WithSelection(result))
	}
	if stationapi.ChannelTool(name) {
		args, e := stationapi.Decode(raw)
		if e != nil {
			return toolError("Invalid channel arguments")
		}
		result, e := session.Channel(ctx, name, args)
		if e != nil {
			return toolFailure(e)
		}
		return stationResult(result)
	}
	if stationapi.TitanXTool(name) {
		args, e := stationapi.Decode(raw)
		if e != nil {
			return toolError("Invalid tool arguments")
		}
		result, err := session.TitanX(ctx, name, args)
		if err != nil {
			return toolFailure(err)
		}
		return stationResult(result)
	}
	if stationapi.AgentTool(name) {
		return agentResult(ctx, session, name, raw)
	}
	if stationapi.VisualTool(name) {
		return visualResult(ctx, session, name, raw)
	}
	if stationapi.DesktopTool(name) {
		return desktopResult(ctx, session, name, raw)
	}
	if stationapi.FlashTool(name) {
		args, e := stationapi.Decode(raw)
		if e != nil {
			return toolError("Invalid tool arguments")
		}
		result, e := session.Flash(ctx, name, args)
		if e != nil {
			return toolFailure(e)
		}
		return stationResult(result)
	}
	if stationapi.IsAction(name) || stationapi.CaseTool(name) {
		args, e := stationapi.Decode(raw)
		if e != nil {
			return toolError("Invalid tool arguments")
		}
		if _, batch := args["targets"]; batch {
			rows, err := session.Batch(ctx, name, args)
			if err != nil {
				return toolFailure(err)
			}
			results := make([]stationapi.Object, len(rows))
			n, pending := 0, 0
			for i, row := range rows {
				if row.Err != nil {
					fields, _ := failureDetails(row.Err)
					maps.Copy(row.Data, fields)
				}
				if row.Data["ok"] == true {
					n++
				}
				if row.Data["pending"] == true {
					pending++
				}
				results[i] = row.Data
			}
			// A partially issued batch must never look like a retryable RPC failure.
			batch := stationapi.Object{
				"ok": n == len(rows), "total": len(rows), "ok_count": n, "failed_count": len(rows) - n,
				"pending_count": pending, "results": results, "hint": "ok includes accepted tasks still pending. Follow each pending task with get_task using its original ID. Do not repeat uncertain writes.",
			}
			if name == "run_test_plan" && args["action"] != "start" {
				batch["hint"] = "Preview only. Check steps and each board's writes_disk. Use each successful board's own review and a unique request_id to start."
				sharePlanSteps(batch, results)
			}
			return stationResult(batch)
		}
		a, e := stationAttachment(ctx, server, h, args)
		if e != nil {
			return toolFailure(e)
		}
		run := session.Action
		if stationapi.CaseTool(name) {
			run = session.Case
		}
		result, e := run(ctx, a, name, args)
		if e != nil {
			return toolFailure(e)
		}
		if name == "get_artifact" && result["download_path"] != nil {
			if path, ok := result["download_path"].(string); ok {
				result["download_url"] = h.Get("X-DeckLab-MCP-Origin") + path
			}
		}
		if name == "prepare_direct_upload" || name == "prepare_direct_download" {
			if origin := h.Get("X-DeckLab-MCP-Origin"); strings.HasPrefix(origin, "https://") {
				result["station_origin"] = origin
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
		directory, e := stationRead(ctx, server, h, "/api/devices")
		if e != nil {
			return toolFailure(e)
		}
		baseline, _ := args["baseline_device"].(string)
		target, _ := args["target_device"].(string)
		if baseline == "" || target == "" {
			return toolError("Boot comparison requires identified boards")
		}
		left, e := stationapi.Select(directory, baseline)
		if e != nil {
			return toolFailure(e)
		}
		right, e := stationapi.Select(directory, target)
		if e != nil {
			return toolFailure(e)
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
		if h.Get("X-DeckLab-MCP-Owner") != "1" {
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
		a, e := stationAttachment(ctx, server, h, args)
		if e != nil {
			return toolFailure(e)
		}
		if name == "get_task" {
			data, err = session.GetTask(ctx, a, args)
		} else {
			status, e := a.ObservationStatus(args)
			if e != nil {
				return toolFailure(e)
			}
			data, err = session.ListTasks(ctx, a, args)
			if err == nil && status != nil {
				data["device_status"] = status
			}
		}
	case "control_serial_slot", "identify_board_at_control_slot", "identify_boards_at_control_slots":
		args, e := stationapi.Decode(raw)
		if e != nil {
			return toolError("Invalid tool arguments")
		}
		if name == "control_serial_slot" {
			data, err = session.ControlSerialSlot(ctx, args)
		} else {
			data, err = session.IdentifySlots(ctx, args, name == "identify_boards_at_control_slots")
		}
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
		return toolFailure(err)
	}
	return stationResult(data)
}

func stationResult(v any) *mcp.CallToolResult {
	raw, err := json.Marshal(v)
	if err != nil {
		return toolError("Invalid station result")
	}
	// Bound the combined structured and quoted text views on the wire.
	const maxToolResult = 8 << 20
	text := string(raw)
	quoted, _ := json.Marshal(text)
	if len(quoted)+len(raw)+64 > maxToolResult {
		return toolError("DeckLab control tool result exceeded the service limit")
	}
	return &mcp.CallToolResult{
		StructuredContent: json.RawMessage(raw),
		Content:           []mcp.Content{&mcp.TextContent{Text: text}},
	}
}

// Reduce repeated MCP context only when every target has the same preview.
// An error, a different project or even one different version keeps the
// per-board details intact. Reviews never move off their original rows.
func sharePlanSteps(batch stationapi.Object, rows []stationapi.Object) {
	if len(rows) < 2 || batch["ok"] != true || rows[0]["steps"] == nil {
		return
	}
	steps := rows[0]["steps"]
	for _, row := range rows[1:] {
		if !reflect.DeepEqual(steps, row["steps"]) {
			return
		}
	}
	batch["steps"] = steps
	for _, row := range rows {
		delete(row, "steps")
	}
}
