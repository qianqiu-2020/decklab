//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"context"
	"encoding/json"
	"maps"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationflash"
)

func k1DiskUSB() object {
	d := testUSB(43, "BOARD-1")
	d["chip"], d["serial_source"] = "k1", "fastboot"
	profile := child(d, "profile")
	profile["chip_family"] = "k1"
	profile["storages"] = []any{object{"id": "active", "label": "Active storage", "layout_source": "spacemit-gpt",
		"size_getvar": "__decklab_gpt_capacity", "sector_size": 512, "partitions": []any{}, "sparse": true}}
	d["identity"] = object{"serialno": "BOARD-1", "version-IC": "SPA3607", "version-bootloader": "U-Boot 2022.10-decklab-k1-nor"}
	d["inspection"] = object{"storages": []any{object{"id": "active", "capacity_verified": false, "size": int64(128 << 30),
		"sector_size": 512, "capacity_source": "gpt-header", "layout_source_digest": strings.Repeat("a", 64),
		"partitions": []any{object{"name": "ESP", "offset": 1 << 20, "size": 260 << 20}, object{"name": "rootfs", "offset": 261 << 20, "size": 1 << 30}}}}}
	return d
}

func TestK1DiskInventory(t *testing.T) {
	for _, scenario := range []string{"bootrom", "running", "no-gpt", "wrong-chip", "wrong-serial", "wrong-version",
		"usb-changed", "same-enumeration", "wrong-port", "unverified", "missing-eeprom", "failed-probe", "cancel", "running-no-gpt",
		"list", "running-list", "running-list-blank", "running-list-failure", "running-list-replaced",
		"list-no-live-eeprom", "running-list-no-live-eeprom", "list-changed-eeprom"} {
		t.Run(scenario, func(t *testing.T) {
			f := apiStation(t, false)
			rom := !strings.HasPrefix(scenario, "running")
			if rom {
				f.s.config.Loaders = loaderFixture(t)
			}
			physical := strings.Contains(scenario, "list")
			f.s.config.FlashFlags = func(context.Context) map[string]bool {
				return map[string]bool{"k1_disk_inventory": physical || scenario == "running"}
			}
			var prepares, probes, lists atomic.Int32
			reading := make(chan struct{})
			f.s.config.Flash = func(ctx context.Context, op string, q object, sink stationflash.EventSink) (object, error) {
				switch op {
				case "discover":
					if rom && prepares.Load() == 0 {
						return singleUSB(bootUSB("k1")), nil
					}
					if q["probe"] != true {
						return singleUSB(testUSB(43, "")), nil
					}
					probes.Add(1)
					d := k1DiskUSB()
					if physical {
						delete(d, "inspection")
						if !strings.HasSuffix(scenario, "-no-live-eeprom") {
							d["serial_source"] = "eeprom"
							child(d, "identity")["eeprom-serial"] = "BOARD-1"
						}
					}
					switch scenario {
					case "list-changed-eeprom":
						child(d, "identity")["eeprom-serial"] = "BOARD-2"
					case "cancel":
						close(reading)
						<-ctx.Done()
						return nil, ctx.Err()
					case "no-gpt", "running-no-gpt", "running-list-blank":
						delete(d, "inspection")
						d["reason"] = "live-gpt-unavailable"
					case "wrong-chip":
						child(d, "profile")["chip_family"] = "k3"
					case "wrong-serial":
						child(d, "identity")["serialno"] = "BOARD-2"
					case "wrong-version":
						child(d, "identity")["version-bootloader"] = "U-Boot 2022.11-decklab-k1-nor"
					case "usb-changed":
						child(d, "device")["usb_address"] = 44
					case "failed-probe":
						return nil, &stationflash.Failure{Status: 503, Message: "probe failed", CleanupUnknown: true}
					case "running", "running-list-replaced":
						child(d, "identity")["version-bootloader"] = "U-Boot 2022.10"
					}
					return singleUSB(d), nil
				case "storage-inventory":
					if strings.Contains(scenario, "eeprom") {
						t.Error("disk query attempted without a fresh matching EEPROM")
					}
					lists.Add(1)
					profile := child(q, "profile")
					identity := child(profile, "identity")
					stores, _ := profile["storages"].([]any)
					if len(stores) != 1 || usbNumber(stores[0].(object), "sector_size") != 512 {
						t.Errorf("missing loader storage geometry in disk query: %v", stores)
					}
					if !physical || scenario == "running-list-replaced" || q["board_serial"] != "BOARD-1" || identity["serialno"] != "BOARD-1" ||
						identity["version-bootloader"] != "U-Boot 2022.10-decklab-k1-nor" || q["mode"] != "partitions" || q["artifact"] != nil {
						t.Errorf("disk query did not match the verified K1 loader: %v", q)
					}
					if scenario == "running-list-failure" {
						return nil, &stationflash.Failure{Status: 502, Message: "K1 disk inventory interrupted"}
					}
					return object{"read_only": true, "full_backup": false, "inventory_scope": "physical", "default_storage": "", "storages": []any{
						object{"id": "mmc:2", "media_type": "emmc", "state": "ready", "read_only": true, "sector_size": 512, "size": int64(32 << 30),
							"capacity_verified": false, "capacity_source": "mmc-info", "partitions": []any{object{"name": "ESP", "offset": 1 << 20, "size": 16 << 20}}},
						object{"id": "nvme:0", "media_type": "nvme", "state": "layout-unavailable", "read_only": true, "sector_size": 4096, "size": int64(128 << 30),
							"capacity_verified": true, "capacity_source": "block-count", "partitions": []any{}},
					}}, nil
				case "nor-read-profile":
					if !rom || child(q, "boot_materials")["protocol"] != stationflash.K1NOR || q["artifact_id"] != nil {
						t.Errorf("wrong loader request")
					}
					return preparedLoader(q), nil
				case "prepare":
					if prepares.Add(1) != 1 || !rom || child(q, "profile")["ram_loader_protocol"] != stationflash.K1NOR || q["mode"] != "partitions" {
						t.Errorf("unexpected RAM loader preparation")
					}
					identity := child(k1DiskUSB(), "identity")
					if scenario != "missing-eeprom" {
						identity["eeprom-serial"] = "BOARD-1"
					}
					address := 43
					if scenario == "same-enumeration" {
						address = 42
					}
					device := child(testUSB(address, ""), "device")
					if scenario == "wrong-port" {
						device["port_path"] = []int{1, 2, 9}
					}
					return object{"prepared": true, "final_checked": scenario != "unverified", "write_result": "not-started",
						"final_device": device, "final_identity": identity}, nil
				default:
					t.Errorf("unexpected executor operation %s", op)
					return nil, context.Canceled
				}
			}
			initial := f.discoverOne(t)
			// An earlier layout must never satisfy this read.
			doc := k1DiskUSB()
			if scenario == "running" {
				child(doc, "identity")["version-bootloader"] = "U-Boot 2022.10"
			}
			if rom {
				doc = bootUSB("k1")
				doc["chip"] = "k1"
			}
			doc["inspection"] = object{"storages": []any{object{"id": "cached"}}}
			db, err := openFixtureRegistry(f.s)
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(doc)
			_, err = db.Exec("UPDATE flash_targets SET serial='BOARD-1',document=json_patch(document,?) WHERE id=?", string(raw), initial["id"])
			db.Close()
			if err != nil {
				t.Fatal(err)
			}
			query := "flash-capabilities?serial=BOARD-1&target_id=" + text(initial, "id") + "&target_generation="
			caps := f.call(t, query+text(initial, "generation"), nil, 200)
			if (caps["storage_inventory_scope"] == "physical") != physical {
				t.Fatal(caps["storage_inventory_scope"])
			}
			if caps["storage_inventory_supported"] != true || caps["storage_inventory_versions_supported"] != false || caps["nor_workspace_supported"] != rom {
				t.Fatal(caps)
			}
			p := usbParams(initial)
			maps.Copy(p, object{"kind": "nor-backup", "request_id": randomID(), "binding_revision": 1, "serial": "BOARD-1", "read_system": true, "inventory_only": true, "include_versions": true})
			for _, key := range []string{"serial", "target_generation"} {
				stale := maps.Clone(p)
				stale[key] = randomID()
				f.call(t, "task-start", stale, 409)
			}
			full := maps.Clone(p)
			delete(full, "inventory_only")
			delete(full, "include_versions")
			f.call(t, "task-start", full, 409)
			if prepares.Load() != 0 || probes.Load() != 0 {
				t.Fatal("rejected request touched the board")
			}
			run := func() string { return text(child(f.call(t, "task-start", p, 202), "task"), "id") }
			id := run()
			if scenario == "cancel" {
				select {
				case <-reading:
				case <-time.After(3 * time.Second):
					t.Fatal("GPT inspection did not start")
				}
				f.call(t, "task-cancel", object{"id": id}, 200)
			}
			task := f.waitJob(t, id)
			flash, result := child(task, "flash"), child(task, "result")
			if id != run() || (prepares.Load() == 1) != rom || probes.Load() > 1 || flash["write_result"] != "not-started" || flash["operation"] != "storage-inventory" {
				t.Fatalf("wrong dispatch or result: %d %d %v", prepares.Load(), probes.Load(), task)
			}
			if scenario != "bootrom" && scenario != "running" && scenario != "list" && scenario != "running-list" && scenario != "running-list-blank" {
				state := "failed"
				if scenario == "cancel" {
					state = "cancelled"
				}
				if task["state"] != state || result["storage_inventory"] != nil || flash["storage_inventory"] != nil ||
					flash["recovery_required"] != (scenario == "failed-probe") {
					t.Fatal(task)
				}
				if scenario == "cancel" {
					caps := f.call(t, query+text(result, "target_generation"), nil, 200)
					if holds, _ := caps["maintenance"].([]any); len(holds) != 0 {
						t.Fatal("cancelled inspection retained USB holds")
					}
				}
				if scenario == "running-no-gpt" || strings.HasPrefix(scenario, "running-list-") {
					after := f.call(t, query+text(result, "target_generation"), nil, 200)
					if len(after["storages"].([]any)) != 0 || after["storage_inventory_supported"] != true {
						t.Fatal("a failed refresh retained the old GPT or prevented retry", after)
					}
				}
				return
			}
			inv := child(result, "storage_inventory")
			if task["state"] != "completed" || probes.Load() != 1 || inv["full_backup"] != false ||
				inv["boot_priority_editable"] != false || inv["versions_supported"] != false || inv["read_only"] != true {
				t.Fatal(task)
			}
			disk := inv["storages"].([]any)[0].(object)
			if physical {
				if lists.Load() != 1 || inv["default_storage"] != "" || inv["inventory_scope"] != "physical" || disk["id"] != "mmc:2" ||
					disk["media_type"] != "emmc" || disk["partitions"].([]any)[0].(object)["name"] != "ESP" || inv["storages"].([]any)[1].(object)["id"] != "nvme:0" {
					t.Fatal(inv)
				}
			} else if lists.Load() != 0 || inv["default_storage"] != "active" || disk["id"] != "active" || disk["capacity_verified"] != false || disk["capacity_source"] != "gpt-header" || disk["physical_device"] != nil ||
				disk["partitions"].([]any)[1].(object)["name"] != "rootfs" {
				t.Fatal(disk)
			}
			gen := text(result, "target_generation")
			if (gen != initial["generation"]) != rom || gen == "" {
				t.Fatal(result)
			}
			if rom {
				f.call(t, query+text(initial, "generation"), nil, 409)
			}
			after := f.call(t, query+gen, nil, 200)
			holds, _ := after["maintenance"].([]any)
			if after["storage_inventory_supported"] != true || after["nor_workspace_supported"] != false || len(holds) != 0 {
				t.Fatal(after)
			}
			stores := after["storages"].([]any)
			if len(stores) != len(inv["storages"].([]any)) || stores[0].(object)["id"] != disk["id"] || stores[0].(object)["layout_source_digest"] != disk["layout_source_digest"] || after["readback_supported"] != false {
				t.Fatal("capabilities must match the newly read disk", after)
			}
		})
	}
}
