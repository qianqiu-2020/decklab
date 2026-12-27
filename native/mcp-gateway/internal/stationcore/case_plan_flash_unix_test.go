//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationapi"
	"decklab/mcp-gateway/internal/stationflash"
)

// Exercise the actual controller and USB journals with two PTYs and a
// simulated executor. No process starts an ADB server or enumerates host USB.
func TestCasePlanFlash(t *testing.T) {
	for _, family := range []string{"k3", "k1"} {
		for _, mode := range []string{"system", "paired", "bootrom", "bootrom-paired", "system-error", "no-reset", "changed", "uncertain", "old", "cancel-during-write",
			"skip-system", "skip-paired", "skip-bootrom-paired", "skip-selected", "skip-receipt", "ec-selected", "ec-not-applicable"} {
			t.Run(family+"/"+mode, func(t *testing.T) {
				f := apiStation(t, false)
				f.mockADBTools(t)
				control, _ := f.resetFixture(t, "serial")
				_, web, secret, _ := taskWeb(t, f)
				client, err := stationapi.Local(web.URL)
				if err != nil {
					t.Fatal(err)
				}
				s := client.Session("Bearer "+secret, "web", "mcpc-0123456789abcdef")
				board := stationapi.Attachment{Serial: f.a.serial(), Connection: f.a.id, Key: f.a.key()}
				// A reset acknowledgement is not evidence that the new OS is
				// up. Bring back the mock ADB only after reset and verify a
				// separate OS check, including the first unsuccessful attempt.
				var reset atomic.Bool
				var bootProbes atomic.Int32
				command := new(recipeCommand)
				adb := new(simulatedCommand).client()
				listing := adb.Listing
				adb.Listing = func(ctx context.Context) (string, error) {
					if !reset.Load() || bootProbes.Add(1) == 1 {
						return "", nil
					}
					return listing(ctx)
				}
				adb.Prepare = func(context.Context, stationadb.Device) (stationadb.Channel, error) { return command, nil }
				f.s.config.ADB = adb
				var armed, loaded atomic.Bool
				skip := strings.HasPrefix(mode, "skip-")
				fromROM := strings.Contains(mode, "bootrom")
				paired := mode == "paired" || mode == "bootrom-paired" || mode == "system-error" ||
					skip && mode != "skip-system" || strings.HasPrefix(mode, "ec-")
				f.s.config.Loaders = loaderFixture(t)
				var writes atomic.Int32
				writing, resume := make(chan struct{}), make(chan struct{})
				f.s.config.FlashFlags = func(context.Context) map[string]bool {
					return map[string]bool{"k1_disk_inventory": true, "k1_disk_write": mode != "old", "custom_fastboot_sequence": true, "eeprom_identity": true}
				}
				storage, media := "mmc:2", "emmc"
				if family == "k3" && skip {
					storage, media = "scsi:0", "ufs"
				}
				f.s.config.Flash = func(ctx context.Context, op string, q object, sink stationflash.EventSink) (object, error) {
					switch op {
					case "discover":
						if !armed.Load() {
							return object{"devices": []any{}}, nil
						}
						if fromROM && !loaded.Load() {
							d := bootUSB(family)
							d["chip"] = family
							if token := text(q, "link_token"); token != "" {
								f.v.feed(t, "decklab-link-"+token+"\n")
								d["link_sent"] = true
							}
							return singleUSB(d), nil
						}
						if q["probe"] != true {
							return singleUSB(testUSB(43, "")), nil
						}
						d := testUSB(43, "BOARD-1")
						if family == "k1" {
							d = k1DiskUSB()
							delete(d, "inspection")
							d["serial_source"] = "eeprom"
							id := child(d, "identity")
							id["eeprom-serial"], id["version-bootloader"] = "BOARD-1", stationflash.K1DiskVersion
							child(d, "profile")["identity"] = id
						} else {
							child(d, "profile")["ram_loader_protocol"] = stationflash.K3RAM
							child(d, "profile")["storages"].([]any)[0].(object)["sparse"] = true
						}
						if mode == "old" && family == "k3" {
							d["supported"] = false
						}
						if token := text(q, "link_token"); token != "" {
							f.v.feed(t, "decklab-link-"+token+"\n")
							d["link_sent"] = true
						}
						return singleUSB(d), nil
					case "nor-read-profile":
						return preparedLoader(q), nil
					case "prepare":
						if !fromROM || loaded.Swap(true) {
							t.Error("unexpected RAM loader")
						}
						id := object{"serialno": "BOARD-1", "eeprom-serial": "BOARD-1"}
						if family == "k1" {
							id = child(k1DiskUSB(), "identity")
							id["eeprom-serial"], id["version-bootloader"] = "BOARD-1", stationflash.K1DiskVersion
						}
						return object{"prepared": true, "final_checked": true, "write_result": "not-started", "final_device": child(testUSB(43, ""), "device"), "final_identity": id}, nil
					case "storage-inventory":
						return object{"read_only": true, "full_backup": false, "inventory_scope": "physical", "default_storage": "",
							"storages": []any{object{"id": storage, "media_type": media, "state": "ready", "read_only": true, "sector_size": 512,
								"size": int64(32 << 30), "capacity_verified": true, "capacity_source": "block-count", "partitions": []any{object{"name": "ESP", "offset": 1 << 20, "size": 16 << 20}}}}}, nil
					case "prepare-image", "image-plan", "check-plan":
						if op != "prepare-image" && fromROM && !loaded.Load() {
							v, e := imageFixture(t, op, q)
							if e != nil {
								return nil, e
							}
							if op == "image-plan" {
								profile := preparedLoader(q)
								if q["target_storage"] == nil {
									profile["storages"] = []any{object{"id": "active", "label": "MTD (NOR firmware package)", "layout_source": "spacemit-nor", "size_getvar": "mtd-size", "sector_size": 512, "partitions": nil, "package_tables": []string{"partition_nor.json"}, "layout_target": "mtd", "sparse": false}}
								}
								v["execution_profile"] = profile
							}
							p := child(v, "plan")
							if disk := q["target_storage"]; disk != nil {
								p["target_storage"] = disk
								p["catalogue"] = []any{object{"format": "gpt", "selected": true}}
							}
							if op == "check-plan" {
								p["ready"], v["requires_prepare"] = false, true
								delete(p, "writes")
							}
							return v, nil
						}
						value, e := physicalImageFixture(t, op, q, storage, false)
						if skip && q["ec"] != nil {
							t.Error("unexpected EC input")
						}
						if op == "check-plan" && child(q, "artifact")["name"] == "firmware.img" {
							switch mode {
							case "skip-selected", "ec-selected":
								child(value, "plan")["ec"] = object{"state": "selected"}
							case "ec-not-applicable":
								child(value, "plan")["ec"] = object{"state": "not-applicable"}
							}
						}
						if mode == "changed" && op == "check-plan" {
							child(value, "plan")["physical_storage"] = "nvme:0"
						}
						return value, e
					case "execute":
						if mode == "cancel-during-write" {
							close(writing)
							select {
							case <-ctx.Done():
								return nil, ctx.Err()
							case <-resume:
							}
						}
						disk := storage
						if writes.Add(1) == 1 && paired {
							disk = ""
						}
						p := child(q, "plan")
						if skip && (q["ec"] != nil || p["ec"] != nil) {
							t.Error("excluded EC dispatched")
						}
						if q["board_serial"] != "BOARD-1" || text(p, "physical_storage") != disk || text(child(q, "profile"), "system_storage") != disk {
							t.Error("wrong disk")
						}
						if (q["reset_after"] == true) != (disk != "") {
							t.Error("unexpected reset scope")
						}
						if mode == "uncertain" || mode == "system-error" && disk != "" {
							return nil, problem(502, "unknown outcome")
						}
						n := child(p, "artifact")["size"]
						boot := "not-requested"
						if q["reset_after"] == true && mode != "no-reset" {
							boot = "reset-command-acknowledged"
							reset.Store(true)
						}
						result := object{"ok": true, "boot_result": boot, "write_result": "completed", "verify_result": "verified", "written_bytes": n, "verified_bytes": n}
						if disk == "" {
							switch mode {
							case "skip-receipt", "ec-selected":
								result["ec_result"] = "completed"
							case "ec-not-applicable":
								result["ec_result"] = "not-applicable"
							}
						}
						return result, nil
					default:
						t.Errorf("unexpected action %s", op)
						return nil, problem(409, "unsupported")
					}
				}
				prepare := func(name string) string {
					file := f.stageNamed(t, name, []byte("sealed "+name))
					job := child(f.call(t, "image-prepare", object{"id": file["id"], "request_id": randomID()}, 202), "task")
					if saved := f.waitJob(t, text(job, "id")); saved["state"] != "completed" {
						t.Fatal(saved["error"])
					}
					return text(file, "id")
				}
				step := stationapi.CaseStep{Kind: "flash", Artifact: prepare("disk.img"), Storage: storage, Verify: "required", SkipEC: skip}
				if paired {
					step.Firmware = prepare("firmware.img")
				}
				steps := []stationapi.CaseStep{step, {Kind: "check", Systems: []string{"sample"}, Channels: []string{"adb"}, Retries: 1}}
				args := object{"connection_id": board.Connection, "plan": stationapi.CasePlan{Name: "install", Steps: steps}}
				preview, e := s.Case(t.Context(), board, "run_test_plan", args)
				if e != nil || preview["writes_disk"] != true {
					t.Fatal("preview", e)
				}
				info := preview["steps"].([]any)[0].(object)
				if info["skip_ec"] != skip || info["target_storage"] != storage || info["verify"] != "required" {
					t.Fatal("incorrect preflight", info)
				}
				args["review"], args["action"], args["request_id"] = preview["review"], "start", randomID()
				if _, e = s.Post(t.Context(), board, "/api/case-plans", args); e == nil {
					t.Fatal("flash admitted without confirmation")
				}
				control.expect(t, "")
				args["confirm_flash"] = true
				if mode == "skip-paired" || mode == "paired" {
					steps[0].SkipEC = !skip
					if _, e = s.Post(t.Context(), board, "/api/case-plans", args); e == nil {
						t.Fatal("admitted a different EC policy with the original review")
					}
					steps[0] = step
					control.expect(t, "")
				}
				ack, e := s.Case(t.Context(), board, "run_test_plan", args)
				if e != nil {
					t.Fatal("start", e)
				}
				id := text(ack, "task_id")
				control.readWire(t, id, "status\n")
				control.v.feed(t, "b0=0 b1=0 b2=0 b3=0\r\n")
				control.readWire(t, id, "fastboot 0\n")
				armed.Store(true)
				control.v.feed(t, "ok: fastboot 0\r\n")
				if mode == "cancel-during-write" {
					select {
					case <-writing:
					case <-time.After(8 * time.Second):
						t.Fatalf("write not dispatched: %v", f.call(t, "task?id="+id, nil, 200))
					}
					func() {
						defer close(resume)
						task := child(f.call(t, "task-cancel", object{"id": id}, 200), "task")
						if task["state"] != "running" || task["cancel_requested"] != true {
							t.Fatalf("parent reported cancellation before child cleanup: %v", task)
						}
						active := child(f.call(t, "task?request_id=case-"+id+"-3", nil, 200), "task")
						f.checkWriteProtected(t, text(active, "id"))
					}()
				}
				reply, e := s.GetTask(t.Context(), board, object{"task_id": id, "until": "terminal", "wait_seconds": json.Number("10")})
				if e != nil {
					t.Fatal(e)
				}
				parent := child(reply, "task")
				success, count := true, int32(1)
				switch mode {
				case "paired", "bootrom-paired", "skip-paired", "skip-bootrom-paired", "ec-selected", "ec-not-applicable":
					count = 2
				case "changed", "old", "skip-selected":
					success, count = false, 0
				case "system-error":
					success, count = false, 2
				case "no-reset", "uncertain", "skip-receipt":
					success = false
				}
				report, _ := child(parent, "result")["report"].([]any)
				if mode == "cancel-during-write" {
					if parent["state"] != "cancelled" || writes.Load() != 1 || command.count.Load() != 0 ||
						len(report) == 0 || report[0].(object)["write_result"] != "completed" {
						t.Fatalf("plan cancellation lost the write receipt or ran a later command: %v", parent)
					}
					return
				}
				if success {
					if len(report) != 2 || command.count.Load() != 1 || child(parent, "progress")["degraded"] != true ||
						report[1].(object)["os_id"] != "sample" {
						t.Errorf("missing post-reset OS verification, commands=%d, report=%v", command.count.Load(), report)
					}
				} else if len(report) != 1 || command.count.Load() != 0 {
					t.Error("continued after uncertain/failed flash")
				}
				if len(report) > 0 {
					first, _ := report[0].(object)
					if first["skip_ec"] != skip || first["target_storage"] != storage || first["verify"] != "required" {
						t.Errorf("lost flash scope %v", first)
					}
					expectedEC := map[string]string{"skip-receipt": "completed", "ec-selected": "completed", "ec-not-applicable": "not-applicable"}[mode]
					if text(first, "ec_result") != expectedEC {
						t.Errorf("unexpected EC receipt %v", first)
					}
				}
				if paired && count > 0 && len(report) > 0 {
					first, _ := report[0].(object)
					parts := child(first, "component_results")
					if child(parts, "nor")["write_result"] != "completed" || (child(parts, "system")["write_result"] == "completed") != success ||
						mode == "skip-receipt" && child(parts, "system")["write_result"] != "not-started" {
						t.Errorf("unconfirmed medium or lost firmware receipt: %v", parts)
					}
				}
				if mode == "skip-paired" || mode == "skip-receipt" || mode == "skip-selected" {
					readCompact := func(taskID string) object {
						v, err := s.GetTask(t.Context(), board, object{"task_id": taskID, "compact": true})
						if err != nil || v["id"] != taskID {
							t.Fatalf("compact receipt: %v", err)
						}
						raw, err := json.Marshal(v)
						if err != nil {
							t.Fatal(err)
						}
						response, err := stationapi.Decode(raw)
						if err != nil {
							t.Fatal(err)
						}
						return child(response, "result")
					}
					data := readCompact(id)
					rows, _ := data["case_results"].([]any)
					if len(rows) != 1 || data["report"] != nil {
						t.Fatalf("compact result: %v", data)
					}
					entry, _ := rows[0].(object)
					if entry["skip_ec"] != true || entry["target_storage"] != storage || entry["verify"] != "required" ||
						entry["ec_result"] != report[0].(object)["ec_result"] || entry["task_id"] == nil {
						t.Fatalf("compact flash scope: %v", entry)
					}
					if count > 0 {
						original := readCompact(text(entry, "task_id"))
						if original["skip_ec"] != true || original["target_storage"] != storage || original["plan_id"] != entry["plan_id"] ||
							original["ec_result"] != entry["ec_result"] || original["component_results"] == nil {
							t.Errorf("original flash scope: %v", original)
						}
					}
				}
				if (parent["state"] == "completed") != success || writes.Load() != count {
					t.Errorf("state %v writes %d error %v, report %v", parent["state"], writes.Load(), parent["error"], child(parent, "result")["report"])
					if last := text(child(parent, "progress"), "task_id"); last != "" {
						task := child(f.call(t, "task?id="+last, nil, 200), "task")
						t.Log("child", task["kind"], task["state"], task["outcome"], task["error"])
					}
				}
			})
		}
	}
}
