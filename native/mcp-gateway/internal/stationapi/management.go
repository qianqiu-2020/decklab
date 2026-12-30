package stationapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
)

// Project explicitly. The Web access document includes local information
// (listeners, update receipts) that an agent does not need.
func workbench(doc Object) Object {
	actions := Object{}
	for name, field := range map[string]string{
		"station_settings": "settings_enabled", "agent_grant_management": "agent_share_enabled",
		"case_library_admin": "case_library_admin",
		"usb_topology":       "usb_topology_enabled", "desktop_sidebar_preview": "desktop_preview_enabled", "board_recovery": "board_recovery_authorized",
	} {
		if has(doc, field) {
			actions[name] = doc[field] == true
		}
	}
	if has(doc, "open_access") || has(doc, "share_enabled") {
		actions["web_sharing"] = doc["open_access"] == true || doc["share_enabled"] == true
	}
	return Object{"version": doc["version"], "package_version": textOr(doc, "package_version", str(doc, "version")), "grant_scope": doc["grant_scope"], "grant_role": doc["grant_role"], "grant_expires": doc["grant_expires"], "fleet_allocation_id": doc["fleet_allocation_id"], "workbench_actions": actions}
}

func pick(m Object, keys ...string) Object {
	out := Object{}
	for _, k := range keys {
		if v, ok := m[k]; ok {
			out[k] = v
		}
	}
	return out
}

func managementTool(name string) bool {
	if boardPluginTool(name) {
		return true
	}
	switch name {
	case "save_home_assistant_slots", "bind_serial_control_slot", "replace_serial_controller", "unbind_serial_control_slot", "number_serial_controller",
		"get_workbench_access", "get_device_preferences", "change_device_preferences", "get_probe_settings", "set_probe_settings",
		"list_agent_grants", "create_agent_grant", "revoke_agent_grant", "create_web_share_link", "set_log_alias", "confirm_task_recovery":
		return true
	}
	return settingsTool(name) || fleetTool(name) || updateTool(name)
}

func (s *Session) manage(ctx context.Context, a Attachment, name string, args Object) (Object, error) {
	if boardPluginTool(name) {
		return s.boardPlugins(ctx, name, args)
	}
	var none Attachment
	switch name {
	case "get_workbench_access":
		d, e := s.Get(ctx, none, "/api/access", nil)
		if e != nil {
			return nil, e
		}
		return workbench(d), nil
	case "set_log_alias":
		if a.Serial == "" {
			return nil, errors.New("Log aliases require an identified board")
		}
		return s.Post(ctx, a, "/api/log-alias", pick(args, "kind", "name", "alias"))
	case "confirm_task_recovery":
		return s.confirmTask(ctx, args)
	case "get_probe_settings", "set_probe_settings":
		if a.Key == "" || a.Connection == "" || args["connection_id"] != a.Connection {
			return nil, errors.New(staleConnection)
		}
		if name == "get_probe_settings" {
			return s.Get(ctx, a, "/api/probe-settings", nil)
		}
		return s.Post(ctx, a, "/api/probe-settings", Object{"mode": args["mode"], "command": str(args, "command")})
	}
	if s.actor != "web" {
		return nil, errors.New("forbidden: Station owner access required")
	}
	if fleetTool(name) {
		return s.fleet(ctx, name, args)
	}
	if updateTool(name) {
		return s.update(ctx, name, args)
	}
	if settingsTool(name) {
		return s.settings(ctx, name, args)
	}
	switch name {
	case "bind_serial_control_slot", "replace_serial_controller", "unbind_serial_control_slot", "number_serial_controller", "save_home_assistant_slots":
		var d Object
		switch name {
		case "save_home_assistant_slots":
			d = pick(args, "scan", "changes")
			d["action"] = "save"
		case "bind_serial_control_slot":
			d = pick(args, "serial", "controller_key", "slot", "allow_agent")
			d["connection_id"] = args["controller_connection_id"]
			d["action"] = "save-serial"
		case "replace_serial_controller":
			if len(args) != 4 || str(args, "controller_key") == "" || str(args, "controller_connection_id") == "" || len(obj(args, "replacement_slots")) < 2 {
				return nil, errors.New("Confirm the original slot assignments from list_control_slots")
			}
			d = pick(args, "controller_key", "replacement_slots")
			d["connection_id"] = args["controller_connection_id"]
			d["action"] = "replace-serial"
		case "unbind_serial_control_slot":
			d = pick(args, "serial")
			d["action"] = "remove-serial"
		case "number_serial_controller":
			d = pick(args, "controller_key", "number")
			d["connection_id"] = args["controller_connection_id"]
			d["action"] = "number-serial"
		}
		if str(args, "revision") == "" {
			return nil, errors.New("Read the current wiring revision before editing")
		}
		d["revision"] = args["revision"]
		return s.Post(ctx, none, "/api/control-slots", d)
	case "get_device_preferences":
		return s.Get(ctx, none, "/api/device-preferences", nil)
	case "change_device_preferences":
		return s.Post(ctx, none, "/api/device-preferences", pick(args, "action", "configuration", "revision"))
	case "list_agent_grants":
		return s.Get(ctx, none, "/api/agent-grants", nil)
	case "create_agent_grant":
		scope, conn := str(args, "scope"), str(args, "connection_id")
		d := Object{"scope": scope}
		switch {
		case scope == "all" && a.Key == "" && str(args, "device") == "" && conn == "":
		case scope == "device" && a.Serial != "" && conn == "":
			d["serial"] = a.Serial
		case scope == "connection" && a.Key != "" && conn != "":
			if a.Connection != conn {
				return nil, errors.New(staleConnection)
			}
			d["key"], d["connection_id"] = a.Key, conn
		default:
			return nil, errors.New("Provide an identified device for device scope, a device and its connection ID for connection scope, or neither for all")
		}
		return s.Post(ctx, none, "/api/agent-share", d)
	case "revoke_agent_grant":
		return s.Post(ctx, none, "/api/agent-revoke", Object{"id": args["grant_id"]})
	case "create_web_share_link":
		access, e := s.Get(ctx, none, "/api/access", nil)
		if e != nil {
			return nil, e
		}
		link := Object{"path": "/"}
		if access["open_access"] != true {
			link, e = s.Post(ctx, none, "/api/share-link", nil)
			if e != nil {
				return nil, e
			}
		}
		if a.Key != "" {
			key := a.Serial
			if key == "" {
				key = a.Key
			}
			link["path"] = str(link, "path") + "#device=" + strings.ReplaceAll(url.QueryEscape(key), "+", "%20")
		}
		return link, nil
	}
	return nil, errors.New("Unsupported station management operation")
}

func (s *Session) rename(ctx context.Context, a Attachment, args Object) (Object, error) {
	if a.Connection == "" || args["connection_id"] != a.Connection {
		return nil, errors.New(staleConnection)
	}
	return s.Post(ctx, a, "/api/label", Object{"label": args["label"], "serial": a.Serial})
}
func (s *Session) replace(ctx context.Context, a Attachment, args Object) (Object, error) {
	if a.Key == "" || a.Connection == "" || args["confirmed"] != true || args["connection_id"] != a.Connection {
		return nil, errors.New("Confirm the original physical device and its current connection_id before changing its binding")
	}
	body := Object{"serial": a.Serial}
	port := a.Row["management_mode"] == "port"
	if mode, change := args["management_mode"]; change || port {
		path := str(a.Row, "by_path")
		if path == "" || change && (mode != "board" && mode != "port" || (mode == "port") == port) {
			return nil, errors.New("Review the current port and select a different management_mode (board or port)")
		}
		body["by_path"] = path
		if change {
			body["management_mode"] = mode
		}
	} else if a.Serial == "" {
		return nil, errors.New("Select an identified board for replacement or choose management_mode=port")
	}
	return s.Post(ctx, a, "/api/switch-mode", body)
}

func revisionValue(v any) float64 {
	n, _ := v.(json.Number)
	f, e := n.Float64()
	if e != nil || !(f > 0 && f <= 1<<53) {
		return 0
	}
	return f
}

// A delayed reply must never turn recovery into a second confirmation.
// Read back only the task that was reviewed, and match its original state.
func (s *Session) confirmTask(ctx context.Context, args Object) (Object, error) {
	id, raw, updated := str(args, "task_id"), str(args, "reason"), revisionValue(args["expected_updated"])
	reason := strings.TrimSpace(raw)
	if !receiptID.MatchString(id) || updated == 0 || args["process_stopped_confirmed"] != true || reason == "" || len(raw) > 2048 || strings.IndexFunc(raw, func(r rune) bool { return r < 32 }) >= 0 {
		return nil, errors.New("Recovery requires the reviewed task, revision, stopped confirmation and operator's reason")
	}
	unlock, e := s.server.writes.try(s.operationKey("task-recovery:" + id))
	if e != nil {
		return nil, e
	}
	defer unlock()
	read := func() (Object, error) {
		doc, e := s.Get(ctx, Attachment{}, "/api/task", Object{"id": id})
		if e != nil {
			return nil, e
		}
		task := obj(doc, "task")
		if task["id"] != id {
			return nil, errors.New("Task lookup did not return the reviewed task")
		}
		return task, nil
	}
	confirmed := func(task Object) bool {
		result := obj(task, "result")
		proof := obj(result, "recovery_confirmation")
		return task["id"] == id && result["cleanup_confirmed"] == false && proof["confirmed_stopped"] == true && proof["actor"] == "web" && revisionValue(proof["previous_updated"]) == updated && proof["reason"] == reason
	}
	original, e := read()
	if e != nil {
		return nil, e
	}
	if confirmed(original) {
		return Object{"ok": true, "task": original}, nil
	}
	if revisionValue(original["updated"]) != updated {
		return nil, failure("stale", "Operation changed; read the original task again")
	}
	if obj(original, "result")["cleanup_confirmed"] != false {
		return nil, errors.New("The reviewed task has no pending operation cleanup")
	}
	switch str(original, "state") {
	case "failed", "cancelled", "interrupted", "completed":
	default:
		return nil, errors.New("The reviewed task is still active")
	}
	matches := func(t Object) bool {
		return confirmed(t) && str(t, "kind") == str(original, "kind") && str(t, "state") == str(original, "state") && str(t, "outcome") == str(original, "outcome")
	}
	doc, _, f := s.command(ctx, "/api/task-recovery", Object{"id": id, "expected_updated": args["expected_updated"], "process_stopped_confirmed": true, "reason": reason})
	if f != nil && f.Rejected {
		return nil, f
	}
	if f == nil && matches(obj(doc, "task")) {
		return doc, nil
	}
	if task, e := read(); e == nil && matches(task) {
		return Object{"ok": true, "task": task}, nil
	}
	return nil, failure("task-recovery-unconfirmed", "Recovery of task "+id+" could not be confirmed. Read the original task before acting.")
}
