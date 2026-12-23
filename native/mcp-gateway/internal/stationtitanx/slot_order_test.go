//go:build decklab_registry_slice

package stationtitanx

import (
	"context"
	"errors"
	"maps"
	"testing"
)

func TestTitanXSetupRechecksSelectionAfterPlatformLookup(t *testing.T) {
	for _, change := range []string{"new-task", "replacement"} {
		t.Run(change, func(t *testing.T) {
			s, f, cfg := personalSetup(t)
			reads := 0
			s.Devices = func(context.Context) ([]object, error) {
				reads++
				if reads == 2 {
					if change == "new-task" {
						f.devices[0]["operation"] = "running"
					} else {
						f.devices[0]["serial"] = "OTHER"
					}
				}
				return f.devices, nil
			}
			if _, err := s.Request(t.Context(), object{"action": "titanx-initialize", "configuration": cfg}); err == nil {
				t.Fatal("accepted changed selection")
			}
			if saved, err := s.Read(); err != nil || saved != nil {
				t.Fatal("saved a stale assignment", err)
			}
		})
	}
}

func TestOwnerTitanXSlotSelection(t *testing.T) {
	s, f, cfg := personalSetup(t)
	s.OwnerSetup = true
	cfg["slots"] = object{"12": "ONE"}
	ctx := t.Context()
	created, err := s.Request(ctx, object{"action": "titanx-initialize", "configuration": cfg})
	if err != nil || created["custom_slot_supported"] != true {
		t.Fatal("missing owner slot selection", err)
	}
	paused, err := s.Request(ctx, object{"action": "titanx-maintain", "operation": "pause",
		"slot": "12", "serial": "ONE", "revision": created["revision"]})
	if err != nil {
		t.Fatal(err)
	}
	add := object{"action": "titanx-add-board", "revision": paused["revision"], "node_id": created["node_id"],
		"serial": "TWO", "slot": number(24), "custom_slot": true}
	reject := func(delta object) {
		t.Helper()
		request := maps.Clone(add)
		maps.Copy(request, delta)
		if _, e := s.Request(ctx, request); e == nil {
			t.Fatal("unsafe addition", delta)
		}
	}
	s.OwnerSetup = false
	reject(nil)
	s.OwnerSetup = true
	for _, slot := range []any{"24", number(-1), number(0), number(12), number(65536)} {
		reject(object{"slot": slot})
	}
	for _, delta := range []object{{"serial": "ONE"}, {"node_id": "other"}, {"custom_slot": "yes"},
		{"revision": created["revision"]}, {"serial": "UNKNOWN"}} {
		reject(delta)
	}
	f.devices[1]["session_active"] = true
	reject(nil)
	delete(f.devices[1], "session_active")
	f.reject = 1
	reject(nil)
	f.reject = 0
	node := str(created["node_id"])
	f.reports = []object{{"deviceCode": node + ":24", "boardSn": "OTHER", "state": "offline"}}
	reject(nil)
	f.reports = []object{{"deviceCode": node + ":8", "boardSn": "TWO", "state": "idle"}}
	reject(nil)
	f.reports = []object{{"deviceCode": "pc-other:24", "boardSn": "OTHER", "state": "idle"}}
	if _, err := s.Request(ctx, add); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Request(ctx, add); !errors.Is(err, changed) {
		t.Fatal("accepted stale retry", err)
	}
	saved, err := s.Request(ctx, object{"action": "titanx-status"})
	if err != nil || !maps.Equal(obj(saved["slots"]), object{"12": "ONE", "24": "TWO"}) ||
		len(pausedSlots(saved)) != 1 || pausedSlots(saved)[0] != "12" || num(saved["next_slot"]) != 1 {
		t.Fatal("changed the occupied slot or lost the selection", err)
	}
}

func TestTitanXUSBHintsRequireCurrentEvidenceAndOwner(t *testing.T) {
	s, f, _ := personalSetup(t)
	adb := object{"current": true, "path": "2-1.10", "state": "verified"}
	serial := object{"current": true, "path": "2-1.2", "state": "identified"}
	f.devices[0]["usb_wiring"] = object{"adb": adb, "serial": serial}
	f.devices[0]["links"] = object{"serial": object{"state": "connected"}}
	check := func(path, kind string) {
		t.Helper()
		boards, err := s.inventory(t.Context())
		if err != nil || str(boards[0]["usb_path"]) != path || str(boards[0]["usb_kind"]) != kind {
			t.Fatal("unexpected USB location", err)
		}
	}
	check("", "")
	s.OwnerSetup = true
	check("2-1.10", "adb")
	adb["current"] = false
	check("2-1.2", "serial")
	serial["path"] = "invalid"
	check("", "")
	serial["path"] = "2-1.2"
	f.devices[0]["alive"] = false
	check("", "")
}
