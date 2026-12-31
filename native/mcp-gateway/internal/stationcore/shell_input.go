//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"encoding/base64"
	"errors"
	"slices"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationlease"
	"decklab/mcp-gateway/internal/stationtask"
)

// A browser may retry a POST on a new connection before it sees any
// response headers. Remember recent submissions under the terminal's
// existing writer lock, including a send whose outcome is uncertain.
// Never retain the input itself or merge equal keystrokes.
type terminalInputKey struct {
	actor, client, id string
}

type terminalInputHistory struct {
	recent []terminalInputKey
	next   int
}

var errInputRepeated = problem(409, "terminal input already submitted; inspect the original terminal")

func (h *terminalInputHistory) auditRejected(r request, cause error) (object, error) {
	// This attempt stopped before begin. A previous attempt with the same
	// request ID may already have reached the terminal.
	if r.path == "session-send" && slices.Contains(h.recent, terminalInputKey{r.actor, r.client, text(r.data, "request_id")}) {
		return object{"outcome": "unknown"}, errInputRepeated
	}
	var failure *stationtask.QueueFailure
	if errors.As(cause, &failure) && failure.Status < 500 {
		return object{"outcome": "not-issued"}, cause
	}
	return object{"code": "input-audit-unavailable", "outcome": "not-issued"}, problem(503, "input audit unavailable; nothing was sent")
}

func (h *terminalInputHistory) begin(r request) error {
	id := text(r.data, "request_id")
	if r.path != "session-send" || id == "" {
		return nil
	}
	k := terminalInputKey{r.actor, r.client, id}
	if slices.Contains(h.recent, k) {
		return errInputRepeated
	}
	const limit = 64
	if len(h.recent) < limit {
		h.recent = append(h.recent, k)
	} else {
		h.recent[h.next] = k
		h.next = (h.next + 1) % limit
	}
	return nil
}

// A terminal is a byte stream. A frame need not end on a UTF-8 boundary.
// Decode before applying the existing length, ownership and audit checks.
func terminalInput(data object, limit int) (string, bool) {
	if _, present := data["request_id"]; present && !requestPattern.MatchString(text(data, "request_id")) {
		return "", false
	}
	plain, hasPlain := data["data"]
	encoded, hasEncoded := data["data_b64"]
	if hasPlain == hasEncoded {
		return "", false
	}
	if hasPlain {
		s, ok := plain.(string)
		return s, ok && len(s) <= limit
	}
	s, ok := encoded.(string)
	if !ok || s == "" || len(s) > base64.StdEncoding.EncodedLen(limit) || strings.ContainsAny(s, "\r\n") {
		return "", false
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(s)
	if err != nil || len(raw) > limit {
		return "", false
	}
	return string(raw), true
}

// Exclude an input that has already passed its lease check until the
// registry has committed the flash hold. An unbound USB target is fenced
// across all boards, matching checkOperationHolds. Never wait for a PTY.
func (s *Station) reserveFlashInput(r request, serial string) (func(), error) {
	var locked []*attachment
	release := func() {
		for _, a := range locked {
			a.remoteInput.Unlock()
		}
	}
	views, _ := s.views()
	for _, v := range views {
		if v.a == nil || serial != "" && v.serial() != serial {
			continue
		}
		if !v.a.remoteInput.TryLock() {
			release()
			return nil, problem(423, "terminal input busy")
		}
		locked = append(locked, v.a)
		if err := r.checkDesktopInput(v.a); err != nil {
			release()
			return nil, err
		}
	}
	return release, nil
}

func (s *Station) shellControl(r request, v view) (object, error) {
	sid := text(r.data, "sid")
	if sid == "" || sid == "serial" {
		return nil, problem(400, "invalid terminal session")
	}
	h := v.shell(sid)
	if r.share != "" && (h == nil || h.kind != "adb" || h.share != r.share || r.actor != "web") {
		return nil, problem(403, "分享访客只能操作自己创建的 ADB 终端")
	}
	if r.path != "session-close" {
		if s.degrading() {
			return nil, stationtask.ErrRegistryLost
		}
		if h != nil && v.a != nil {
			if !v.a.remoteInput.TryRLock() {
				return nil, problem(423, "terminal input busy")
			}
			defer v.a.remoteInput.RUnlock()
		}
		if r.path == "session-send" && h != nil {
			if err := s.remoteAccess(r.ctx, r, v, h.kind); err != nil {
				return nil, err
			}
		} else {
			proof, err := r.proof()
			if err != nil {
				return nil, err
			}
			q := stationtask.LeaseRequest{Action: "check", Actor: r.actor, ClientID: r.client, Serial: v.serial(), Proof: proof}
			if h != nil && v.a != nil && proof == nil {
				q.Channel, q.ConnectionID = h.kind, v.connection()
			}
			if _, err = s.registry.Lease(r.ctx, q); err != nil {
				return nil, err
			}
		}
	}
	if r.path == "session-result" {
		completed, ok := r.data["completed"].(bool)
		value, e := intField(r.data, "exit_code", -1, 0, 255)
		if !ok || completed && (e != nil || value < 0) || !completed && r.data["exit_code"] != nil {
			return nil, problem(400, "invalid terminal session result")
		}
		q := stationtask.TerminalRequest{Action: "result", SID: sid, Serial: v.serial(), Actor: r.actor, Completed: &completed}
		if completed {
			code := int(value)
			q.ExitCode = &code
		}
		_, e = s.registry.Terminal(r.ctx, q)
		return object{}, e
	}
	if h == nil || !h.alive() {
		return nil, problem(404, "no such session")
	}
	h.control.Lock()
	m, e := h.apply(r)
	h.control.Unlock()
	if r.path != "session-close" || e != nil {
		return m, e
	}
	select {
	case <-h.done:
		if h.closeErr != nil {
			return object{"code": "registry-unavailable"}, problem(503, "终端已关闭，历史记录未收到确认。请按原会话查询。")
		}
		return object{}, nil
	case <-r.ctx.Done():
		return nil, r.ctx.Err()
	}
}
func (h *shell) authorize(r request) error {
	if !h.alive() || !h.current() || !h.v.live() {
		return problem(409, "terminal connection changed")
	}
	if e := h.s.grants.CheckActor(r.ctx, h.actor, h.generation); e != nil {
		return e
	}
	return h.s.grants.CheckActor(r.ctx, r.actor, r.generation)
}
func (h *shell) apply(r request) (object, error) {
	if e := h.authorize(r); e != nil {
		return nil, e
	}
	control := stationlease.Controller{Actor: r.actor, Client: r.client}
	q := stationlease.ControlRequest{Action: "control", Target: control, Current: h.controller, ReturnTo: h.previous, Revision: h.revision}
	handoff := r.path == "session-takeover" || r.path == "session-release"
	if handoff {
		if value, ok := r.data["control_revision"]; ok && value != nil {
			n, e := intField(r.data, "control_revision", 0, 0, 1<<63-1)
			if e != nil {
				return nil, e
			}
			q.Expected = &n
		}
		if r.path == "session-release" {
			if q.Expected == nil {
				return nil, problem(400, "需要当前终端控制版本")
			}
			q.Action = "release"
		} else {
			q.Takeover = true
		}
	} else if r.actor != h.actor && (h.controller == nil || h.controller.Actor != r.actor) {
		return h.conflict(403)
	}
	decision, e := stationlease.DecideControl(q)
	if e != nil || decision == "denied" {
		if r.path == "session-resize" {
			return object{"skipped": true, "cols": h.cols, "rows": h.rows, "terminal_state": h.describe(h.parser.Metadata())}, nil
		}
		return h.conflict(409)
	}
	// A released PTY can remain open for reading. Its input can be
	// reserved by a link between shellControl's check and taking control.
	// Close must still work without reclaiming the input.
	if h.controller == nil && r.path != "session-close" {
		if err := h.s.remoteAccess(r.ctx, r, h.v, h.kind); err != nil {
			return nil, err
		}
	}
	if handoff {
		if _, e = h.s.registry.Terminal(r.ctx, stationtask.TerminalRequest{Action: "event", Serial: h.v.serial(), Event: r.path, Detail: h.sid, Actor: r.actor}); e != nil {
			return nil, e
		}
		if e = h.authorize(r); e != nil {
			return nil, e
		}
	}
	if decision != "keep" {
		switch decision {
		case "release":
			h.controller, h.previous = h.previous, nil
		case "remember-current":
			h.previous = h.controller
			h.controller = &control
		case "clear-return":
			h.controller, h.previous = &control, nil
		case "change":
			h.controller = &control
		default:
			return h.conflict(409)
		}
		h.revision++
	}
	if handoff {
		return object{"sid": h.sid, "terminal_state": h.describe(h.parser.Metadata()), "terminal_writable": h.controller != nil && *h.controller == control}, nil
	}
	switch r.path {
	case "session-close":
		h.stop()
		return object{}, nil
	case "session-resize":
		cols, ec := intField(r.data, "cols", 0, 20, 500)
		rows, er := intField(r.data, "rows", 0, 5, 200)
		if ec != nil || er != nil || cols < 20 || rows < 5 {
			return nil, problem(400, "invalid terminal dimensions")
		}
		h.output.Lock()
		if h.closed {
			h.output.Unlock()
			return h.conflict(409)
		}
		h.touched = time.Now()
		if h.wire.Resize(int(rows), int(cols)) != nil {
			h.output.Unlock()
			h.stop()
			return nil, problem(502, "terminal resize unconfirmed")
		}
		h.cols, h.rows = int(cols), int(rows)
		h.parser.Resize(h.cols, h.rows, false)
		h.output.Unlock()
		return object{"cols": h.cols, "rows": h.rows}, nil
	case "session-send":
		data, ok := terminalInput(r.data, 1<<20)
		if !ok || data == "" {
			return nil, problem(400, "invalid terminal input")
		}
		audit, e := h.s.prepareInput(r.ctx, h.v.serial(), r.actor, h.sid)
		if e != nil {
			return h.inputs.auditRejected(r, e)
		}
		if e = h.authorize(r); e != nil {
			return nil, e
		}
		if err := h.inputs.begin(r); err != nil {
			return object{"outcome": "unknown"}, err
		}
		h.output.Lock()
		h.touched = time.Now()
		h.output.Unlock()
		tail := h.stream.read(r.ctx, 0, "tail", 2048, 0)
		if h.wire.Send([]byte(data)) != nil {
			h.stop()
			return object{"outcome": "unknown"}, problem(502, "terminal input unconfirmed; inspect the original terminal")
		}
		changed := false
		if audit != nil {
			changed, e = audit(h.commands.lines(r.actor, r.client, string(tail.Data), data))
			if e != nil {
				return object{"code": "input-audit-unconfirmed", "outcome": "unknown"}, problem(503, "终端可能已收到输入，审计未确认。请查看原会话输出。")
			}
		}
		return object{"written": len(data), "error": "", "commands_changed": changed}, nil
	}
	return nil, problem(404, "unknown terminal action")
}

// Called with control held. Never wait for a whole-board claim
// and never let one start between a protocol reply's check and its write.
func (h *shell) sendFeedback(line string) error {
	if !h.v.a.remoteInput.TryRLock() {
		return nil
	}
	defer h.v.a.remoteInput.RUnlock()
	if !h.feedbackAllowed() {
		return nil
	}
	return h.wire.Send([]byte(line))
}

// The parser is a passive observer. It has no proof for a held board.
func (h *shell) feedbackAllowed() bool {
	if h.s.degrading() || !h.alive() || !h.v.live() || !h.current() {
		return false
	}
	ctx, cancel := context.WithTimeout(h.s.ctx, 500*time.Millisecond)
	defer cancel()
	if h.s.grants.CheckActor(ctx, h.actor, h.generation) != nil {
		return false
	}
	return h.s.remoteAccess(ctx, request{actor: "service"}, h.v, h.kind) == nil
}

// Remote terminals and desktop sessions have their own controllers. They
// still share the attachment identity and whole-board exclusion boundary.
func (s *Station) remoteAccess(ctx context.Context, r request, v view, channel string) error {
	if err := s.checkAttachment(ctx, r, v); err != nil {
		return err
	}
	proof, e := r.proof()
	if e != nil {
		return e
	}
	_, err := s.registry.Lease(ctx, stationtask.LeaseRequest{Action: "remote-input", RemoteChannel: channel, Actor: r.actor, ClientID: r.client,
		Serial: v.serial(), ConnectionID: v.connection(), Proof: proof})
	return err
}
func remoteSID(sid string) bool {
	return strings.HasPrefix(sid, "ssh") || strings.HasPrefix(sid, "adb")
}
