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
