package stationapi

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/serialdriver"
	"decklab/mcp-gateway/internal/stationshell"
)

// The embedded service owns the whole write path for an attachment. A bridge
// using a separate lease cache must delegate the entire operation to its owner.
type action func(*Session, context.Context, Attachment, Object) (Object, error)

var actions = map[string]action{
	"confirm_device_archive_association": (*Session).confirmArchive,
	"reconnect_serial":                   (*Session).reconnectSerial,
	"rename_device":                      (*Session).rename,
	"prepare_device_replacement":         (*Session).replace,
	"start_task":                         (*Session).start,
	"execute_adb_command":                (*Session).adbCommand,
	"execute_session_command":            (*Session).sessionCommand,
	"execute_command":                    (*Session).sshCommand,
	"execute_terminal_command":           (*Session).sharedCommand,
	"send_input":                         (*Session).sendInput,
	"resize_terminal":                    (*Session).resize,
	"close_ssh":                          (*Session).closeSession,
	"close_adb":                          (*Session).closeADB,
	"close_terminal_sessions":            (*Session).closeMany,
	"manage_terminal_input":              (*Session).handoff,
}

func leaseAction(name string) bool {
	switch name {
	case "claim_board", "renew_board", "release_board", "recover_board_lease":
		return true
	}
	return false
}
func IsAction(name string) bool {
	return managementTool(name) || fileTools[name] != nil || actions[name] != nil || name == "cancel_task" || leaseAction(name)
}

func (s *Session) Action(ctx context.Context, a Attachment, name string, args Object) (Object, error) {
	if managementTool(name) {
		return s.manage(ctx, a, name, args)
	}
	if file := fileTools[name]; file != nil {
		return file(s, ctx, a, args)
	}
	if leaseAction(name) {
		return s.Lease(ctx, a, name, args)
	}
	if name == "cancel_task" {
		// Cancellation must remain reachable while a command is running.
		if !receiptID.MatchString(str(args, "task_id")) {
			return nil, errors.New("Use the original task ID for cancellation")
		}
		current, err := s.authorized(a, args, false)
		if err != nil {
			return nil, err
		}
		return current.Post(ctx, a, "/api/task-cancel", Object{"id": args["task_id"]})
	}
	fn := actions[name]
	if fn == nil {
		return nil, errors.New("unsupported device action")
	}
	var channel, terminal string
	switch name {
	case "execute_adb_command":
		channel = "adb"
	case "execute_session_command":
		channel = str(args, "channel")
	case "execute_terminal_command", "send_input", "resize_terminal", "close_ssh", "close_adb", "manage_terminal_input":
		if sid := textOr(args, "sid", "serial"); terminalID.MatchString(sid) {
			terminal = sid
		}
	case "start_task":
		if args["kind"] == "ssh-connect" && args["new_session"] == true || args["kind"] == "adb-connect" && str(args, "recover_from") == "" {
			terminal = openTerminalStream
		}
	}
	// Returning the observed keyboard does not write to the board. Recovery
	// itself needs the keyboard to be free, even if the lease proof expired.
	returnInput := name == "manage_terminal_input" && terminal == "serial" && args["action"] == "release"
	writer, done, e := s.write(a, args, channel, terminal, !returnInput)
	if e != nil {
		return nil, e
	}
	defer done()
	return fn(writer, ctx, a, args)
}

func (s *Session) adbCommand(ctx context.Context, a Attachment, args Object) (Object, error) {
	timeout, e := integer(args, "timeout", 60, 1, 3600)
	if e != nil {
		return nil, e
	}
	return s.Submit(ctx, a, "adb-command", str(args, "request_id"), Object{"command": args["command"], "timeout": timeout})
}

func (s *Session) sessionCommand(ctx context.Context, a Attachment, args Object) (Object, error) {
	channel := str(args, "channel")
	if channel != "ssh" && channel != "adb" && channel != "serial" {
		return nil, errors.New("Select serial, adb or ssh for the current command")
	}
	if a.Serial == "" || a.Connection == "" || str(args, "connection_id") != a.Connection {
		return nil, errors.New(staleConnection)
	}
	timeout, err := integer(args, "timeout", 60, 1, 3600)
	if err != nil {
		return nil, err
	}
	// A center allocation supplies its proof in the authenticated Web
	// adapter. In both modes the collector requires and validates it.
	return s.Submit(ctx, a, channel+"-command", str(args, "request_id"), Object{
		"command": args["command"], "timeout": timeout, "command_session": true,
	})
}

func (s *Session) sshCommand(ctx context.Context, a Attachment, args Object) (Object, error) {
	timeout := 60.0
	if has(args, "timeout") {
		value, _ := args["timeout"].(json.Number)
		var e error
		timeout, e = value.Float64()
		if e != nil || !(timeout > 0 && timeout <= 3600) {
			return nil, errors.New("timeout must be greater than 0 and at most 3600 seconds")
		}
	}
	return s.Execute(ctx, a, str(args, "command"), time.Duration(timeout*float64(time.Second)), nil)
}

var revisionHash = regexp.MustCompile("^[0-9a-f]{64}$")

// ValidateDriverTask is shared by CLI parsing and MCP admission. Unlike the
// standard controls, a custom action only has meaning in one reviewed profile.
func ValidateDriverTask(action, revision, connection, request string) error {
	if !serialdriver.ValidCustomActionID(action) || !revisionHash.MatchString(revision) ||
		connection == "" || !requestID.MatchString(request) {
		return errors.New("hardware-driver requires a custom driver_action and wiring_revision from hardware_actions.serial_drivers, the current connection_id and a stable request_id")
	}
	return nil
}

func validLogin(user, password string) bool {
	return len(user) > 0 && utf8.RuneCountInString(user) <= 128 && !strings.HasPrefix(user, "-") && !strings.Contains(user, "@") &&
		strings.IndexFunc(user, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsPrint(r) }) < 0 &&
		utf8.RuneCountInString(password) <= 4096 && !strings.ContainsAny(password, "\x00\r\n")
}

func (s *Session) start(ctx context.Context, a Attachment, args Object) (Object, error) {
	kind, request, conn := str(args, "kind"), str(args, "request_id"), str(args, "connection_id")
	power := false
	if has(args, "driver_action") && kind != "hardware-driver" {
		return nil, errors.New("driver_action requires hardware-driver")
	}
	switch kind {
	case "hardware-power-on", "hardware-power-off", "hardware-reset", "hardware-enter-download", "hardware-wake", "hardware-driver":
		power = true
	case "identify", "adb-connect", "ssh-connect", "ssh-enable":
	default:
		return nil, errors.New("Unsupported task kind")
	}
	data, e := s.controller(args)
	if e != nil {
		return nil, e
	}
	if kind == "hardware-driver" {
		if e := ValidateDriverTask(str(args, "driver_action"), str(args, "wiring_revision"), conn, request); e != nil {
			return nil, e
		}
		if a.Serial == "" || conn != a.Connection {
			return nil, errors.New("hardware-driver requires an identified board and its current connection")
		}
		for key, value := range args {
			switch key {
			case "device", "kind", "driver_action", "wiring_revision", "connection_id", "request_id", "execution_lease":
				continue
			case "new_session", "resolve_flash_target", "control_id", "recover_from", "ssh_user", "ssh_password":
				if absent(value) {
					continue // Some clients materialize the schema defaults.
				}
			}
			return nil, errors.New("hardware-driver accepts only a listed action and its reviewed board binding")
		}
		data["driver_action"] = args["driver_action"]
	}
	if value, supplied := args["login_os"]; supplied {
		os, ok := value.(string)
		if !ok || !stationshell.LoginOS(os) || kind != "identify" || conn == "" || request == "" {
			return nil, errors.New("login_os requires identify, the current serial connection and a request ID")
		}
		data["login_os"] = os
	}
	if opt, present := args["new_session"]; present {
		fresh, ok := opt.(bool)
		if !ok || fresh && (kind != "ssh-connect" || a.Serial == "" || conn == "" || request == "") {
			return nil, errors.New("new_session requires ssh-connect, an identified board, the current connection and a request ID")
		}
		if fresh {
			data["new_session"] = true
		}
	}
	login := args["ssh_user"] != nil || args["ssh_password"] != nil
	if login {
		if s.actor != "web" {
			return nil, errors.New("forbidden: Only the station owner can supply SSH credentials")
		}
		pw, ok := args["ssh_password"].(string)
		if kind != "ssh-connect" || conn == "" || request == "" || !ok || !validLogin(str(args, "ssh_user"), pw) {
			return nil, errors.New("SSH credentials require a valid login, the current connection and a request ID")
		}
		data["ssh_user"], data["ssh_password"] = args["ssh_user"], pw
	}
	if original := str(args, "recover_from"); original != "" {
		id := "adb-recovery-" + original
		if kind != "adb-connect" || conn == "" || !receiptID.MatchString(original) || request != "" && request != id {
			return nil, errors.New("ADB recovery requires the original task and connection ID and its recovery request ID")
		}
		data["recover_from"] = original
		request = id
	}
	if args["wiring_revision"] != nil {
		rev, ok := args["wiring_revision"].(string)
		if !power || !ok || rev != "" && !revisionHash.MatchString(rev) {
			return nil, errors.New("Use the reviewed wiring_revision only for hardware tasks")
		}
		data["wiring_revision"] = rev
	}
	if data["client_id"] != nil && (kind != "ssh-connect" && kind != "adb-connect" || conn == "" || request == "") {
		return nil, errors.New("A control_id requires a connection task, its attachment and a request ID")
	}
	if args["resolve_flash_target"] == true {
		if kind != "hardware-enter-download" || request == "" || conn == "" || a.Serial == "" || data["wiring_revision"] == nil {
			return nil, errors.New("Download resolution requires a reviewed board connection, wiring revision and request ID")
		}
		data["resolve_flash_target"] = true
	}
	if request == "" {
		data["kind"] = kind
		return s.Post(ctx, a, "/api/task-start", data)
	}
	result, e := s.Submit(ctx, a, kind, request, data)
	if e != nil {
		return nil, e
	}
	task := obj(result, "task")
	if data["client_id"] != nil && task["client_id"] != data["client_id"] {
		return nil, failure("terminal-controller-mismatch", "Use the original control_id or take over the existing session")
	}
	if power || login || kind == "identify" {
		if task["kind"] != kind || !matchedAttachment(task, a) {
			return nil, unconfirmed(request, str(task, "id"), errReceipt)
		}
	}
	if kind == "hardware-driver" {
		// A newly queued request has no controller receipt yet. Once one
		// exists, never accept a sibling action after a dropped response.
		control := obj(obj(task, "result"), "control")
		if (control != nil || task["state"] == "completed") &&
			(control["provider"] != "serial-driver" || control["driver_action"] != data["driver_action"]) {
			return nil, unconfirmed(request, str(task, "id"), errReceipt)
		}
	}
	return result, nil
}
