//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"sync/atomic"
	"testing"

	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationtask"
)

func TestFlashDiscoveryRetainsOfflineTasks(t *testing.T) {
	f := pendingStation(t)
	const (
		healthy = iota
		failed
		duplicate
		unknown
	)
	var mode, probes, scans atomic.Int32
	f.s.config.Flash = func(_ context.Context, op string, m object, _ stationflash.EventSink) (object, error) {
		if op != "discover" {
			t.Errorf("unexpected operation %s", op)
		}
		if m["probe"] != false {
			probes.Add(1)
			return nil, &stationflash.Failure{CleanupUnknown: true, Status: 503, Message: "unknown probe cleanup"}
		}
		scans.Add(1)
		switch mode.Load() {
		case failed:
			return nil, &stationflash.Failure{Status: 502, Message: "fixture scan failed"}
		case duplicate:
			return object{"devices": []any{testUSB(42, ""), testUSB(42, "")}}, nil
		case unknown:
			return nil, &stationflash.Failure{CleanupUnknown: true, Status: 503, Message: "unknown scan cleanup"}
		}
		return singleUSB(testUSB(42, "")), nil
	}

	target := f.discoverOne(t)
	mode.Store(failed)
	f.call(t, "flash-discover", nil, 502) // Cached presence alone cannot justify a fallback.
	mode.Store(healthy)
	f.call(t, "flash-target", usbParams(target), 503) // Leave an actual recovery hold.
	mode.Store(failed)
	before := scans.Load()
	reply := f.call(t, "flash-discover", nil, 200)
	rows, _ := reply["targets"].([]any)
	if reply["available"] != false || text(reply, "reason") == "" || len(rows) != 1 || scans.Load() != before+1 {
		t.Fatalf("missing offline recovery or unexpected retry: %v", reply)
	}
	row := rows[0].(object)
	if row["target_id"] != target["id"] || row["target_generation"] != target["generation"] ||
		row["present"] != false || row["supported"] != false || row["usb_link_speed"] != nil ||
		row["eeprom_identity_supported"] != false || row["custom_fastboot_sequence"] != false {
		t.Fatalf("invalid offline target: %v", row)
	}
	if _, err := f.s.discoverFlash(request{ctx: t.Context(), actor: "web"}); err == nil {
		t.Fatal("missing owner scope accepted")
	}
	if _, err := f.s.scanFlash(t.Context(), true); err == nil {
		t.Fatal("a controlled scan used stale inventory")
	}
	mode.Store(duplicate)
	f.call(t, "flash-discover", nil, 409) // The snapshot was submitted and rejected.
	mode.Store(unknown)
	f.call(t, "flash-discover", nil, 503)
	holds, err := f.s.registry.Probe(t.Context(), stationtask.FlashProbe{Action: "holds", TargetID: text(target, "id")})
	if err != nil || holds.Holds == nil || len(*holds.Holds) != 1 || probes.Load() != 1 {
		t.Fatal("recovery hold changed or probe repeated", err)
	}
}
