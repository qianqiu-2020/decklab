package stationapi

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"regexp"

	"decklab/mcp-gateway/internal/stationlease"
)

var (
	terminalID = regexp.MustCompile(`^(serial|(?:ssh|adb)[0-9a-f]+)$`)
	controlID  = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

func (s *Session) controller(args Object) (Object, error) {
	q := Object{}
	if id := str(args, "control_id"); id != "" {
		if s.actor != "web" {
			return nil, errors.New("forbidden: An explicit MCP control_id requires the station owner")
		}
		if !controlID.MatchString(id) {
			return nil, errors.New("control_id must be a randomly generated 32-character lowercase hex string")
		}
		q["client_id"] = fmt.Sprintf("mcp-%x", sha256.Sum256([]byte(id)))
	}
	return q, nil
}

func (a Attachment) Current(args Object) error {
	if a.Key == "" {
		return errors.New("Use a current device from list_devices")
	}
	if id := str(args, "connection_id"); id != "" && id != a.Connection {
		return errors.New(staleConnection)
	}
	return nil
}

// ObservationStatus is the live directory entry used to resolve this request.
// It describes the connection at selection time, not the archived boot or task.
// Keep a missing owner field distinct from an explicit idle (null) receipt.
func (a Attachment) ObservationStatus(args Object) (Object, error) {
	if args["include_status"] != true {
		return nil, nil
	}
	if err := a.Current(args); err != nil {
		return nil, err
	}
	status := fields(a.Row, []string{"key", "serial", "connection_id", "state", "alive", "busy"})
	copySerialWarning(status, a.Row)
	status["registry_degraded"] = a.registryDegraded
	if has(a.Row, "input_owner") {
		lease, err := publicOwner(a.Row)
		if err != nil {
			return nil, err
		}
		status["input_owner"] = lease["input_owner"]
		if has(lease, "channel_owners") {
			status["channel_owners"] = lease["channel_owners"]
		}
	}
	return status, nil
}

func (s *Session) Sessions(ctx context.Context, a Attachment, _ Object) (Object, error) {
	result, err := s.Get(ctx, a, "/api/sessions", nil)
	if err != nil {
		return nil, err
	}
	if a.Connection != "" {
		owner, err := s.Get(ctx, a, "/api/input-owner", Object{"scope": "serial", "connection_id": a.Connection})
		if err != nil {
			return nil, err
		}
		result["serial_input_owner"] = owner["input_owner"]
	}
	result["connection_id"] = a.Connection
	return result, nil
}

var publicOwnerFields = []string{"id", "scope", "channel", "session_name", "connection_id", "execution_scope", "serial", "actor", "client_id", "generation", "state", "created", "expires", "recovery_required"}

func publicOwner(result Object) (Object, error) {
	if !has(result, "input_owner") || result["input_owner"] != nil && obj(result, "input_owner") == nil {
		return nil, errors.New("lease-unconfirmed: Invalid public ownership receipt; do not replace an unconfirmed owner")
	}
	r := Object{"ok": true, "input_owner": nil}
	if channel := str(result, "channel"); stationlease.ValidChannel(channel) {
		r["channel"] = channel
	}
	if owner := obj(result, "input_owner"); owner != nil {
		r["input_owner"] = fields(owner, publicOwnerFields)
	}
	if owner := obj(result, "board_owner"); owner != nil {
		r["board_owner"] = fields(owner, publicOwnerFields)
	}
	if has(result, "channel_owners") {
		owners := obj(result, "channel_owners")
		if owners == nil {
			return nil, leaseUnknown()
		}
		safe := Object{}
		for channel := range owners {
			rows := list(owners, channel)
			if !stationlease.ValidChannel(channel) || len(rows) == 0 || channel == "serial" && len(rows) > 1 {
				return nil, leaseUnknown()
			}
			filtered := make([]any, 0, len(rows))
			for _, raw := range rows {
				o, _ := raw.(Object)
				if o["scope"] != "channel" || o["channel"] != channel || has(o, "session_name") && !stationlease.ValidSessionName(channel, str(o, "session_name")) {
					return nil, leaseUnknown()
				}
				filtered = append(filtered, fields(o, publicOwnerFields))
			}
			safe[channel] = filtered
		}
		r["channel_owners"] = safe
	}
	return r, nil
}

func (s *Session) InputOwner(ctx context.Context, a Attachment, args Object) (Object, error) {
	channel, err := requestedChannel(args)
	if err != nil {
		return nil, err
	}
	name, err := requestedSession(args, channel)
	if err != nil {
		return nil, err
	}
	var query Object
	key := s.leaseKey(a.Serial, channel)
	key.name = name
	if channel != "" {
		query = Object{"scope": "channel", "channel": channel}
		if name != "" {
			query["session_name"] = name
		}
	}
	if entry, ok := s.server.writes.get(key); ok && (entry.uncertain || entry.expired != nil) {
		if channel == "" {
			query = Object{"scope": "board"}
		}
		query["check_release"] = 1
	}
	result, err := s.Get(ctx, a, "/api/input-owner", query)
	if err != nil {
		return nil, err
	}
	if channel != "" {
		if result["channel"] != channel {
			return nil, failure("unsupported-contract", "Server did not confirm the selected channel")
		}
		if o := obj(result, "input_owner"); o != nil && (o["scope"] != "channel" || o["channel"] != channel || o["serial"] != a.Serial || str(o, "session_name") != name) {
			return nil, leaseUnknown()
		}
	}
	safe, err := publicOwner(result)
	if err == nil && query["check_release"] != nil && result["ok"] == true && safe["input_owner"] == nil {
		if receipt := obj(result, "released_lease"); receipt != nil && s.server.writes.confirmRelease(key, receipt) {
			safe["released_lease"] = fields(receipt, []string{"serial", "id", "generation"})
		}
	}
	return safe, err
}

func (s *Session) Screen(ctx context.Context, a Attachment, args Object) (Object, error) {
	sid := str(args, "sid")
	if !has(args, "sid") {
		sid = "serial"
	}
	if str(args, "connection_id") == "" || !terminalID.MatchString(sid) {
		return nil, errors.New("Use a listed terminal and its current connection_id")
	}
	q, err := s.controller(args)
	if err != nil {
		return nil, err
	}
	q["sid"], q["off"], q["screen"], q["wait"] = sid, 0, 1, 0
	r, err := s.Get(ctx, a, "/api/session", q)
	if err != nil {
		return nil, err
	}
	if r["key"] != a.Key || r["sid"] != sid {
		return nil, errors.New("terminal-output-invalid: Screen belongs to a different terminal")
	}
	out := fields(r, []string{"key", "sid", "off", "alive", "terminal_state", "terminal_writable", "input_owner"})
	copySerialWarning(out, r)
	snap := obj(r, "terminal_snapshot")
	available := obj(r, "terminal_state")["managed"] == true && snap != nil
	out["available"] = available
	if available {
		out["terminal_snapshot"] = fields(snap, []string{"data", "pending", "geometry"})
	}
	return out, nil
}

func (s *Session) Terminal(ctx context.Context, a Attachment, args Object) (Object, error) {
	offset, err := integer(args, "offset", 0, 0, math.MaxInt64)
	if err != nil {
		return nil, err
	}
	limit, err := integer(args, "limit", 16384, 1, 65536)
	if err != nil {
		return nil, err
	}
	wait, err := integer(args, "wait_seconds", 0, 0, 5)
	if err != nil {
		return nil, err
	}
	if wait > 0 && str(args, "connection_id") == "" {
		return nil, errors.New("Use the original connection_id for a terminal wait")
	}
	sid, mode := "serial", "tail"
	if has(args, "sid") {
		sid = str(args, "sid")
	}
	if has(args, "mode") {
		mode = str(args, "mode")
	}
	if !terminalID.MatchString(sid) || mode != "tail" && mode != "page" {
		return nil, errors.New("Use a listed terminal and either tail or page")
	}
	q, err := s.controller(args)
	if err != nil {
		return nil, err
	}
	if wait > 0 {
		q["wait_seconds"] = wait
	}
	if sid == "serial" {
		q["include_owner"] = 1
	}
	return s.readWindow(ctx, a, sid, int64(offset), limit, mode, q)
}

// Translate an older collector's full packet to the same byte window. Offsets
// precede UTF-8 decoding. A split character remains intact in the base64 page.
func (s *Session) readWindow(ctx context.Context, a Attachment, sid string, offset int64, limit int, mode string, q Object) (Object, error) {
	q["wait"], q["window"], q["max_bytes"] = 0, mode, limit
	packet, raw, err := s.Packet(ctx, a, sid, offset, q)
	invalid := errors.New("terminal-output-invalid: Terminal output is invalid or its capture cursor changed")
	if err != nil {
		var f *Failure
		if errors.As(err, &f) {
			return nil, err
		}
		return nil, invalid
	}
	end, _ := number64(packet, "off")
	base := end - int64(len(raw))
	if !has(packet, "head_off") {
		head := end
		start := max(base, offset)
		first := start
		if mode == "tail" {
			first = max(start, head-int64(limit))
		} else {
			end = start + min(head-start, int64(limit))
		}
		raw = raw[first-base : end-base]
		packet["start_off"], packet["off"], packet["head_off"] = first, end, head
		packet["truncated_bytes"], packet["more"] = first-start, end < head
		packet["data_b64"] = base64.StdEncoding.EncodeToString(raw)
	} else {
		head, ok := number64(packet, "head_off")
		start, valid := number64(packet, "start_off")
		if !ok || head < end || !valid || start != base || start < offset || len(raw) > limit {
			return nil, invalid
		}
	}
	packet["data"] = displayText(raw)
	if mode == "tail" {
		delete(packet, "data_b64")
	}
	return packet, nil
}

func (s *Session) CommandSerial(ctx context.Context, a Attachment, args Object) (Object, error) {
	if args["offset"] != nil && str(args, "connection_id") == "" {
		return nil, errors.New("Continue with the connection_id returned by the original serial page")
	}
	id := str(args, "task_id")
	if !receiptID.MatchString(id) {
		return nil, errors.New("Use the original command task ID from get_task")
	}
	limit, err := integer(args, "limit", 16384, 1, 65536)
	if err != nil {
		return nil, err
	}
	result, err := s.Get(ctx, a, "/api/task", Object{"id": id, "serial": a.Serial})
	if err != nil {
		return nil, err
	}
	task := obj(result, "task")
	key := map[string]string{"serial-command": "serial_receipt", "adb-command": "adb_receipt", "ssh-command": "ssh_receipt"}[str(task, "kind")]
	if task["id"] != id || key == "" {
		return nil, errors.New("command-serial-unavailable: Use a serial, ADB or SSH command task")
	}
	window := obj(obj(obj(task, "result"), key), "serial_window")
	start, ok := number64(window, "start_off")
	conn := str(window, "connection_id")
	if !ok || start < 0 || conn == "" {
		return nil, errors.New("command-serial-unavailable: This command receipt has no saved serial cursor")
	}
	match := false
	for _, row := range list(task, "targets") {
		if t, _ := row.(Object); t["connection_id"] == conn && t["serial"] == a.Serial {
			match = true
		}
	}
	if conn != a.Connection || !match {
		return nil, errors.New("stale: The original capture is unavailable. Use read_task_serial_log for its archive.")
	}
	offset := start
	if args["offset"] != nil {
		v, err := integer(args, "offset", 0, int(start), math.MaxInt64)
		if err != nil {
			return nil, err
		}
		offset = int64(v)
	}
	packet, err := s.readWindow(ctx, a, "serial", offset, limit, "page", Object{})
	if err != nil {
		return nil, err
	}
	packet["task_id"], packet["command_start_off"], packet["connection_id"] = id, start, conn
	return packet, nil
}

func (s *Session) Hardware(ctx context.Context, a Attachment, _ Object) (Object, error) {
	r, err := s.Get(ctx, a, "/api/hardware", nil)
	if err == nil && a.Connection != "" {
		r["connection_id"] = a.Connection
	}
	return r, err
}
func (s *Session) VerifyADB(ctx context.Context, a Attachment, args Object) (Object, error) {
	if str(args, "connection_id") == "" {
		return nil, errors.New("Use the current connection_id returned by list_devices")
	}
	if a.Serial == "" {
		return nil, errors.New("ADB wiring verification requires an identified board")
	}
	r, err := s.Get(ctx, a, "/api/hardware", Object{"adb_binding": 1})
	if err != nil {
		return nil, err
	}
	binding := obj(r, "adb_binding")
	if binding["serial"] != a.Serial || binding["connection_id"] != a.Connection || str(binding, "usb_port") == "" {
		return nil, errors.New("stale: ADB wiring receipt does not match the selected board attachment")
	}
	return r, nil
}
func (s *Session) CaptureEvents(ctx context.Context, a Attachment, _ Object) (Object, error) {
	return s.Get(ctx, a, "/api/activity", Object{"capture": 1})
}

func (s *Session) Activity(ctx context.Context, a Attachment, args Object) (Object, error) {
	q := fields(args, []string{"session_kind"})
	if q["session_kind"] == "" {
		delete(q, "session_kind")
	}
	for _, k := range []string{"session_offset", "event_offset"} {
		n, err := integer(args, k, 0, 0, math.MaxInt32)
		if err != nil {
			return nil, err
		}
		q[k] = n
	}
	n, err := integer(args, "limit", 20, 1, 50)
	if err != nil {
		return nil, err
	}
	q["limit"] = n
	return s.Get(ctx, a, "/api/activity", q)
}

func (s *Session) Usage(ctx context.Context, a Attachment, args Object) (Object, error) {
	offset, err := integer(args, "offset", 0, 0, math.MaxInt32)
	if err != nil {
		return nil, err
	}
	limit, err := integer(args, "limit", 120, 1, 500)
	if err != nil {
		return nil, err
	}
	r, err := s.Get(ctx, a, "/api/board-usage-history", Object{"range": textOr(args, "window", "hour"), "end": args["end"]})
	if err != nil {
		return nil, err
	}
	usage := obj(r, "usage")
	if usage == nil {
		return nil, errors.New("Missing board usage history")
	}
	trend := list(usage, "trend")
	samples := make([]any, 0, min(limit, len(trend)))
	for i := len(trend) - offset - 1; i >= 0 && len(samples) < limit; i-- {
		samples = append(samples, trend[i])
	}
	delete(usage, "trend")
	r["samples"], r["total"], r["offset"], r["next_offset"] = samples, len(trend), offset, nil
	if next := offset + len(samples); next < len(trend) {
		r["next_offset"] = next
	}
	return r, nil
}
