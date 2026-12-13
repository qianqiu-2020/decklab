//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"decklab/mcp-gateway/internal/stationflash"
	"encoding/base64"
	"maps"
	"sync/atomic"
	"testing"
)

func (f *apiFixture) diskSetup(t *testing.T, flash func(context.Context, string, object, stationflash.EventSink) (object, error)) object {
	t.Helper()
	f.s.config.Flash = func(ctx context.Context, op string, q object, sink stationflash.EventSink) (object, error) {
		switch op {
		case "discover":
			if q["probe"] == true {
				d := testUSB(20, "BOARD-1")
				child(d, "profile")["ram_loader_protocol"] = stationflash.K3RAM
				return singleUSB(d), nil
			}
			return singleUSB(testUSB(20, "")), nil
		}
		return flash(ctx, op, q, sink)
	}
	target := f.discoverOne(t)
	f.call(t, "flash-target", usbParams(target), 200)
	p := usbParams(target)
	maps.Copy(p, object{"kind": "nor-backup", "request_id": randomID(), "serial": "BOARD-1", "binding_revision": 1, "inventory_only": true, "read_system": true})
	return p
}
func diskInventoryFixture() object {
	return object{"ok": true, "storages": []any{object{"id": "nvme:0", "sector_size": 512, "capacity_verified": true, "size": 32 << 20, "partitions": []any{object{"name": "rootfs", "offset": 1 << 20, "size": 128 << 10}}}}, "default_storage": "nvme:0", "priority_source": "eeprom:SSD", "boot_priority_editable": true}
}
func TestDiskInventoryTask(t *testing.T) {
	for _, kind := range []string{"geometry", "versions", "short", "changed", "wrong-profile", "refused"} {
		t.Run(kind, func(t *testing.T) {
			f := apiStation(t, false)
			var loaders, scans, reads atomic.Int32
			p := f.diskSetup(t, func(ctx context.Context, op string, q object, sink stationflash.EventSink) (object, error) {
				if q["mode"] != "partitions" || q["board_serial"] != "BOARD-1" {
					t.Errorf("unexpected request %s", op)
				}
				switch op {
				case "nor-read-profile":
					loaders.Add(1)
					pp := maps.Clone(child(q, "profile"))
					if kind == "wrong-profile" {
						pp["wrong"] = true
					}
					return pp, nil
				case "storage-inventory":
					scans.Add(1)
					return diskInventoryFixture(), nil
				case "storage-metadata":
					reads.Add(1)
					extent := child(q, "storage_read")
					extent["ok"], extent["data_b64"] = true, base64.StdEncoding.EncodeToString(make([]byte, extent["size"].(int64)))
					if kind == "short" {
						extent["data_b64"] = ""
					}
					if kind == "changed" {
						extent["storage_id"] = "nvme:1"
					}
					return extent, nil
				}
				t.Errorf("unexpected operation %s", op)
				return nil, context.Canceled
			})
			if kind == "refused" {
				for k, x := range map[string]any{"binding_revision": 0, "include_versions": 1, "serial": "OTHER", "temporary_snapshot": "false", "read_system": false, "inventory_only": 2, "unsupported": true} {
					v := maps.Clone(p)
					v[k] = x
					want := 400
					if k == "binding_revision" || k == "serial" {
						want = 409
					}
					f.call(t, "task-start", v, want)
				}
				if loaders.Load() != 0 {
					t.Fatal("rejected task dispatched")
				}
				return
			}
			p["include_versions"] = kind != "geometry"
			run := func() string { return text(child(f.call(t, "task-start", p, 202), "task"), "id") }
			id := run()
			row := f.waitJob(t, id)
			if id != run() || loaders.Load() != 1 {
				t.Fatal("duplicate dispatch")
			}
			flash := child(row, "flash")
			if flash["operation"] != "storage-inventory" {
				t.Fatal(flash)
			}
			if kind == "wrong-profile" || kind == "short" || kind == "changed" {
				if row["state"] != "failed" || kind == "wrong-profile" && scans.Load() != 0 || kind != "wrong-profile" && reads.Load() != 1 {
					t.Fatal(row, reads.Load(), scans.Load())
				}
			} else {
				if row["state"] != "completed" || scans.Load() != 1 || kind == "geometry" && reads.Load() != 0 || kind == "versions" && reads.Load() == 0 || child(flash, "storage_inventory")["boot_priority_editable"] != true {
					t.Fatal(row, reads.Load(), scans.Load())
				}
			}
			p["include_versions"] = kind == "geometry"
			f.call(t, "task-start", p, 409)
			if loaders.Load() != 1 {
				t.Fatal("reused request changed parameters")
			}
		})
	}
}

func TestDiskPriority(t *testing.T) {
	for _, kind := range []string{"verified", "unconfirmed", "stale", "mismatch", "invalid"} {
		t.Run(kind, func(t *testing.T) {
			f := apiStation(t, false)
			var writes atomic.Int32
			p := f.diskSetup(t, func(ctx context.Context, op string, q object, sink stationflash.EventSink) (object, error) {
				switch op {
				case "nor-read-profile":
					return child(q, "profile"), nil
				case "storage-inventory":
					return diskInventoryFixture(), nil
				case "boot-priority":
					writes.Add(1)
					if q["board_serial"] != "BOARD-1" || child(q, "boot_priority")["value"] != "MMC" || child(q, "boot_priority")["expected"] != "SSD" {
						t.Error("misdirected action")
					}
					if kind == "unconfirmed" {
						return object{"ok": true, "value": "MMC"}, nil
					}
					return object{"ok": true, "value": "MMC", "changed": true, "priority_source": "eeprom:MMC", "verify_result": "verified", "effective": "next-boot"}, nil
				}
				t.Errorf("unexpected %s", op)
				return nil, context.Canceled
			})
			id := text(child(f.call(t, "task-start", p, 202), "task"), "id")
			if row := f.waitJob(t, id); row["state"] != "completed" {
				t.Fatal(row)
			}
			boot := object{"action": "boot-priority", "id": id, "request_id": randomID(), "serial": "BOARD-1", "target_id": p["target_id"], "target_generation": p["target_generation"], "expected": "SSD", "value": "MMC"}
			reject := 0
			switch kind {
			case "stale":
				boot["expected"] = "USB"
				reject = 409
			case "mismatch":
				boot["serial"] = "BOARD-2"
				reject = 409
			case "invalid":
				boot["value"] = "XX"
				reject = 400
			}
			if reject != 0 {
				f.call(t, "flash-selection", boot, reject)
				if writes.Load() != 0 {
					t.Fatal("rejection wrote to device")
				}
				return
			}
			start := func() string {
				r := f.call(t, "flash-selection", boot, 202)
				if child(r, "change")["request_id"] != boot["request_id"] {
					t.Fatal(r)
				}
				return text(child(r, "task"), "id")
			}
			writeID := start()
			task := f.waitJob(t, writeID)
			if writeID == id || writeID != start() || writes.Load() != 1 {
				t.Fatal("duplicate or missing priority action", task)
			}
			if (task["state"] == "completed") != (kind == "verified") {
				t.Fatal(task)
			}
			boot["request_id"] = randomID()
			f.call(t, "flash-selection", boot, 409)
			if writes.Load() != 1 {
				t.Fatal("stale inventory used twice")
			}
		})
	}
}
