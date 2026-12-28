//go:build decklab_registry_slice

package stationaccess

import (
	"encoding/json"
	"strings"
)

// Actions and tasks are checked again after decoding the payload. The path
// check alone is only useful for deciding whether to accept a request body.
func set(names ...string) map[string]bool {
	m := make(map[string]bool, len(names))
	for _, s := range names {
		m[s] = true
	}
	return m
}

var (
	view = set(
		"access", "activity", "board-usage-history", "boot-compare", "boot-log", "boot-search",
		"capabilities", "commands", "desktop/frame", "desktop/preview", "desktop/sessions",
		"desktop/stream", "devices", "hardware", "health", "input-owner", "log", "logs", "operation",
		"port-history", "serial", "session", "session-events", "sessions", "task", "tasks",
	)
	operatorRead = set(
		"artifact", "artifact-download", "desktop/clipboard",
	)
	maintainerRead = set(
		"flash-capabilities", "flash-discover", "flash-events", "image-catalog", "image-library",
	)
	operate = set(
		"artifact-append", "artifact-create", "artifact-delete", "artifact-download-token", "artifact-seal", "artifact-upload-token", "desktop/clipboard",
		"desktop/close", "desktop/input", "desktop/login-stage", "desktop/open", "desktop/quick-open",
		"input-claim", "input-release", "input-renew", "operation-cancel", "send", "session-close",
		"session-release", "session-resize", "session-send", "session-takeover", "task-cancel",
	)
	maintain = set(
		"flash-plan", "flash-recovery", "flash-selection", "flash-stream", "flash-target",
		"image-download", "image-prepare", "image-workspace", "task-recovery",
	)
	operateTasks = set(
		"adb-connect", "file-copy", "file-download", "file-upload", "hardware-enter-download",
		"hardware-power-off", "hardware-power-on", "hardware-reset", "hardware-wake", "hardware-driver", "ssh-connect",
	)
	maintainTasks = set(
		"flash", "flash-inspect", "flash-preview", "identify", "nor-backup", "ram-boot",
	)
	boardMetadataWrites = set(
		"label", "log-alias",
	)
	boardImageWorkspaceActions = set(
		"fork", "list", "read", "replace", "save", "select-table", "stage",
	)
	fastbootSequenceActions = set(
		"sequence-delete", "sequence-list", "sequence-run", "sequence-save",
	)
	boardVisualRead = set(
		"board-visual-test", "visual-case-catalog", "visual-case-replay", "visual-case-run",
		"visual-case-screenshot", "visual-login-account",
	)
	boardVisualWrite = set(
		"board-agent", "board-visual-test", "device-agent/check", "visual-case-run",
	)
	assistantRead = set(
		"device-agent", "device-agent/chats", "device-agent/frame",
	)
	assistantWrite = set(
		"device-agent", "device-agent/step",
	)
)

func truth(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	case float64:
		return x != 0
	case json.Number:
		f, e := x.Float64()
		return e != nil || f != 0
	default:
		return true
	}
}

func (m Member) Allows(method, route string, p map[string]any, agent bool) bool {
	name, ok := strings.CutPrefix(route, "/api/")
	if !ok || rank(m.Role) == 0 || m.Revoked != nil {
		return false
	}
	maint := m.Role == "maintainer"
	op := maint || m.Role == "operator"
	if method == "GET" {
		return view[name] || op && operatorRead[name] || maint && (maintainerRead[name] || assistantRead[name]) ||
			agent && maint && (boardVisualRead[name] || name == "team-test-cases" || name == "board-test-cases") ||
			m.Delegate && name == "agent-grants"
	}
	if method != "POST" {
		return false
	}
	if name == "agent-share" || name == "agent-revoke" {
		return m.Delegate
	}
	if !op {
		return false
	}
	if maint && (assistantWrite[name] || agent && (boardVisualWrite[name] || boardMetadataWrites[name] || name == "team-pc-script" || name == "team-pc-worker")) {
		return true
	}
	switch name {
	case "task-start":
		if p == nil {
			return true
		}
		kind, _ := p["kind"].(string)
		cmd := agent && (kind == "serial-command" || kind == "ssh-command" || kind == "adb-command")
		_, retry := p["retry"]
		boardCase := agent && maint && kind == "board-test" && (p["source"] == nil || p["source"] == "titanx") && !retry
		return (operateTasks[kind] || cmd || maint && maintainTasks[kind] || boardCase) &&
			!truth(p["recover_from"]) && !truth(p["association"]) && !truth(p["init_boot_marker"])
	case "flash-target":
		action, _ := p["action"].(string)
		return maint && (p["action"] == nil || action == "eeprom-read" || fastbootSequenceActions[action])
	case "image-workspace":
		if p == nil {
			return maint
		}
		action, exists := p["action"]
		if !exists {
			action = "list"
		}
		a, _ := action.(string)
		return maint && (a == "stage" || agent && boardImageWorkspaceActions[a])
	case "adb-connect", "ssh-connect", "session-result":
		if agent {
			return true
		}
	}
	return operate[name] || maint && maintain[name]
}

// IdentificationBatch also recognizes a per-slot inspection when an older
// collector returns its private children alongside ordinary board tasks.
func IdentificationBatch(t map[string]any) bool {
	flash, _ := t["flash"].(map[string]any)
	if t["kind"] == "flash-inspect" {
		parent, ok := flash["parent_task_id"].(string)
		request, _ := t["request_id"].(string)
		tail, found := strings.CutPrefix(request, "identify-usb-"+parent+"-slot")
		return ok && found && len(tail) == 1 && tail[0] >= '0' && tail[0] <= '3'
	}
	result, _ := t["result"].(map[string]any)
	_, batch := flash["identify_batch"].(map[string]any)
	return t["kind"] == "hardware-enter-download" && (result["operation"] == "identify-batch" || batch)
}
