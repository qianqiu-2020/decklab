//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"sync/atomic"
	"testing"

	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationtask"
)

func TestFlashProbeFailureReference(t *testing.T) {
	for _, tc := range []struct {
		name    string
		unknown bool
		status  int
	}{
		{"cleaned", false, 502},
		{"retained", true, 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := pendingStation(t)
			var probes atomic.Int32
			f.s.config.Flash = func(_ context.Context, op string, m object, _ stationflash.EventSink) (object, error) {
				if op != "discover" {
					t.Errorf("unexpected operation %s", op)
				}
				if m["probe"] == false {
					return singleUSB(testUSB(42, "")), nil
				}
				probes.Add(1)
				return nil, &stationflash.Failure{Status: 502, Message: "fixture inspection failed", CleanupUnknown: tc.unknown}
			}
			target := f.discoverOne(t)
			response := f.call(t, "flash-target", usbParams(target), tc.status)
			suffix := "&target_id=" + text(target, "id")
			history := f.call(t, "tasks?limit=10"+suffix, nil, 200)
			list, _ := history["tasks"].([]any)
			if len(list) != 1 {
				t.Fatalf("expected one persisted inspection, got %d", len(list))
			}
			id := text(list[0].(object), "id")
			task := child(f.call(t, "task?id="+id+suffix, nil, 200), "task")
			page := f.call(t, "flash-events?id="+id+"&after=0"+suffix, nil, 200)
			if task["state"] != "failed" || child(task, "flash")["cleanup_confirmed"] != !tc.unknown ||
				child(page, "details")["recovery_required"] != tc.unknown || probes.Load() != 1 {
				t.Fatal("inspection receipt or cleanup status changed")
			}
			if tc.unknown {
				if response["task_id"] != id || response["recovery_required"] != true {
					t.Fatal("unconfirmed inspection did not fence discovery")
				}
				return
			}
			if response["task_id"] != nil || response["recovery_required"] != nil {
				t.Fatal("cleaned failure would block discovery of other attachments")
			}
			receipt, err := f.s.registry.Receipt(t.Context(), stationtask.ReceiptQuery{TaskID: &id, Actor: "web"})
			if err != nil || receipt.Task == nil {
				t.Fatal("missing native inspection receipt", err)
			}
			q := stationtask.FlashProbe{TaskID: id, Actor: "web", TargetID: text(target, "id"), Generation: text(target, "generation")}
			assertFenced := func(row *stationtask.TaskReceipt) {
				t.Helper()
				if probeFailureReference(q, row)["task_id"] != id {
					t.Fatal("missing or inconsistent evidence must retain the task ID")
				}
			}
			assertFenced(nil)
			for _, change := range []func(*stationtask.TaskReceipt){
				func(r *stationtask.TaskReceipt) { r.State = "running" },
				func(r *stationtask.TaskReceipt) { r.Outcome = nil },
				func(r *stationtask.TaskReceipt) { r.Result = nil },
				func(r *stationtask.TaskReceipt) { r.Flash = nil },
				func(r *stationtask.TaskReceipt) { r.Actor = "other" },
			} {
				row := *receipt.Task
				change(&row)
				assertFenced(&row)
			}
			q.Generation = randomID()
			assertFenced(receipt.Task)
		})
	}
}
