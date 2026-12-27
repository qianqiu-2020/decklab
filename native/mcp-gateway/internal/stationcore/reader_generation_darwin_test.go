//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationuart"
)

func TestMacReaderGeneration(t *testing.T) {
	for _, kind := range []string{"same-instance", "brief", "late", "changed-while-opening", "controller-while-opening", "unavailable"} {
		t.Run(kind, func(t *testing.T) {
			s, p := readerFixture(t)
			first := assertReader(t, s, p, "BOARD-1")
			a := failReader(t, s, first)
			hint := &banner{Family: "debian", Observed: 20}
			a.banners.last.Store(hint)
			a.readFailedAt = time.Now().Add(-3 * time.Second)
			if kind == "brief" {
				a.readFailedAt = time.Now().Add(-350 * time.Millisecond)
			}
			calls := 0
			s.callouts = func(context.Context, []stationuart.Port) map[string]observedCallout {
				calls++
				if kind == "unavailable" {
					return nil
				}
				generation := a.callout
				if kind == "brief" || kind == "late" || kind == "changed-while-opening" && calls > 1 {
					generation = "1:2:3"
				}
				return map[string]observedCallout{p.port.Device: {instance: generation, controller: kind == "controller-while-opening" && calls > 1}}
			}
			if kind == "changed-while-opening" || kind == "controller-while-opening" {
				if err := s.Scan(t.Context()); err == nil || s.ports[p.port.Key] != nil || len(s.retries) != 0 || calls != 2 {
					t.Fatal("kept a stale reader after USB registration changed during open")
				}
				return
			}
			want := ""
			if kind == "brief" || kind == "same-instance" {
				want = "BOARD-1"
			}
			b := assertReader(t, s, p, want)
			if b.id == a.id || s.current(view{a, a.board}) || (b.banners.last.Load() == hint) != (kind == "same-instance") ||
				(b.brief.elapsedMS > 0) != (kind == "brief") || (calls == 2) != (want != "") {
				t.Fatal("wrong reader continuity classification", kind, calls)
			}
		})
	}
}

// A different USB registration can reuse the name and all devfs fields
// before the next scan. Only that registration can bypass the old backoff.
func TestMacReusedCalloutAfterHangup(t *testing.T) {
	s, p := readerFixture(t)
	old := failReader(t, s, assertReader(t, s, p, "BOARD-1"))
	old.banners.last.Store(&banner{Family: "debian"})
	s.rememberReader(old, p.port, time.Time{})
	s.mu.Lock()
	delete(s.ports, p.port.Key)
	s.mu.Unlock()
	failed := &attachment{port: p.port, callout: old.callout, id: randomID()}
	s.noteOpenFailure(failed)
	until := old.readFailedAt.Add(briefInterruption)
	w := reconnectWatch{p.port.Key: {port: p.port, failedCallout: old.callout, until: until}}
	instance := old.callout
	s.callouts = func(context.Context, []stationuart.Port) map[string]observedCallout {
		return map[string]observedCallout{p.port.Device: {instance: instance}}
	}
	for _, id := range []string{old.callout, ""} {
		instance = id
		if w.replacedCallout(t.Context(), s, []stationuart.Port{p.port}) {
			t.Fatal("unchanged or unknown registration consumed the watch")
		}
		if err := s.Scan(t.Context()); err != nil || s.failed[p.port.Key] != failed || s.ports[p.port.Key] != nil {
			t.Fatal("same or unknown registration bypassed backoff")
		}
	}
	instance = "101:102:103"
	ctx, cancel := context.WithDeadline(t.Context(), until)
	defer cancel()
	w.wait(ctx, s, nil)
	if ctx.Err() != nil || len(w) != 0 {
		t.Fatal("reused node did not wake discovery")
	}
	next := assertReader(t, s, p, "BOARD-1")
	if next.id == old.id || next.id == failed.id || next.callout != instance || next.brief.elapsedMS == 0 ||
		next.banners.last.Load() != nil || len(s.retries) != 0 || len(s.failed) != 0 {
		t.Fatal("recycled endpoint inherited the failed reader")
	}
}
