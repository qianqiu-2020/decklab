package stationapi

import (
	"context"
	"errors"
	"math"
	"regexp"
	"strings"
	"time"
)

func shellID(sid string) bool { return sid != "serial" && terminalID.MatchString(sid) }

func normalizeInputFailure(f *Failure) {
	switch f.Detail["code"] {
	case "input-audit-unavailable":
		// Older collectors omitted the pre-write outcome. Never infer it
		// from a conflicting byte count or an unconfirmed receipt.
		if f.Status == 503 && f.Detail["ok"] == false && !has(f.Detail, "written") &&
			(!has(f.Detail, "outcome") || f.Detail["outcome"] == "not-issued") {
			f.Rejected = true
			f.Detail["outcome"] = "not-issued"
			return
		}
		// Text-only clients must not repeat a contradictory "nothing was sent".
		f.Message = "terminal input unconfirmed; inspect the original terminal"
		f.Detail["error"] = f.Message
		fallthrough
	case "input-audit-unconfirmed":
		f.Rejected = false
		f.Detail["outcome"] = "unknown"
	}
}

// InputNotIssued requires a definite rejection from the original terminal.
func InputNotIssued(err error) bool {
	var f *Failure
	return errors.As(err, &f) && f.Rejected && f.Detail["outcome"] == "not-issued"
}

func (s *Session) terminalArgs(args Object, requireConn bool) (Object, error) {
	if (requireConn || str(args, "control_id") != "") && str(args, "connection_id") == "" {
		return nil, errors.New("Use the current connection_id from list_terminal_sessions")
	}
	fields, e := s.controller(args)
	if e != nil {
		return nil, e
	}
	sid := textOr(args, "sid", "serial")
	if !terminalID.MatchString(sid) {
		return nil, errors.New("Select an existing terminal")
	}
	fields["sid"] = sid
	return fields, nil
}
func (s *Session) sendInput(ctx context.Context, a Attachment, args Object) (Object, error) {
	fields, e := s.terminalArgs(args, false)
	if e != nil {
		return nil, e
	}
	data, ok := args["data"].(string)
	if !ok || len(data) > 32768 {
		return nil, errors.New("data must contain at most 32768 UTF-8 bytes")
	}
	if args["enter"] == true {
		data += "\r"
	}
	fields["data"] = data
	return s.Post(ctx, a, "/api/session-send", fields)
}
func (s *Session) resize(ctx context.Context, a Attachment, args Object) (Object, error) {
	fields, e := s.terminalArgs(args, true)
	if e != nil {
		return nil, e
	}
	cols, v := number64(args, "cols")
	rows, r := number64(args, "rows")
	if !v || !r || cols < 20 || cols > 500 || rows < 5 || rows > 200 {
		return nil, errors.New("Invalid terminal dimensions")
	}
	fields["cols"], fields["rows"] = cols, rows
	if fields["sid"] == "serial" {
		off, ok := number64(args, "observed_off")
		if !ok || off < 0 {
			return nil, errors.New("Use the observed serial output offset")
		}
		fields["observed_off"] = off
	} else if args["observed_off"] != nil {
		return nil, errors.New("Only serial input uses observed_off")
	}
	return s.Post(ctx, a, "/api/session-resize", fields)
}
func (s *Session) closeADB(ctx context.Context, a Attachment, args Object) (Object, error) {
	if !strings.HasPrefix(str(args, "sid"), "adb") {
		return nil, errors.New("Select an ADB session")
	}
	return s.closeSession(ctx, a, args)
}
func (s *Session) closeSession(ctx context.Context, a Attachment, args Object) (Object, error) {
	fields, e := s.terminalArgs(args, false)
	if e != nil {
		return nil, e
	}
	if !shellID(str(fields, "sid")) {
		return nil, errors.New("Only SSH and ADB sessions may be closed")
	}
	return s.Post(ctx, a, "/api/session-close", fields)
}
func (s *Session) closeMany(ctx context.Context, a Attachment, args Object) (Object, error) {
	fields, e := s.terminalArgs(args, true)
	if e != nil {
		return nil, e
	}
	items := list(args, "sids")
	invalid := errors.New("Select 1 to 128 SSH or ADB sessions")
	if len(items) == 0 || len(items) > 128 {
		return nil, invalid
	}
	seen := map[string]bool{}
	rows := []Object{}
	for _, item := range items {
		sid, _ := item.(string)
		if !shellID(sid) {
			return nil, invalid
		}
		if !seen[sid] {
			seen[sid] = true
			rows = append(rows, Object{"sid": sid, "outcome": "not-issued"})
		}
	}
	for _, row := range rows {
		fields["sid"] = row["sid"]
		reply, e := s.Post(ctx, a, "/api/session-close", fields)
		if e == nil && reply["ok"] == true {
			row["outcome"] = "closed"
			continue
		}
		row["outcome"] = "unknown"
		var f *Failure
		if errors.As(e, &f) {
			if f.Status > 0 {
				row["http_status"] = f.Status
			} else {
				row["http_status"] = nil
			}
			row["code"] = f.Detail["code"]
			if f.Status >= 400 && f.Status < 500 && f.Status != 408 {
				row["outcome"] = "rejected"
				row["error"] = e.Error()
				continue
			}
		}
		break
	}
	return Object{"connection_id": a.Connection, "sessions": rows}, nil
}

var singleActor = regexp.MustCompile("^shared-agent/[0-9a-f]{16}$")

func (s *Session) handoff(ctx context.Context, a Attachment, args Object) (Object, error) {
	fields, e := s.terminalArgs(args, true)
	if e != nil {
		return nil, e
	}
	actor, client, sid := s.actor, str(fields, "client_id"), str(fields, "sid")
	if actor == "web" {
		if client == "" {
			return nil, errors.New("Use this MCP client's control_id")
		}
	} else {
		access, err := s.Get(ctx, Attachment{}, "/api/access", nil)
		if err != nil {
			return nil, err
		}
		actor = str(access, "grant_actor")
		if !singleActor.MatchString(actor) {
			return nil, failure("forbidden", "Terminal handoff requires a board maintainer grant")
		}
	}
	claim := args["action"] == "claim"
	if !claim && args["action"] != "release" {
		return nil, errors.New("Specify a claim or release action")
	}
	path := "/api/session-release"
	revision, valid := number64(args, "observed")
	if sid == "serial" {
		delete(fields, "sid")
		id, ok := args["observed"].(string)
		if !ok || id != "" && !receiptID.MatchString(id) || id == "" && !claim {
			return nil, errors.New("Use the observed serial input owner ID")
		}
		if claim {
			path = "/api/input-claim"
			fields["takeover"], fields["expected_owner"] = id != "", id
		} else {
			path = "/api/input-release"
			fields["id"] = id
		}
		if s.proof != nil {
			fields["execution_lease"] = s.proof
		}
	} else {
		if !valid || revision < 0 || revision >= 1<<53 {
			return nil, errors.New("Use the observed terminal control revision")
		}
		if claim {
			path = "/api/session-takeover"
		}
		fields["control_revision"] = revision
	}
	response, e := s.Post(ctx, a, path, fields)
	var f *Failure
	if e == nil || !errors.As(e, &f) || !f.Attempted || f.Rejected {
		return response, e
	}
	if claim {
		owns := func(v Object) bool { return v["actor"] == actor && str(v, "client_id") == client }
		if sid == "serial" {
			receipt, err := s.Get(ctx, a, "/api/input-owner", Object{"connection_id": a.Connection, "scope": "serial"})
			owner := obj(receipt, "input_owner")
			if err == nil && owns(owner) && owner["scope"] != "board" && owner["scope"] != "channel" && receiptID.MatchString(str(owner, "id")) {
				receipt, err = publicOwner(receipt)
				if err == nil {
					receipt["confirmation"] = "observed"
					return receipt, nil
				}
			}
		} else if sessions, err := s.Get(ctx, a, "/api/sessions", nil); err == nil {
			for _, x := range list(sessions, "sessions") {
				m, _ := x.(Object)
				state := obj(m, "terminal_state")
				n, ok := number64(state, "control_revision")
				if m["sid"] == sid && m["alive"] == true && owns(obj(state, "controller")) && ok && n >= 0 && n < 1<<53 && (n == revision || n == revision+1) {
					return Object{"ok": true, "confirmation": "observed", "terminal_state": state, "terminal_writable": true, "sid": sid}, nil
				}
			}
		}
	}
	return nil, failure("terminal-control-unconfirmed", "Terminal handoff outcome unknown; inspect list_terminal_sessions before acting")
}

func (s *Session) sharedCommand(ctx context.Context, a Attachment, args Object) (Object, error) {
	fields, e := s.terminalArgs(args, true)
	if e != nil {
		return nil, e
	}
	sid := str(fields, "sid")
	if !shellID(sid) || a.Serial == "" {
		return nil, errors.New("Use an identified board and its current SSH or ADB session")
	}
	sec, e := integer(args, "timeout", 30, 1, 60)
	if e != nil {
		return nil, e
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(sec)*time.Second)
	defer cancel()
	r := Object{"sid": sid, "channel": sid[:3], "connection_id": a.Connection, "outcome": "not-issued"}
	stop := func(err error) (Object, error) { r["error"] = err.Error(); return r, nil }
	nonce := RandomID(12)
	line, e := frameCommand(str(args, "command"), nonce)
	if e != nil {
		return stop(e)
	}
	q := fieldsForRead(fields)
	// A head observation clamps the requested offset to the current cursor. It
	// is not an ordinary page and must never be used as command output.
	q["off"] = int64(math.MaxInt64)
	head, e := s.Get(ctx, a, "/api/session", q)
	if e != nil {
		return stop(e)
	}
	off, ok := number64(head, "off")
	if head["key"] != a.Key || head["sid"] != sid || !ok || off < 0 || off == math.MaxInt64 || head["alive"] != true {
		return stop(errors.New("Terminal disconnected or cursor changed"))
	}
	if head["terminal_writable"] != true {
		r["terminal_access"], r["controller"] = "observe", obj(head, "terminal_state")["controller"]
		return stop(errors.New("Use the current input controller or observe this terminal"))
	}
	r["start_off"], r["off"] = off, off
	if ctx.Err() != nil {
		return stop(ctx.Err())
	}
	r["outcome"], fields["data"] = "unknown", line
	sent, e := s.Post(ctx, a, "/api/session-send", fields)
	if e != nil {
		if InputNotIssued(e) {
			r["outcome"] = "not-issued"
		}
		return stop(e)
	}
	if sent["ok"] != true {
		return stop(errors.New("Terminal input not confirmed"))
	}
	var captured []byte
	for ctx.Err() == nil {
		packet, raw, e := s.Packet(ctx, a, sid, off, q)
		if e != nil {
			return stop(e)
		}
		end, _ := number64(packet, "off")
		start, hasStart := number64(packet, "start_off")
		if end != off+int64(len(raw)) || packet["gap"] == true || has(packet, "start_off") && (!hasStart || start != off) {
			return stop(errors.New("Gap in terminal output; inspect the original session"))
		}
		off = end
		r["off"] = end
		if len(captured)+len(raw) > commandOutputLimit {
			return stop(errors.New("Output limit exceeded; inspect the original session"))
		}
		captured = append(captured, raw...)
		if len(raw) > 0 {
			if output, status := parseFrame(captured, nonce); status >= 0 {
				text, cut := boundedText(output, 8192)
				r["outcome"], r["exit_code"], r["stdout"], r["output_truncated"] = "observed", status, text, cut
				return r, nil
			}
		}
		if packet["alive"] != true {
			return stop(errors.New("Terminal closed before exit status"))
		}
		if len(raw) == 0 || packet["more"] != true {
			sleepContext(ctx, 150*time.Millisecond)
		}
	}
	return stop(errors.New("Terminal command timed out; inspect the original session"))
}

func fieldsForRead(v Object) Object {
	q := Object{"sid": v["sid"], "window": "page", "max_bytes": 65536, "wait": 0}
	if v["client_id"] != nil {
		q["client_id"] = v["client_id"]
	}
	return q
}

func boundedText(v string, n int) (string, bool) {
	for i := range v {
		if n == 0 {
			return v[:i], true
		}
		n--
	}
	return v, false
}
