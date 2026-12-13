//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"decklab/mcp-gateway/internal/stationflash"
	"maps"
	"sync/atomic"
	"testing"
)

func TestCalibrationJournal(t *testing.T) {
	for _, tc := range []string{"read", "write", "invalid-board", "different-disk", "missing-write", "malformed"} {
		t.Run(tc, func(t *testing.T) {
			f := apiStation(t, false)
			write := tc == "write" || tc == "missing-write"
			var calls atomic.Int32
			m := f.diskSetup(t, func(ctx context.Context, op string, q object, sink stationflash.EventSink) (object, error) {
				if op != "calibrate" || q["measure_write"] != write || q["system_storage"] != "mmc:0" || stationflash.PhysicalPort(child(q, "device")) != "1-2-3" {
					t.Errorf("unexpected measurement %s %v", op, q)
				}
				calls.Add(1)
				if e := sink(object{"event": "phase", "phase": "calibrating"}); e != nil {
					return nil, e
				}
				result := object{"ok": true, "identity": object{"eeprom-serial": "BOARD-1"}, "system_disk": "mmc:0", "tuning": object{"codec": "gzip", "usb_bps": 240000, "write_bps": 15000}, "predicted": object{"write_measured": write}}
				switch tc {
				case "invalid-board":
					child(result, "identity")["eeprom-serial"] = "OTHER"
				case "different-disk":
					result["system_disk"] = "mmc:1"
				case "missing-write":
					child(result, "predicted")["write_measured"] = false
				case "malformed":
					result["tuning"] = nil
				}
				return result, nil
			})
			for _, k := range []string{"kind", "binding_revision", "inventory_only", "read_system"} {
				delete(m, k)
			}
			m["system_storage"] = "mmc:0"
			if write {
				m["measure_write"] = true
			}
			for k, v := range (object{"action": "renew", "measure_write": "true", "system_storage": "active", "binding_revision": 1}) {
				bad := maps.Clone(m)
				bad[k] = v
				f.call(t, "flash-calibrate", bad, 400)
			}
			start := func() string { return text(child(f.call(t, "flash-calibrate", m, 202), "task"), "id") }
			id := start()
			task := f.waitJob(t, id)
			if start() != id || calls.Load() != 1 {
				t.Fatal("measurement replayed")
			}
			conflict := maps.Clone(m)
			conflict["system_storage"] = "auto"
			f.call(t, "flash-calibrate", conflict, 409)
			ok := tc == "write" || tc == "read"
			if (task["state"] == "completed") != ok {
				t.Fatal(task)
			}
			cfg := f.s.tuning.Find(f.s.flashRoot(), object{"port_path": []int{1, 2, 3}})
			if (cfg != nil) != ok {
				t.Fatal(cfg)
			}
			if ok {
				if cfg["scope"] != "port" || cfg["board_serial"] != "BOARD-1" {
					t.Fatal(cfg)
				}
				m["action"] = "forget"
				if resp := f.call(t, "flash-calibrate", m, 200); resp["configuration"] != nil || calls.Load() != 1 {
					t.Fatal(resp)
				}
			} else if write && child(task, "flash")["write_result"] != "partial-or-unknown" {
				t.Fatal(task)
			}
		})
	}
}
