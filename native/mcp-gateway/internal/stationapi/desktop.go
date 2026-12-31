package stationapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"
	"time"
)

func DesktopTool(name string) bool {
	switch name {
	case "list_desktop_sessions", "discover_desktop_endpoint", "configure_desktop", "open_desktop", "quick_open_desktop", "get_desktop_login_stage", "capture_desktop", "watch_desktop", "read_desktop_clipboard", "write_desktop_clipboard", "desktop_input", "close_desktop", "disconnect_previous_desktop":
		return true
	}
	return false
}

var desktopControl = regexp.MustCompile("^[0-9a-f]{32}$")

func (s *Session) Desktop(ctx context.Context, name string, args Object) (Object, error) {
	if !DesktopTool(name) {
		return nil, errors.New("unknown desktop tool")
	}
	owner := s.actor == "web"
	control, connection, sid := str(args, "control_id"), str(args, "connection_id"), str(args, "sid")
	if !owner && (control != "" || name == "discover_desktop_endpoint" || name == "configure_desktop" || name == "disconnect_previous_desktop") {
		return nil, errOwner
	}
	d := Object{}
	if control != "" {
		if !desktopControl.MatchString(control) {
			return nil, errors.New("control_id must be a randomly generated 32-character lowercase hex string")
		}
		sum := sha256.Sum256([]byte(control))
		d["client_id"] = "mcp-" + hex.EncodeToString(sum[:])
	} else if owner && s.caller != "" {
		// GET requests and writes must identify exactly the same controller.
		d["client_id"] = s.caller
	}
	switch name {
	case "quick_open_desktop", "get_desktop_login_stage", "read_desktop_clipboard", "write_desktop_clipboard", "disconnect_previous_desktop":
		if connection == "" || owner && control == "" {
			return nil, errors.New("Supply the current connection_id and, for the station owner, this desktop client's control_id")
		}
		d["connection_id"] = connection
	case "watch_desktop":
		if connection == "" {
			return nil, errors.New(staleConnection)
		}
		d["connection_id"] = connection
	}
	if name == "disconnect_previous_desktop" && (sid == "" || args["confirmed"] != true) {
		return nil, errors.New("Confirm the disconnection and supply the observed session")
	}
	a, e := s.Select(ctx, str(args, "device"))
	if e != nil {
		return nil, e
	}
	if e = a.Current(args); e != nil {
		return nil, e
	}
	if a.Serial == "" {
		return nil, errors.New("Desktop access requires an identified board")
	}
	result, e := s.desktopCall(ctx, a, name, args, d)
	if e != nil {
		return nil, e
	}
	return a.WithSelection(result), nil
}

const desktopBase = "/api/desktop/"

func (s *Session) desktopCall(ctx context.Context, a Attachment, name string, args, d Object) (Object, error) {
	sid := str(args, "sid")
	if sid != "" {
		d["sid"] = sid
	}
	copyFields := func(keys ...string) {
		for _, key := range keys {
			if v := args[key]; v != nil {
				d[key] = v
			}
		}
	}
	switch name {
	case "watch_desktop":
		return s.Get(ctx, a, desktopBase+"preview", d)
	case "capture_desktop":
		return s.Get(ctx, a, desktopBase+"frame", d)
	case "list_desktop_sessions":
		if args["discover"] == true {
			return s.Post(ctx, a, desktopBase+"discover", d)
		}
		resp, e := s.Get(ctx, a, desktopBase+"sessions", d)
		if e != nil {
			return nil, e
		}
		if str(args, "control_id") != "" || s.actor != "web" {
			resp["owned_session"] = nil
			for _, v := range list(resp, "sessions") {
				sess, _ := v.(Object)
				if s.actor == "web" && (sess["actor"] != "web" || sess["client_id"] != d["client_id"]) {
					continue
				}
				if id := str(sess, "connection_id"); id != "" && id == a.Connection {
					resp["owned_session"] = sess
					break
				} else if id == "" && s.actor == "web" {
					resp["unverified_session"] = sess
				}
			}
		}
		return resp, nil
	case "discover_desktop_endpoint":
		copyFields("provider", "host", "port")
		return s.Post(ctx, a, desktopBase+"discover", d)
	case "get_desktop_login_stage":
		return s.Post(ctx, a, desktopBase+"login-stage", d)
	case "read_desktop_clipboard":
		client, e := s.authorized(a, args, true)
		if e != nil {
			return nil, e
		}
		d["action"], d["frame_id"] = "read", args["frame_id"]
		return client.Post(ctx, a, desktopBase+"clipboard", d)
	}
	// Closing the original session is cleanup even after lease expiry.
	// Taking over a different desktop still requires active authority.
	// Reserve the single managed desktop, not every terminal on the
	// attachment. Keep the board proof lookup and board-wide interlock.
	client, unlock, e := s.write(a, args, "", desktopStream, name != "close_desktop")
	if e != nil {
		return nil, e
	}
	defer unlock()
	switch name {
	case "configure_desktop":
		copyFields("revision", "provider", "transport", "allow_agent", "host", "port", "username", "password", "reuse_password", "certificate_policy", "certificate_sha256", "trust_certificate", "candidate_id")
		return client.Post(ctx, a, desktopBase+"configure", d)
	case "open_desktop":
		if a.Connection != "" {
			d["connection_id"] = a.Connection
		}
		return client.Post(ctx, a, desktopBase+"open", d)
	case "quick_open_desktop":
		copyFields("system_login")
		return client.Post(ctx, a, desktopBase+"quick-open", d)
	case "close_desktop", "disconnect_previous_desktop":
		if name == "disconnect_previous_desktop" {
			d["takeover"] = true
		}
		result, e := client.Post(ctx, a, desktopBase+"close", d)
		var f *Failure
		if e != nil && (!errors.As(e, &f) || f.Rejected) {
			return nil, e
		}
		if e != nil || result["ok"] != true {
			return nil, failure("desktop-close-unconfirmed", "Read list_desktop_sessions and check the original session before opening another session")
		}
		if name == "disconnect_previous_desktop" {
			result["sid"], result["connection_id"] = sid, a.Connection
		}
		return result, nil
	case "write_desktop_clipboard", "desktop_input":
		copyFields("frame_id", "request_id")
		path := desktopBase + "input"
		if name == "write_desktop_clipboard" {
			path = desktopBase + "clipboard"
			d["action"] = "write"
			copyFields("text")
		} else {
			d["action"] = args["action"]
			switch args["action"] {
			case "click", "drag", "scroll":
				d["x"], d["y"] = 0, 0
				copyFields("x", "y")
				if args["action"] == "scroll" {
					d["steps"] = 0
					copyFields("steps")
				} else {
					d["button"] = "left"
					copyFields("button")
				}
				if args["action"] == "drag" {
					copyFields("end_x", "end_y")
				}
			case "key":
				copyFields("keys")
			case "text":
				d["text"] = ""
				copyFields("text")
			default:
				return nil, errors.New("Invalid desktop input action")
			}
		}
		task, e := client.desktopTask(ctx, a, path, d)
		if e != nil {
			return nil, e
		}
		result := Object{"task": task}
		if name == "desktop_input" && args["screenshot"] != false {
			q := Object{"sid": sid}
			if has(d, "client_id") {
				q["client_id"] = d["client_id"]
			}
			if frame, e := client.Get(ctx, a, desktopBase+"frame", q); e != nil {
				result["screenshot_error"] = "Re-observe this session before any further input"
			} else {
				for _, k := range []string{"frame", "session", "png_base64"} {
					result[k] = frame[k]
				}
			}
		}
		return result, nil
	}
	return nil, errors.New("unknown desktop action")
}

// A lost write response is resolved by reading the original request. Never
// replay a physical action, even if the transport failed before the first byte.
func (s *Session) desktopTask(ctx context.Context, a Attachment, path string, d Object) (Object, error) {
	req := str(d, "request_id")
	if !requestID.MatchString(req) {
		return nil, errors.New(invalidRequest)
	}
	action := str(d, "action")
	if strings.HasSuffix(path, "/clipboard") {
		action = "clipboard"
	}
	valid := func(reply Object, id string) (receipt, bool) {
		t, e := readReceipt(reply, req)
		if e != nil || !receiptID.MatchString(t.id) || id != "" && t.id != id || t.task["kind"] != "desktop-input" || str(t.task, "client_id") != str(d, "client_id") {
			return t, false
		}
		rows := list(t.task, "targets")
		if len(rows) != 1 {
			return t, false
		}
		target, _ := rows[0].(Object)
		result := obj(t.task, "result")
		return t, target["serial"] == a.Serial && target["connection_id"] == a.Connection && (len(result) == 0 || result["session_id"] == d["sid"] && result["action"] == action)
	}
	lookup := func(id string) (receipt, bool) {
		query := Object{"request_id": req, "serial": a.Serial}
		if s.actor == "web" {
			query["lookup_actor"] = s.actor
		}
		data, e := s.Get(ctx, a, "/api/task", query)
		if e != nil {
			return receipt{}, false
		}
		return valid(data, id)
	}
	reply, e := s.Post(ctx, a, path, d)
	var f *Failure
	if errors.As(e, &f) && f.Rejected {
		return nil, e
	}
	t, ok := valid(reply, "")
	if !ok {
		t, ok = lookup("")
		if !ok {
			return nil, unconfirmed(req, "", errReceipt)
		}
	}
	wait, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	for t.active() {
		select {
		case <-wait.Done():
			return t.task, nil
		case <-time.After(100 * time.Millisecond):
		}
		data, e := s.Get(wait, a, "/api/task", Object{"id": t.id, "serial": a.Serial})
		next, ok := valid(data, t.id)
		if e != nil || !ok {
			if recovered, ok := lookup(t.id); ok {
				return recovered.task, nil
			}
			return t.task, nil
		}
		t = next
	}
	return t.task, nil
}
