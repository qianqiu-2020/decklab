//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationuart"
)

func TestCollectorGuardedRebind(t *testing.T) {
	for _, scenario := range []string{"ack", "replaced", "unknown", "refused", "legacy"} {
		t.Run(scenario, func(t *testing.T) {
			f := apiStation(t, false)
			var checks, calls atomic.Int32
			f.s.rescue = rescueHelper{
				snapshot: func(dir string, p stationuart.Port) *stationtask.RescueAttachment {
					gen := "3:4:12"
					if checks.Add(1) >= 4 && scenario == "replaced" {
						gen = "3:5:13"
					}
					return stationtask.NewRescueAttachment(p.Key, "/dev/ttyUSB0", "2-3.4", "1:2:bc:0", gen)
				},
				run: func(ctx context.Context, tgt *stationtask.RescueAttachment) object {
					calls.Add(1)
					if !f.a.capturePaused() {
						t.Error("parallel reader")
					}
					if scenario == "unknown" {
						return rebindResult("unknown", "no receipt", false)
					}
					if scenario == "refused" {
						return rebindResult("not-issued", "refused", true)
					}
					return rebindResult("rebound", "completed", false)
				}}
			d := object{"serial": "BOARD-1", "key": f.a.board.name(), "connection_id": f.a.id, "mode": "rebind"}
			if scenario == "legacy" {
				out := f.call(t, "rescue", d, 200)
				if calls.Load() != 1 || out["ok"] != true || out["recovered"] != false || out["status"] != nil {
					t.Fatal(out)
				}
				return
			}
			d["request_id"] = "rebind-fixture"
			out := f.call(t, "rescue", d, 202)
			id := text(child(out, "task"), "id")
			if id == "" || out["ok"] != true {
				t.Fatal(out)
			}
			receipt := f.waitJob(t, id)
			want, attempts := "acknowledged", int32(1)
			switch scenario {
			case "replaced":
				want, attempts = "not-issued", 0
			case "unknown":
				want = "unknown"
			case "refused":
				want = "not-issued"
			}
			if receipt["kind"] != "serial-rescue" || receipt["outcome"] != want || calls.Load() != attempts {
				t.Fatal(receipt, calls.Load())
			}
			prior := f.call(t, "rescue", d, 202)
			if child(prior, "task")["id"] != id || calls.Load() != attempts {
				t.Fatal("request replayed", prior)
			}
			if scenario != "unknown" {
				for until := time.Now().Add(time.Second); f.a.capturePaused() && time.Now().Before(until); {
					time.Sleep(time.Millisecond)
				}
				f.v.feed(t, "resumed\n")
				awaitBytes(t, f.a, "resumed\n")
			}
		})
	}
}
