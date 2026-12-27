//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"maps"
	"sync/atomic"
	"testing"

	"decklab/mcp-gateway/internal/stationflash"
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

func TestDiskInventoryFromBootROMRefreshesStreamCapabilities(t *testing.T) {
	for _, scenario := range []string{"ready", "removable", "swapped", "swapped-case", "unknown-cleanup"} {
		t.Run(scenario, func(t *testing.T) {
			f := apiStation(t, false)
			f.s.config.Loaders = loaderFixture(t)
			var prepares, probes, reads atomic.Int32
			removable := scenario == "removable"
			if removable {
				f.s.config.FlashFlags = func(context.Context) map[string]bool {
					return map[string]bool{"removable_media": true, "k3_usb_speed": true}
				}
			}
			loader := func(serial string) object {
				d := testUSB(43, serial)
				relocatedUSBFixture(child(d, "device"))
				if removable {
					d["usb_link_speed"] = 4
				}
				if serial != "" {
					child(d, "profile")["ram_loader_protocol"] = stationflash.K3RAM
				}
				return d
			}
			f.s.config.Flash = func(ctx context.Context, op string, q object, sink stationflash.EventSink) (object, error) {
				switch op {
				case "discover":
					if prepares.Load() == 0 {
						return singleUSB(bootUSB("k3")), nil
					}
					if q["probe"] != true {
						return singleUSB(loader("")), nil
					}
					probes.Add(1)
					switch scenario {
					case "swapped":
						return singleUSB(loader("BOARD-2")), nil
					case "swapped-case":
						return singleUSB(loader("board-1")), nil
					case "unknown-cleanup":
						return nil, &stationflash.Failure{Status: 503, Message: "probe stopped", CleanupUnknown: true}
					}
					return singleUSB(loader("BOARD-1")), nil
				case "nor-read-profile":
					return preparedLoader(q), nil
				case "prepare":
					prepares.Add(1)
					return object{"prepared": true, "final_checked": true, "write_result": "not-started",
						"final_device": child(loader(""), "device"), "final_identity": object{"serialno": "BOARD-1", "eeprom-serial": "BOARD-1"}}, nil
				case "media-inventory":
					reads.Add(1)
					card := object{"id": "usb:2", "kind": "usb", "media_id": fingerprint("usb:2"), "size": int64(8 << 30), "sector_size": 512, "capacity_verified": true}
					return object{"ok": true, "board_serial": q["board_serial"], "target_generation": q["target_generation"], "media": []any{card}}, nil
				case "storage-inventory":
					reads.Add(1)
					return diskInventoryFixture(), nil
				}
				t.Errorf("unexpected operation %s", op)
				return nil, context.Canceled
			}
			initial := f.discoverOne(t)
			db, err := openFixtureRegistry(f.s)
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(bootUSB("k3"))
			_, err = db.Exec("UPDATE flash_targets SET serial='BOARD-1',document=json_patch(document,?) WHERE id=?", string(raw), initial["id"])
			db.Close()
			if err != nil {
				t.Fatal(err)
			}
			p := usbParams(initial)
			maps.Copy(p, object{"kind": "nor-backup", "request_id": randomID(), "serial": "BOARD-1", "binding_revision": 1,
				"temporary_snapshot": true, "inventory_only": true, "read_system": true})
			if removable {
				delete(p, "temporary_snapshot")
				p["removable"] = true
			}
			start := func() string { return text(child(f.call(t, "task-start", p, 202), "task"), "id") }
			id := start()
			task := f.waitJob(t, id)
			if removable && task["state"] != "completed" {
				t.Fatal(task)
			}
			final := f.discoverOne(t)
			query := "flash-capabilities?serial=BOARD-1&target_id=" + text(initial, "id") + "&target_generation="
			f.call(t, query+text(initial, "generation"), nil, 409)
			caps := f.call(t, query+text(final, "generation"), nil, 200)
			flash := child(task, "flash")
			if id != start() || prepares.Load() != 1 || probes.Load() != 1 || reads.Load() != 1 ||
				final["id"] != initial["id"] || final["generation"] == initial["generation"] ||
				child(task, "result")["target_generation"] != final["generation"] || flash["write_result"] != "not-started" {
				t.Fatalf("unexpected handoff or duplicate operation: %v %v", task, final)
			}
			holds, _ := caps["maintenance"].([]any)
			if removable {
				if child(flash, "storage_inventory")["removable"] != true || child(caps, "removable_media")["target_generation"] != final["generation"] ||
					final["usb_link_speed"] != float64(4) || len(holds) != 0 {
					t.Fatal(task, caps)
				}
				return
			}
			if scenario != "ready" {
				if task["state"] != "failed" || flash["storage_inventory"] != nil || caps["supported"] != false ||
					caps["stream_flash_supported"] != false || flash["recovery_required"] != (scenario == "unknown-cleanup") ||
					(len(holds) > 0) != (scenario == "unknown-cleanup") {
					t.Fatal(task, caps)
				}
				return
			}
			if task["state"] != "completed" || child(flash, "storage_inventory")["default_storage"] != "nvme:0" ||
				final["supported"] != true || final["reason"] != "" || final["usb_link_speed"] != float64(3) ||
				caps["supported"] != true || caps["stream_flash_supported"] != true || caps["stream_prepare_only"] != false ||
				caps["storage_inventory_supported"] != true || len(holds) != 0 {
				t.Fatal(task, caps)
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
