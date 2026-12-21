//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"sync"
	"time"

	"decklab/mcp-gateway/internal/stationtask"
)

// This gate orders contenders on one attachment. The UART writer mutex and
// the registry still decide whether a caller may write. Never queue behind a
// person, a transfer, another command or a recovery hold.
type consoleTurns struct {
	mu          sync.Mutex
	maintenance chan struct{}
	foreground  int
}

// Announce a short, indivisible exchange before trying the writer. Finish
// only after dropping it, including any private response capture.
func (g *consoleTurns) tryMaintenance() func() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.foreground != 0 || g.maintenance != nil {
		return nil
	}
	g.maintenance = make(chan struct{})
	return func() {
		g.mu.Lock()
		close(g.maintenance)
		g.maintenance = nil
		g.mu.Unlock()
	}
}

// Give the in-progress exchange one bounded chance to finish. New probes
// yield while callers wait or enter admission. No request is resubmitted.
func (a *attachment) prioritizeConsole(ctx context.Context) (func(), error) {
	g := &a.consoleTurns
	g.mu.Lock()
	g.foreground++
	done := g.maintenance
	g.mu.Unlock()
	leave := func() {
		g.mu.Lock()
		g.foreground--
		g.mu.Unlock()
	}
	if done != nil {
		timer := time.NewTimer(3500 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-done:
		case <-ctx.Done():
		case <-a.stop:
		case <-timer.C:
			leave()
			return nil, problem(423, stationtask.SerialInputBusy)
		}
	}
	if err := ctx.Err(); err != nil {
		leave()
		return nil, err
	}
	if a.stopping.Load() {
		leave()
		return nil, problem(409, "serial connection changed")
	}
	return leave, nil
}

// A successful identification replaces the directory record even if the
// board is unchanged. Resolve the original request again, never following a
// reused name, a new attachment, or an identity transition.
func (s *Station) admitAfterMaintenance(r request, v *view) (func(), error) {
	leave, err := v.a.prioritizeConsole(r.ctx)
	if err != nil {
		return nil, err
	}
	if err = s.grants.CheckActor(r.ctx, r.actor, r.generation); err != nil {
		leave()
		return nil, err
	}
	if !s.current(*v) {
		next, err := r.target(s)
		if err != nil || !next.live() || next.a != v.a || next.serial() == "" || next.serial() != v.serial() || !s.current(next) {
			leave()
			return nil, problem(409, "board connection changed")
		}
		*v = next
	}
	return leave, nil
}
