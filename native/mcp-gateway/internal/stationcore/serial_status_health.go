//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"decklab/mcp-gateway/internal/stationshell"
	"decklab/mcp-gateway/internal/stationuart"
)

// Passive host-side line checks (last_health_check) and a confirmed remote
// shell round trip are independent. Silence alone must never trigger input.
type serialRoundTrip struct {
	mu               sync.Mutex
	due              time.Time
	running          bool
	status, reason   string
	attempt, success float64
	silent           atomic.Pointer[serialCommandWindow]
}

type serialCommandWindow struct {
	sentAt float64
	start  int64
}

// Count bytes on this attachment only. A shell check, stdin upload or an
// earlier case step can have produced input before the actual command.
func (a *attachment) commandTimeout(w serialCommandWindow) int64 {
	received := a.bytes.Load() - w.start
	if received == 0 {
		a.roundTrip.silent.Store(&w)
	}
	return received
}

// Host-side polling can stay healthy with a stalled receiver. Only an
// actual byte clears the live notice. Never change an archived receipt.
func (a *attachment) noRXSince() float64 {
	if a != nil {
		if w := a.roundTrip.silent.Load(); w != nil && a.bytes.Load() == w.start && !a.stopping.Load() {
			return w.sentAt
		}
	}
	return 0
}

func (a *attachment) serialHealth() object {
	h := &serialRoundTrip{}
	if a != nil {
		h = &a.roundTrip
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	status := h.status
	if status == "" {
		status = "pending"
	}
	next := float64(0)
	if !h.due.IsZero() {
		next = float64(h.due.UnixNano()) / 1e9
	}
	out := object{"running": h.running, "status": status, "reason": h.reason, "last_attempt": h.attempt, "last_success": h.success, "next_check": next}
	if since := a.noRXSince(); since > 0 {
		out["no_rx_since"] = since
	}
	return out
}
func (h *serialRoundTrip) claim(now time.Time) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.running || h.due.IsZero() || now.Before(h.due) {
		return false
	}
	h.running = true
	return true
}

const (
	healthFailed  = "串口主动探测失败：未收到完整响应"
	healthTimeout = "串口主动探测失败：等待板子完整响应超时"
)

func (h *serialRoundTrip) finish(status string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now()
	h.running = false
	h.due = now.Add(time.Hour)
	switch status {
	case "waiting":
		h.due = now.Add(time.Minute)
		if h.status == "error" {
			return
		}
		h.reason = "等待空闲控制台"
	case "error":
		h.reason = healthFailed
	case "timeout":
		status, h.reason = "error", healthTimeout
	case "ok":
		h.success = float64(now.UnixNano()) / 1e9
		h.reason = ""
	}
	h.status = status
}

func (a *attachment) idleSerial(capture *internalCapture) bool {
	return a.newline != "" && a.idleLinuxPrompt(capture)
}

func (a *attachment) idleLinuxPrompt(capture *internalCapture) bool {
	a.dispatch.Lock()
	defer a.dispatch.Unlock()
	p := a.profile.Load()
	if p == nil || p.probe != "linux" || a.private != capture || !a.display.ready() || a.stopping.Load() {
		return false
	}
	phase := text(a.screen.Metadata(), "phase")
	return phase != "application" && phase != "firmware"
}

func (s *Station) checkSerialHealth(v view) {
	a := v.a
	status := "waiting"
	defer func() { a.roundTrip.finish(status) }()
	ctx, cancel := context.WithTimeout(s.ctx, 10*time.Second)
	defer cancel()
	r := request{actor: "decklab/health", ctx: ctx}
	// A scheduled probe must not take the writer from a reserved board
	// while finding out that it is ineligible. Recheck at the actual write.
	if a.transfer.Load() != nil || a.operation.Load() != nil || s.serialAllowed(ctx, r, v, true) != nil {
		return
	}
	finish := a.consoleTurns.tryMaintenance()
	if finish == nil {
		return
	}
	defer finish()
	if !a.write.TryLock() {
		return
	}
	defer a.write.Unlock()
	defer func() {
		switch status {
		case "timeout":
			a.serialNote(healthTimeout)
		case "error":
			a.serialNote(healthFailed)
		}
	}()
	if !s.config.Settings.BeginWrite() {
		return
	}
	defer s.config.Settings.EndWrite()
	if a.controller != nil || a.transfer.Load() != nil || a.operation.Load() != nil || a.capturePaused() || !a.idleSerial(nil) {
		return
	}
	defer a.begin(ctx, cancel, "health-check", r.actor, 10*time.Second)()
	nonce := randomID()
	capture := a.captureFrame(nonce)
	defer a.finishSetup(capture)
	guard := func(c context.Context) error { return s.serialAllowed(c, r, v, true) }
	before := func(c context.Context, n int) error {
		if e := guard(c); e != nil || n > 0 {
			return e
		}
		if !a.idleSerial(capture) {
			return problem(409, "console no longer idle")
		}
		a.roundTrip.mu.Lock()
		a.roundTrip.attempt = epoch()
		a.roundTrip.mu.Unlock()
		status = "error"
		return nil
	}
	// Use a shell no-op, not a login attempt or input to an unknown console.
	// The full sent command never contains the expected markers contiguously.
	c := console{a: a, ctx: ctx, capture: capture.w}
	var start int64
	if !s.config.simulated && serialTurns(v) {
		c.guard = guard
		c.beforeFirst = func(ctx context.Context) error { return before(ctx, 0) }
		var err error
		start, err = c.typeSetup(stationshell.HealthLine(nonce), a.newline)
		if err != nil {
			return
		}
	} else {
		line := []byte(stationshell.Frame(":", nonce, a.newline, false))
		n, e := a.device.Write(ctx, line, stationuart.WriteGuards{BeforeOpen: guard, BeforeWrite: before})
		if e != nil || n != len(line) {
			return
		}
	}
	if _, err := c.wait(start, 8*time.Second, func(data []byte) bool {
		_, ok := stationshell.Response(data, nonce)
		return ok
	}); err == nil {
		status = "ok"
	} else if errors.Is(err, context.DeadlineExceeded) {
		status = "timeout"
	}
}
