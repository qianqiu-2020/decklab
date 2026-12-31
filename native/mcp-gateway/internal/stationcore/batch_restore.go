//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationlog"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationuart"
)

type restoreWatch struct {
	row     *batchRow
	started time.Time
	offset  int64
	carry   string
	stored  bool
}

func (w *restoreWatch) status(s *Station) string {
	v := w.row.attempt.echo
	id := w.row.receipt.Identity
	if id == nil || v.a == nil || v.connection() != id.ConnectionID || !s.current(v) || !stationuart.Attached(s.config.Directory, v.a.port) {
		return "uart-changed"
	}
	if v.a.capturePaused() {
		return "not-watched"
	}
	return ""
}
func (w *restoreWatch) poll(b *identificationBatch) string {
	if time.Since(w.started) >= 90*time.Second {
		return "timeout"
	}
	if status := w.status(b.s); status != "" {
		return status
	}
	a := w.row.attempt.echo.a
	p := a.stream.read(b.ctx, w.offset, "page", 65536, 0)
	if len(p.Data) == 0 {
		return ""
	}
	if p.Gap {
		w.carry = ""
	}
	w.offset = p.End
	text := w.carry + string(p.Data)
	for _, line := range strings.Split(text, "\n") {
		if stationlog.BootStage(strings.TrimSuffix(line, "\r")) == "linux" {
			if time.Since(w.started) >= 90*time.Second {
				return "timeout"
			}
			if status := w.status(b.s); status != "" {
				return status
			}
			return "linux"
		}
	}
	w.carry = text[strings.LastIndexByte(text, '\n')+1:]
	if len(w.carry) > 512 {
		w.carry = w.carry[len(w.carry)-512:]
	}
	return ""
}

func (w *restoreWatch) finish(b *identificationBatch, status string) error {
	r := w.row.restore
	if w.stored || r == nil {
		return nil
	}
	w.stored = true
	r.FinishedAt = max(epoch(), r.StartedAt)
	if r.Result == "reset" {
		r.Verification = status
		if status == "linux" {
			r.Verified = true
			r.VerifiedAt = r.FinishedAt
		}
	}
	raw, _ := json.Marshal(r)
	_, e := b.step(stationtask.BatchRequest{Action: "restore-slot", Slot: w.row.slot, Restore: raw})
	if e != nil {
		return e
	}
	if b.ctx.Err() != nil {
		return nil
	}
	return b.progress(w.row, "restoring-board-os")
}

func (w *restoreWatch) reset(b *identificationBatch) error {
	p := w.row.attempt.plan
	h := p.route
	h.action, h.network.Action, h.network.Entity = "reset", "reset", text(child(p.inventory, "entities"), "reset")
	r := &stationtask.BatchRestore{StartedAt: epoch(), Result: "skipped"}
	w.row.restore = r
	check := func() error {
		if e := b.check(); e != nil {
			return e
		}
		v := w.row.attempt.echo
		if status := w.status(b.s); status != "" {
			return problem(409, status)
		}
		if v.a.operation.Load() != nil || v.a.transfer.Load() != nil {
			return problem(423, "board-busy")
		}
		if err := b.r.checkDesktopInput(v.a); err != nil {
			return err
		}
		if owner := v.a.input.owner(); owner != nil && !b.r.owns(owner) {
			return problem(423, "board-busy")
		}
		return nil
	}
	notify := func(state string) error {
		switch state {
		case "issue":
			if e := check(); e != nil {
				return e
			}
			w.offset = w.row.attempt.echo.a.stream.cursor()
			w.started = time.Now()
			r.StartedAt, r.Requested = epoch(), true
		case "acknowledged":
			if r.Requested {
				r.Result = "reset"
				r.Verification = "waiting"
			}
		}
		return nil
	}
	_, e := h.dispatch(b.ctx, b.s, check, notify)
	if e != nil && (b.ctx.Err() != nil || errors.Is(e, stationtask.ErrRegistryLost)) {
		return e
	}
	if r.Result == "reset" {
		return b.progress(w.row, "restoring-board-os")
	}
	r.Result = "failed"
	if e != nil {
		r.Error = batchMessage(e, h.network.Token)
	} else if r.Requested {
		r.Error = "controller-not-acknowledged"
	} else {
		r.Error = "control-not-sent"
	}
	return w.finish(b, "")
}

// Dispatch at least two seconds apart. Every console has its own observation
// deadline measured from issue, including time spent resetting other slots.
func (b *identificationBatch) restore() (err error) {
	var watches []*restoreWatch
	for _, row := range b.rows {
		r := row.receipt
		if (r.Status == "rotated" || r.Status == "bound") && r.Identity != nil && text(child(row.attempt.plan.inventory, "entities"), "reset") != "" {
			watches = append(watches, &restoreWatch{row: row})
		}
	}
	defer func() {
		if err == nil || b.s.registry.Lost() {
			return
		}
		for _, w := range watches {
			if w.stored {
				continue
			}
			r := w.row.restore
			cancelled := errors.Is(err, context.Canceled) || b.ctx.Err() != nil
			if r == nil {
				if cancelled {
					continue
				}
				r = &stationtask.BatchRestore{Result: "skipped", Error: "batch-stopped", StartedAt: epoch()}
				w.row.restore = r
			} else if r.Result != "reset" {
				if cancelled {
					r.Result, r.Error = "cancelled", "task cancelled"
				} else if r.Requested {
					r.Result, r.Error = "failed", "controller-not-acknowledged"
				} else {
					r.Result, r.Error = "failed", "control-not-sent"
				}
			}
			state := "not-watched"
			if cancelled {
				state = "cancelled"
			}
			if e := w.finish(b, state); e != nil && b.s.registry.Lost() {
				return
			}
		}
	}()
	var next time.Time
	for _, w := range watches {
		if e := b.progress(w.row, "restoring-board-os"); e != nil {
			return e
		}
		if gap := time.Until(next); gap > 0 {
			select {
			case <-b.ctx.Done():
				return b.ctx.Err()
			case <-time.After(gap):
			}
		}
		if e := b.check(); e != nil {
			return e
		}
		if e := w.reset(b); e != nil {
			return e
		}
		if !w.started.IsZero() {
			next = w.started.Add(2 * time.Second)
		}
	}
	for {
		delay := 250 * time.Millisecond
		pending := false
		for _, w := range watches {
			if w.stored {
				continue
			}
			if e := b.ctx.Err(); e != nil {
				return e
			}
			if state := w.poll(b); state != "" {
				if e := w.finish(b, state); e != nil {
					return e
				}
			} else {
				pending = true
				delay = min(delay, time.Until(w.started.Add(90*time.Second)))
			}
		}
		if !pending {
			return b.ctx.Err()
		}
		select {
		case <-time.After(delay):
		case <-b.ctx.Done():
			return b.ctx.Err()
		}
	}
}
