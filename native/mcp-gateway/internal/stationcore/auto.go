//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"regexp"
	"sync/atomic"
	"time"

	"decklab/mcp-gateway/internal/stationshell"
	"decklab/mcp-gateway/internal/stationtask"
)

// Only an explicit switch opens a prompt-driven probe window. Never apply
// the former board's credentials to a pending attachment.
type autoProbe struct {
	s       *Station
	tail    string
	started atomic.Bool
	bound   atomic.Bool
	retry   atomic.Int64
}

// The probe window is immutable while the reader and the automatic job
// share it. A settings edit also stops probing, but only a confirmed bind
// can end the switch guard for reconnects and collector handoff.
func (a *attachment) switchDeadline() time.Time {
	if a.watch != nil && a.watch.bound.Load() && a.lastIdentity.Load() == nil && a.conflict.Load() == nil {
		return time.Time{}
	}
	return a.armedUntil
}

var autoPrompt = regexp.MustCompile(`(?im)(?:[#$]\s*$|(?:login|用户名)[:：]?\s*$)`)

func (s *Station) armProbe(a *attachment) {
	if !a.armedUntil.IsZero() {
		a.watch = &autoProbe{s: s}
	}
}
func (w *autoProbe) observe(a *attachment, data []byte) {
	if a.conflict.Load() != nil || a.probeEdited.Load() || w.started.Load() || a.stopping.Load() {
		return
	}
	now := time.Now()
	if !now.Before(a.armedUntil) || now.UnixNano() < w.retry.Load() {
		return
	}
	// Only the reader appends to the tail. Settings and registry checks run
	// outside it, even when the owner is slow or unavailable.
	if len(data) > 4096 {
		data = data[len(data)-4096:]
	}
	w.tail += string(data)
	if len(w.tail) > 4096 {
		w.tail = w.tail[len(w.tail)-4096:]
	}
	if !autoPrompt.MatchString(stationshell.Clean([]byte(w.tail))) {
		return
	}
	w.tail = ""
	w.started.Store(true)
	pool := &w.s.jobs
	pool.mu.Lock()
	if !pool.closing {
		pool.done.Add(1)
		go func() {
			defer pool.done.Done()
			w.identify(a)
		}()
	}
	pool.mu.Unlock()
}
func (j *job) checkAuto() error {
	a := j.target.a
	if e := j.ctx.Err(); e != nil {
		return e
	}
	if a.conflict.Load() != nil {
		return problem(409, "串口存在外部占用，暂停自动识别")
	}
	if !time.Now().Before(a.armedUntil) || a.probeEdited.Load() || !j.s.current(j.target) {
		return problem(409, "自动识别连接或时限已变化")
	}
	return nil
}

func (w *autoProbe) identify(a *attachment) {
	s := w.s
	deadline := time.Now().Add(35 * time.Second)
	if deadline.After(a.armedUntil) {
		deadline = a.armedUntil
	}
	ctx, cancel := context.WithDeadline(s.ctx, deadline)
	defer cancel()
	v := view{a: a}
	j := &job{automatic: true, s: s, target: v, r: request{actor: "web", ctx: ctx}, kind: "identify", ctx: ctx, stop: cancel}
	j.admission.Identify = &stationtask.IdentifyAttachment{Path: a.port.Key, Device: a.port.Device}
	if j.checkAuto() != nil {
		return
	}
	p, err := s.readProfile(ctx, v)
	if err != nil {
		// A failed settings lookup is the only retryable failure. Require a
		// new prompt after the backoff. No command has been written at this point.
		w.retry.Store(time.Now().Add(time.Second).UnixNano())
		w.started.Store(false)
		return
	}
	if p.probe == "manual" || j.checkAuto() != nil {
		return
	}
	finish := a.consoleTurns.tryMaintenance()
	if finish == nil {
		return
	}
	defer finish()
	info, evidence, e := j.readIdentity(p, "")
	if e == nil && j.checkAuto() == nil {
		if info["identified"] == false {
			a.metadata.Store(&info)
			return
		}
		// Only an explicitly requested identify task can close a slot pairing.
		e = j.bind(info, evidence)
	}
	if e != nil && s.current(v) && ctx.Err() == nil {
		a.lastIdentity.CompareAndSwap(nil, &identityFailure{evidence.Reported, "自动识别失败，请手动核对设备"})
	}
}
