//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"context"
	"encoding/json"
	"maps"
	"strings"
	"sync/atomic"
	"testing"

	"decklab/mcp-gateway/internal/stationflash"
)

func TestK1StreamFromBootROM(t *testing.T) {
	for _, scenario := range []string{"auto", "active", "basic", "no-inventory-feature", "no-loader", "wrong-port", "missing-eeprom",
		"physical-basic", "physical-auto", "physical-missing", "physical-changed", "physical-wrong-receipt", "physical-multiple", "physical-nvme", "physical-old",
		"physical-direct", "physical-preview", "physical-preview-paired", "physical-preview-mismatch",
		"physical-nor", "physical-nor-no-flag", "physical-nor-incomplete", "physical-both", "physical-both-changed", "physical-both-incomplete",
		"unverified-loader", "changed-version", "no-disks", "changed-disk", "changed-layout", "changed-eeprom", "wrong-receipt"} {
		t.Run(scenario, func(t *testing.T) {
			f := apiStation(t, false)
			extended := scenario != "basic" && scenario != "physical-basic"
			physical := strings.HasPrefix(scenario, "physical-")
			norOnly := strings.HasPrefix(scenario, "physical-nor")
			both := strings.HasPrefix(scenario, "physical-both")
			norFlag := physical && extended && scenario != "physical-nor-no-flag"
			media := []string{"system"}
			local := strings.HasPrefix(scenario, "physical-preview")
			want := "active"
			if physical {
				want = "mmc:2"
				if norOnly {
					want, media = "auto", []string{"nor"}
				} else if both {
					media = append(media, "nor")
				}
				if scenario == "physical-nvme" || local {
					want = "nvme:0"
				}
			}
			if scenario != "no-loader" {
				f.s.config.Loaders = loaderFixture(t)
			}
			f.s.config.FlashFlags = func(context.Context) map[string]bool {
				return map[string]bool{"k1_disk_inventory": scenario != "no-inventory-feature", "k1_disk_write": physical, "stream_flash_v2": extended, "k1_stream_nor": norFlag}
			}
			rom := bootUSB("k1")
			rom["chip"] = "k1"
			listCount := int32(2)
			if norOnly {
				listCount = 0
			}
			if scenario == "physical-direct" {
				listCount = 1
				rom = k1DiskUSB()
				delete(rom, "inspection")
				rom["serial_source"] = "eeprom"
				id := child(rom, "identity")
				id["eeprom-serial"], id["version-bootloader"] = "BOARD-1", stationflash.K1DiskVersion
				child(rom, "profile")["identity"] = id
			}
			var loads, lists, writes atomic.Int32
			const source = "https://images.example.test/k1/system.tar.gz"
			f.s.config.Flash = func(ctx context.Context, op string, q object, sink stationflash.EventSink) (object, error) {
				switch op {
				case "discover":
					if loads.Load() == 0 {
						return singleUSB(rom), nil
					}
					if q["probe"] != true {
						return singleUSB(testUSB(43, "")), nil
					}
					d := k1DiskUSB()
					delete(d, "inspection")
					d["serial_source"] = "eeprom"
					id := child(d, "identity")
					id["eeprom-serial"] = "BOARD-1"
					if physical && scenario != "physical-old" {
						id["version-bootloader"] = stationflash.K1DiskVersion
					}
					if scenario == "changed-version" {
						id["version-bootloader"] = "U-Boot 2022.11-decklab-k1-nor"
					}
					if scenario == "changed-eeprom" && lists.Load() != 0 {
						id["eeprom-serial"] = "BOARD-2"
					}
					child(d, "profile")["identity"] = id
					return singleUSB(d), nil
				case "nor-read-profile":
					if child(q, "boot_materials")["protocol"] != stationflash.K1NOR || q["artifact_id"] != nil {
						t.Error("expected only the built-in K1 inventory loader")
					}
					return preparedLoader(q), nil
				case "prepare":
					if loads.Add(1) != 1 || child(q, "profile")["ram_loader_protocol"] != stationflash.K1NOR || q["mode"] != "partitions" {
						t.Error("wrong loader or repeated handoff")
					}
					device := child(testUSB(43, ""), "device")
					if scenario == "wrong-port" {
						device["port_path"] = []int{1, 2, 9}
					}
					id := child(k1DiskUSB(), "identity")
					if physical && scenario != "physical-old" {
						id["version-bootloader"] = stationflash.K1DiskVersion
					}
					if scenario != "missing-eeprom" {
						id["eeprom-serial"] = "BOARD-1"
					}
					return object{"prepared": true, "final_checked": scenario != "unverified-loader", "write_result": "not-started",
						"final_device": device, "final_identity": id}, nil
				case "storage-inventory":
					if q["board_serial"] != "BOARD-1" || q["mode"] != "partitions" || child(child(q, "profile"), "identity")["serialno"] != "BOARD-1" {
						t.Error("disk list was not bound to the verified board")
					}
					disk := object{"id": "mmc:2", "media_type": "emmc", "state": "ready", "read_only": true,
						"sector_size": 512, "size": int64(32 << 30), "capacity_verified": false, "capacity_source": "mmc-info",
						"partitions": []any{object{"name": "ESP", "offset": 1 << 20, "size": 16 << 20}}}
					if physical {
						disk["capacity_source"], disk["capacity_verified"] = "block-count", true
					}
					if lists.Add(1) == 2 {
						switch scenario {
						case "changed-disk", "physical-changed", "physical-both-changed":
							disk["size"] = int64(64 << 30)
						case "changed-layout":
							disk["partitions"] = []any{object{"name": "ESP", "offset": 2 << 20, "size": 16 << 20}}
						}
					}
					disks := []any{disk}
					if scenario == "physical-multiple" || scenario == "physical-nvme" || local {
						second := maps.Clone(disk)
						second["id"], second["media_type"] = "nvme:0", "nvme"
						disks = append(disks, second)
					}
					if scenario == "no-disks" {
						disks = []any{}
					}
					return object{"read_only": true, "full_backup": false, "inventory_scope": "physical", "default_storage": "", "storages": disks}, nil
				case "prepare-image", "image-plan", "check-plan":
					if !local {
						t.Errorf("unexpected image operation %s", op)
					}
					return physicalImageFixture(t, op, q, want, scenario == "physical-preview-mismatch")
				case "execute":
					plan := child(q, "plan")
					disk := want
					if writes.Add(1) == 1 && scenario == "physical-preview-paired" {
						disk = "" // The firmware step does not target the system disk.
					}
					if !local || q["board_serial"] != "BOARD-1" || text(plan, "physical_storage") != disk || text(child(q, "profile"), "system_storage") != disk {
						t.Error("wrong K1 component or disk")
					}
					n := child(plan, "artifact")["size"]
					return object{"ok": true, "write_result": "completed", "verify_result": "verified", "written_bytes": n, "verified_bytes": n}, nil
				case "stream-flash":
					if writes.Add(1) != 1 || lists.Load() != listCount || q["chip_family"] != "k1" || q["system_storage"] != want || physical && q["board_serial"] != "BOARD-1" ||
						q["source_url"] != source || q["reset_after"] != false || (q["verify_archive"] == true) != extended || q["tuning"] != nil {
						t.Errorf("unexpected stream parameters: %v", q)
					}
					disk := want
					if scenario == "physical-wrong-receipt" {
						disk = "active"
					}
					if scenario == "wrong-receipt" {
						disk = "mmc:2"
					}
					result := object{"ok": true, "system_disk": disk, "write_result": "completed", "verify_result": "archive-sha256"}
					if norOnly || both {
						check, _ := json.Marshal(q["media"])
						expected, _ := json.Marshal(media)
						if string(check) != string(expected) {
							t.Errorf("wrong media: %s", check)
						}
						written := object{"nor": object{"target": "nor0", "partition_table": "partition_nor.json", "writes": []any{object{"partition": "fsbl"}}}}
						if both {
							written["system"] = object{"target": disk, "partition_table": "partition_universal.json", "writes": []any{object{"partition": "rootfs"}}}
						} else {
							delete(result, "system_disk")
						}
						if strings.HasSuffix(scenario, "-incomplete") {
							delete(written, "nor")
						}
						result["media_written"] = written
					}
					return result, nil
				}
				t.Errorf("unexpected call %s", op)
				return nil, context.Canceled
			}
			d := f.discoverOne(t)
			db, err := openFixtureRegistry(f.s)
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(rom)
			_, err = db.Exec("UPDATE flash_targets SET serial='BOARD-1',document=json_patch(document,?) WHERE id=?", string(raw), d["id"])
			db.Close()
			if err != nil {
				t.Fatal(err)
			}
			p := usbParams(d)
			caps := f.call(t, "flash-capabilities?serial=BOARD-1&target_id="+text(d, "id")+"&target_generation="+text(d, "generation"), nil, 200)
			if local {
				file := f.stageNamed(t, "image.img", []byte("sealed"))
				maps.Copy(p, object{"request_id": randomID(), "serial": "BOARD-1", "binding_revision": 1, "artifact_id": file["id"], "mode": "full", "target_storage": want, "verify": "required"})
				if scenario == "physical-preview-paired" {
					p["firmware_artifact_id"] = f.stageNamed(t, "firmware.img", []byte("firmware"))["id"]
				}
				row := f.waitJob(t, text(child(f.call(t, "flash-plan", p, 202), "task"), "id"))
				plan := child(child(row, "result"), "plan")
				if loads.Load() != 1 || lists.Load() != 1 || writes.Load() != 0 || row["state"] == "completed" && plan["physical_storage"] != want ||
					(scenario != "physical-preview-mismatch" && row["state"] != "completed") ||
					(scenario == "physical-preview-paired" && plan["image_type"] != "bundle") ||
					(scenario == "physical-preview-mismatch" && (row["state"] != "failed" || plan != nil)) {
					t.Fatalf("K1 preview loads=%d reads=%d writes=%d row=%v", loads.Load(), lists.Load(), writes.Load(), row)
				}
				if row["state"] == "completed" {
					submit := object{"kind": "flash", "plan_id": plan["plan_id"], "target_id": plan["target_id"], "target_generation": plan["target_generation"], "binding_revision": 1, "request_id": randomID()}
					task := f.waitJob(t, text(child(f.call(t, "task-start", submit, 202), "task"), "id"))
					count := int32(1)
					if scenario == "physical-preview-paired" {
						count++
					}
					if writes.Load() != count || task["state"] != "completed" {
						t.Fatalf("K1 selected disk execution: %d calls, %v", writes.Load(), task)
					}
				}
				return
			}
			maps.Copy(p, object{"serial": "BOARD-1", "prepare_only": true, "binding_revision": 1, "request_id": randomID(),
				"url": source, "reset_after": false, "verify_archive": extended})
			if scenario == "physical-direct" {
				delete(p, "prepare_only")
				delete(p, "binding_revision")
				p["system_storage"] = want
				row := f.waitJob(t, text(child(f.call(t, "flash-stream", p, 202), "task"), "id"))
				if caps["k1_disk_write"] != true || row["state"] != "completed" || child(row, "result")["system_disk"] != want || loads.Load() != 0 || writes.Load() != 1 {
					t.Fatalf("direct K1 disk selection: %v", row)
				}
				return
			}
			if scenario == "active" {
				p["system_storage"] = "active"
			}
			if physical && scenario != "physical-auto" && scenario != "physical-multiple" {
				p["system_storage"] = want
				if scenario == "physical-missing" {
					p["system_storage"] = "mmc:1"
				}
			}
			if norOnly || both {
				p["media"] = media
				if norOnly {
					delete(p, "system_storage")
				}
				if both {
					bad := maps.Clone(p)
					bad["system_storage"] = "active"
					f.call(t, "flash-stream", bad, 409)
				}
				if (caps["stream_nor_supported"] == true) != norFlag {
					t.Fatalf("wrong NOR capability: %v", caps)
				}
				if !norFlag {
					f.call(t, "flash-stream", p, 409)
					if loads.Load() != 0 || writes.Load() != 0 {
						t.Fatal("old executor accepted NOR")
					}
					return
				}
			}
			if scenario == "no-loader" || scenario == "no-inventory-feature" {
				if caps["stream_flash_supported"] == true || caps["stream_prepare_only"] == true {
					t.Fatal("K1 BootROM preparation offered without the required components")
				}
				f.call(t, "flash-stream", p, 409)
				if loads.Load() != 0 || writes.Load() != 0 {
					t.Fatal("unsupported preparation reached the executor")
				}
				return
			}
			if caps["stream_prepare_only"] != true || (caps["stream_active_only"] == true) == physical || (caps["k1_disk_write"] == true) != physical || caps["stream_flash_supported"] != true {
				t.Fatalf("missing K1 BootROM preparation capability: %v", caps)
			}
			run := func(m object) string { return text(child(f.call(t, "flash-stream", m, 202), "task"), "id") }
			if scenario == "auto" {
				direct := maps.Clone(p)
				delete(direct, "prepare_only")
				delete(direct, "binding_revision")
				if refusal := f.call(t, "flash-stream", direct, 409); refusal["code"] != "stream-prepare-required" || refusal["target_generation"] != p["target_generation"] {
					t.Fatal(refusal)
				}
				for _, choice := range []object{{"system_storage": "mmc:2"}, {"media": []string{"nor"}}, {"media": []string{"system", "nor"}}} {
					bad := maps.Clone(p)
					maps.Copy(bad, choice)
					f.call(t, "flash-stream", bad, 409)
				}
			}
			id := run(p)
			task := f.waitJob(t, id)
			result := child(task, "result")
			sealed := child(result, "stream_preparation")
			if loads.Load() != 1 || writes.Load() != 0 || result["write_result"] != "not-started" || run(p) != id {
				t.Fatalf("preparation did not remain a single read-only operation: %v", task)
			}
			switch scenario {
			case "wrong-port", "missing-eeprom", "unverified-loader", "changed-version", "no-disks", "physical-multiple", "physical-missing", "physical-old":
				if task["state"] != "failed" || sealed != nil {
					t.Fatalf("unsafe or incomplete preparation succeeded: %v", task)
				}
				return
			}
			details := child(task, "flash")
			disks := child(details, "storage_inventory")
			actualMedia, _ := json.Marshal(sealed["media"])
			expectedMedia, _ := json.Marshal(media)
			if task["state"] != "completed" || string(actualMedia) != string(expectedMedia) || sealed["system_storage"] != want ||
				physical && (details["prepared_k1_disk_loader"] != true || !norOnly && details["prepared_system_storage"] != want) ||
				details["bootrom_chip"] != "k1" || details["prepared_loader_observed"] != true ||
				details["request_serial"] != sealed["serial"] || details["target_id"] != sealed["target_id"] ||
				sealed["target_generation"] != details["prepared_target_generation"] || sealed["target_generation"] == p["target_generation"] ||
				norOnly && (lists.Load() != 0 || disks != nil || details["prepared_system_storage"] != nil) ||
				!norOnly && (lists.Load() != 1 || disks["inventory_scope"] != "physical" || disks["default_storage"] != "") {
				t.Fatalf("preparation lost its independent inventory or logical target: %v", task)
			}
			delete(p, "prepare_only")
			delete(p, "binding_revision")
			p["request_id"], p["prepared_stream_from"], p["target_generation"], p["system_storage"] = randomID(), id, sealed["target_generation"], want
			if norOnly || both {
				bad := maps.Clone(p)
				bad["media"] = []string{"system"}
				f.call(t, "flash-stream", bad, 409)
			}
			if scenario == "auto" || scenario == "physical-nvme" {
				for k, v := range (object{"system_storage": "auto", "url": source + "?different", "reset_after": true, "target_generation": d["generation"], "prepared_stream_from": randomID()}) {
					bad := maps.Clone(p)
					bad[k] = v
					f.call(t, "flash-stream", bad, 409)
				}
				bad := maps.Clone(p)
				if physical {
					bad["system_storage"] = "mmc:2"
					f.call(t, "flash-stream", bad, 409)
					bad = maps.Clone(p)
				}
				delete(bad, "prepared_stream_from")
				f.call(t, "flash-stream", bad, 409)
			}
			write := run(p)
			done := f.waitJob(t, write)
			if run(p) != write || loads.Load() != 1 {
				t.Fatal("confirmation replay changed task or reloaded the board")
			}
			switch scenario {
			case "changed-disk", "changed-layout", "changed-eeprom", "physical-changed", "physical-both-changed":
				if done["state"] != "failed" || writes.Load() != 0 || child(done, "result")["write_result"] != "not-started" {
					t.Fatalf("changed attachment reached a write: %v", done)
				}
			case "wrong-receipt", "physical-wrong-receipt", "physical-nor-incomplete", "physical-both-incomplete":
				if done["state"] != "failed" || writes.Load() != 1 || child(done, "result")["write_result"] != "partial-or-unknown" {
					t.Fatalf("accepted wrong disk receipt: %v", done)
				}
			default:
				if done["state"] != "completed" || writes.Load() != 1 || !norOnly && child(done, "result")["system_disk"] != want ||
					norOnly && child(done, "result")["system_disk"] != nil {
					t.Fatalf("unexpected confirmation: %v", done)
				}
				p["request_id"] = randomID()
				f.call(t, "flash-stream", p, 409)
			}
		})
	}
}

func physicalImageFixture(t *testing.T, op string, q object, want string, mismatch bool) (object, error) {
	t.Helper()
	result, err := imageFixture(t, op, q)
	if err != nil || op == "prepare-image" {
		return result, err
	}
	name := child(q, "artifact")["name"]
	firmware := name == "firmware.img" || name == "firmware.zip"
	if firmware && q["target_storage"] != nil || !firmware && q["target_storage"] != want || q["board_serial"] != "BOARD-1" || q["mode"] != "full" || q["boot_materials"] != nil {
		t.Error("lost live disk selection")
	}
	plan := child(result, "plan")
	if firmware {
		if op == "image-plan" {
			profile := maps.Clone(child(q, "profile"))
			profile["storages"] = []any{object{"id": "active", "label": "MTD (NOR firmware package)", "layout_source": "spacemit-nor",
				"size_getvar": "mtd-size", "sector_size": 512, "partitions": nil, "package_tables": []string{"partition_nor.json"}, "layout_target": "mtd", "sparse": false}}
			result["execution_profile"] = profile
		} else {
			w := plan["writes"].([]any)[0].(object)
			w["storage"], w["partition"] = "active", "uboot"
		}
		return result, nil
	}
	plan["target_storage"] = want
	if op == "image-plan" {
		profile := maps.Clone(child(q, "profile"))
		disk := maps.Clone(profile["storages"].([]any)[0].(object))
		disk["layout_target"], disk["package_tables"], disk["sparse"] = "gpt", []any{"partition_universal.json"}, true
		profile["system_storage"], profile["storages"] = want, []any{disk}
		result["execution_profile"] = profile
	} else {
		plan["physical_storage"] = want
		plan["catalogue"] = []any{object{"format": "gpt", "selected": true}}
		result["inspection"] = object{"storages": []any{object{"id": "active", "physical_device": want}}}
		plan["writes"].([]any)[0].(object)["storage"] = "active"
		if mismatch {
			plan["physical_storage"] = "mmc:2"
		}
	}
	return result, nil
}
