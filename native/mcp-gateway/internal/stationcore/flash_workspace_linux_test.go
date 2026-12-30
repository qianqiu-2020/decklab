//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationapi"
	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationflash"
)

func norFixture(q object, k1 bool) (object, error) {
	dir, id := text(q, "workspace"), text(q, "task_id")
	parts := []any{}
	data := make([]byte, 8<<20)
	keys := []string{"bootinfo", "fsbl", "env", "esos", "opensbi", "uboot"}
	sizes := []int{128, 512, 64, 1024, 384, 4096}
	offset := 0
	if k1 {
		keys, sizes, offset = []string{"opensbi"}, []int{192}, 448<<10
	}
	for i, k := range keys {
		size := sizes[i] << 10
		parts = append(parts, object{"name": k, "size": size, "offset": offset, "sha256": fingerprint(string(data[offset : offset+size]))})
		offset += size
	}
	d := fingerprint("layout")
	path := filepath.Join(dir, "nor-"+id+"-"+id+"-before.bin")
	if e := os.WriteFile(path, data, 0600); e != nil {
		return nil, e
	}
	disk := object{"id": "active", "size": len(data), "verify": true, "capacity_source": stationflash.K3RAM, "partitions": parts}
	return object{"ok": true, "snapshot": object{"size": len(data), "partitions": parts, "path": path, "layout_digest": d, "sha256": fingerprint(string(data))}, "inspection": object{"storages": []any{disk}, "layout_digest": d}}, nil
}

func (f *apiFixture) waitingWorkspace(t *testing.T, id string) object {
	t.Helper()
	until := time.Now().Add(10 * time.Second)
	for time.Now().Before(until) {
		task := child(f.call(t, "task?id="+id, nil, 200), "task")
		if child(task, "progress")["phase"] == "awaiting-selection" {
			return task
		}
		if task["state"] != "running" && task["state"] != "queued" {
			t.Fatalf("did not open workspace: %v", task)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("storage workspace did not become ready")
	return nil
}

// Use the MCP adapter through Web and the collector. Only USB and the
// executor are simulated. A preview can change progress on the same task.
func (f *apiFixture) confirmMCPWorkspace(t *testing.T, target, file object, readSystem bool) {
	t.Helper()
	_, web, secret, _ := taskWeb(t, f)
	api, err := stationapi.Local(web.URL)
	if err != nil {
		t.Fatal(err)
	}
	s := api.Session("Bearer "+secret, "web", "mcpc-0123456789abcdef")
	ctx := t.Context()
	start, err := s.Flash(ctx, "read_device_storage", object{
		"target": target, "request_id": randomID(), "binding_revision": 1, "read_system": readSystem, "temporary_snapshot": true,
	})
	if err != nil {
		t.Fatal(err)
	}
	id := text(child(start, "task"), "id")
	f.waitingWorkspace(t, id)
	read := func() object {
		t.Helper()
		reply, err := s.GetTask(ctx, stationapi.Attachment{}, object{"task_id": id})
		if err != nil {
			t.Fatal(err)
		}
		return child(reply, "task")
	}
	task := read()
	requests := stationapi.MCPTaskInput(task)
	if len(requests) != 1 {
		t.Fatal("missing storage selection form")
	}
	var key string
	for name := range requests {
		key = name
	}
	content := object{"approved": true, "plan_id": randomID(), "retain_backup": true}
	answers := object{key: object{"action": "accept", "content": content}}
	var rejected *stationapi.Failure
	if cancel, err := s.UpdateMCPTaskInput(ctx, task, answers); cancel || !errors.As(err, &rejected) || rejected.Status != 409 {
		t.Fatal("expected a conflict for a plan that was never previewed", err)
	}
	flash := child(task, "flash")
	if generation := text(flash, "prepared_target_generation"); generation != "" {
		target["target_generation"] = generation
	}
	preview, err := s.Flash(ctx, "preview_flash_selection", object{
		"target": target, "task_id": id, "layout_digest": child(flash, "inspection")["layout_digest"], "verify": "required",
		"selections": []object{{"storage": "active", "partition": "opensbi", "artifact_id": file["id"]}},
	})
	if err != nil {
		t.Fatal(err)
	}
	task = read()
	if stationapi.MCPTaskInput(task)[key] == nil {
		t.Fatal("preview lost the pending form")
	}
	content["plan_id"] = child(preview, "plan")["plan_id"]
	if cancel, err := s.UpdateMCPTaskInput(ctx, task, answers); cancel || err != nil {
		t.Fatal("failed to confirm reviewed selection", err)
	}
	task = read()
	proof := child(child(task, "flash"), "selection_request")
	if stationapi.MCPTaskInput(task) != nil || proof["request_id"] != key || proof["plan_id"] != content["plan_id"] || proof["retain_backup"] != true {
		t.Fatal("missing confirmation receipt")
	}
	if cancel, err := s.UpdateMCPTaskInput(ctx, task, answers); cancel || err != nil {
		t.Fatal("did not ignore a duplicate answer", err)
	}
	if task = f.waitJob(t, id); task["state"] != "completed" || task["outcome"] != "verified" {
		t.Fatalf("workspace: %v %v", task["state"], task["error"])
	}
}

func TestStorageWorkspace(t *testing.T) {
	for _, kind := range []string{"confirm", "mcp", "cancel", "layout", "changed-profile", "snapshot", "uncertain-preview"} {
		t.Run(kind, func(t *testing.T) {
			f := apiStation(t, false)
			var snapshots, writes atomic.Int32
			m := f.diskSetup(t, func(ctx context.Context, op string, q object, event stationflash.EventSink) (object, error) {
				if op == "image-plan" || op == "check-plan" || op == "execute" {
					stores, _ := child(q, "profile")["storages"].([]any)
					if len(stores) != 1 || stationconfig.CompactASCII(stores[0].(object)["package_tables"]) != `["partition_nor.json"]` {
						t.Errorf("%s lost the selected NOR catalogue", op)
					}
				}
				switch op {
				case "nor-read-profile":
					return child(q, "profile"), nil
				case "snapshot-nor":
					snapshots.Add(1)
					v, e := norFixture(q, false)
					if e == nil && kind == "snapshot" {
						child(v, "snapshot")["size"] = 2 << 20
					}
					return v, e
				case "storage-inventory":
					return diskInventoryFixture(), nil
				case "execute":
					if child(q, "nor_baseline")["size"] != 8<<20 || child(q, "plan")["mode"] != "partitions" || q["board_serial"] != "BOARD-1" {
						t.Error("NOR baseline missing")
					}
					writes.Add(1)
					return object{"ok": true, "write_result": "completed", "written_bytes": 6, "verify_result": "verified", "verified_bytes": 6, "boot_result": "not-requested"}, nil
				}
				if kind == "uncertain-preview" && op == "check-plan" {
					return nil, &stationflash.Failure{Status: 502, Message: "unknown", CleanupUnknown: true}
				}
				result, e := imageFixture(t, op, q)
				if op == "image-plan" && kind == "changed-profile" {
					result["execution_profile"] = child(testUSB(20, "BOARD-1"), "profile")
				}
				if op == "check-plan" && e == nil {
					if kind == "changed-profile" {
						t.Error("changed NOR profile reached the device")
					}
					p := child(result, "plan")
					row := p["writes"].([]any)[0].(object)
					row["storage"], row["partition"] = "active", "opensbi"
					if kind == "layout" {
						p["layout_digest"] = fingerprint("other")
					}
				}
				return result, e
			})
			delete(m, "inventory_only")
			m["temporary_snapshot"] = true
			if kind == "mcp" {
				target := object{"target_id": m["target_id"], "target_generation": m["target_generation"], "serial": m["serial"]}
				f.confirmMCPWorkspace(t, target, f.stageNamed(t, "part.img", []byte("sealed")), true)
				if writes.Load() != 1 || snapshots.Load() != 1 {
					t.Fatal("storage operation repeated")
				}
				return
			}
			id := text(child(f.call(t, "task-start", m, 202), "task"), "id")
			if kind == "snapshot" {
				if task := f.waitJob(t, id); task["state"] != "failed" || writes.Load() != 0 {
					t.Fatal(task)
				}
				return
			}
			task := f.waitingWorkspace(t, id)
			flash := child(task, "flash")
			if child(flash, "nor_before") == nil || child(flash, "storage_inventory") == nil {
				t.Fatal("incomplete backup")
			}
			if child(f.call(t, "task-start", m, 202), "task")["id"] != id || snapshots.Load() != 1 {
				t.Fatal("duplicated backup")
			}
			upload := object{"task_id": id, "target_id": m["target_id"], "target_generation": randomID(), "size": 6, "name": "part.img"}
			f.call(t, "artifact-create", upload, 409)
			upload["target_generation"] = m["target_generation"]
			file := child(f.call(t, "artifact-create", upload, 200), "artifact")
			f.call(t, "artifact-append", object{"id": file["id"], "offset": 0, "data_b64": base64.StdEncoding.EncodeToString([]byte("sealed"))}, 200)
			f.call(t, "artifact-seal", object{"id": file["id"]}, 200)
			sel := object{"id": id, "target_id": m["target_id"], "target_generation": m["target_generation"], "layout_digest": fingerprint("wrong"), "preview": true, "selections": []object{{"storage": "active", "partition": "opensbi", "artifact_id": file["id"]}}}
			f.call(t, "flash-selection", sel, 409)
			sel["layout_digest"] = fingerprint("layout")
			if kind == "uncertain-preview" {
				f.call(t, "flash-selection", sel, 502)
				if task = f.waitJob(t, id); child(task, "flash")["recovery_required"] != true || writes.Load() != 0 {
					t.Fatal(task)
				}
				return
			}
			if kind == "layout" || kind == "changed-profile" {
				f.call(t, "flash-selection", sel, 409)
			} else {
				review := child(f.call(t, "flash-selection", sel, 200), "plan")
				if writes.Load() != 0 || !taskID.MatchString(text(review, "plan_id")) {
					t.Fatal("preview wrote storage or omitted original plan")
				}
				if kind == "confirm" {
					confirm := maps.Clone(sel)
					delete(confirm, "preview")
					delete(confirm, "selections")
					confirm["plan_id"], confirm["request_id"], confirm["retain_backup"] = randomID(), randomID(), true
					f.call(t, "flash-selection", confirm, 409)
					confirm["plan_id"] = review["plan_id"]
					f.call(t, "flash-selection", confirm, 200)
					task = f.waitJob(t, id)
					if task["state"] != "completed" || writes.Load() != 1 {
						t.Fatal(task)
					}
					f.call(t, "flash-selection", confirm, 200)
					confirm["request_id"] = randomID()
					f.call(t, "flash-selection", confirm, 409)
					if writes.Load() != 1 || snapshots.Load() != 1 {
						t.Fatal("confirmation replay")
					}
					return
				}
			}
			f.call(t, "task-cancel", object{"id": id}, 200)
			if task = f.waitJob(t, id); task["state"] != "cancelled" || writes.Load() != 0 {
				t.Fatal(task)
			}
			f.call(t, "flash-selection", sel, 409)
		})
	}
}

// Simulate the durable BootROM association of a controlled download.
// All preparation and inspection happens on an isolated database and USB fake.
func TestStorageHandoff(t *testing.T) {
	for _, name := range []string{"k1", "k3", "k1-mcp", "k3-mcp"} {
		t.Run(name, func(t *testing.T) {
			family, mcp := strings.CutSuffix(name, "-mcp")
			f := apiStation(t, false)
			f.s.config.Loaders = loaderFixture(t)
			file := f.stageNamed(t, "firmware.bin", []byte("sealed"))
			var prepared atomic.Bool
			k1 := family == "k1"
			f.s.config.Flash = func(ctx context.Context, op string, q object, sink stationflash.EventSink) (object, error) {
				switch op {
				case "discover":
					if !prepared.Load() {
						return singleUSB(bootUSB(family)), nil
					}
					if q["probe"] != true {
						return singleUSB(testUSB(43, "")), nil
					}
					d := testUSB(43, "BOARD-1")
					p := child(d, "profile")
					p["chip_family"] = family
					if k1 {
						child(d, "identity")["version-bootloader"] = "U-Boot 2025-decklab-k1-nor"
					} else {
						p["ram_loader_protocol"] = stationflash.K3RAM
					}
					return singleUSB(d), nil
				case "nor-read-profile":
					return preparedLoader(q), nil
				case "prepare":
					if (q["identity_only"] == true) != !k1 {
						t.Error("K3 must check the loader identity before inspecting the NOR independently of the active GPT")
					}
					if prepared.Swap(true) {
						t.Error("loader repeated")
					}
					return object{"prepared": true, "final_checked": true, "write_result": "not-started", "final_device": child(testUSB(43, ""), "device"), "final_identity": object{"serialno": "BOARD-1", "eeprom-serial": "BOARD-1"}}, nil
				case "snapshot-nor":
					if k1 && child(q, "profile")["ram_loader_protocol"] != stationflash.K1NOR {
						t.Error("lost K1 loader")
					}
					return norFixture(q, k1)
				case "execute":
					return object{"ok": true, "write_result": "completed", "verify_result": "verified", "written_bytes": 6, "boot_result": "not-requested"}, nil
				}
				v, e := imageFixture(t, op, q)
				if op == "image-plan" && k1 {
					v["execution_profile"] = q["profile"]
				}
				if op == "check-plan" && e == nil {
					row := child(v, "plan")["writes"].([]any)[0].(object)
					maps.Copy(row, object{"storage": "active", "target": "opensbi", "partition": "opensbi", "offset": 448 << 10, "capacity": 192 << 10, "write_size": 6})
				}
				return v, e
			}
			d := f.discoverOne(t)
			db, e := openFixtureRegistry(f.s)
			if e != nil {
				t.Fatal(e)
			}
			b, _ := json.Marshal(bootUSB(family))
			_, e = db.Exec("UPDATE flash_targets SET serial='BOARD-1',document=json_patch(document,?) WHERE id=?", string(b), d["id"])
			db.Close()
			if e != nil {
				t.Fatal(e)
			}
			req := usbParams(d)
			if mcp {
				req["serial"] = "BOARD-1"
				f.confirmMCPWorkspace(t, req, file, false)
				f.waitCacheClean(t)
				return
			}
			maps.Copy(req, object{"serial": "BOARD-1", "kind": "nor-backup", "request_id": randomID(), "binding_revision": 1})
			task := child(f.call(t, "task-start", req, 202), "task")
			id := text(task, "id")
			task = f.waitingWorkspace(t, id)
			gen := text(child(task, "flash"), "prepared_target_generation")
			if gen == "" || gen == d["generation"] {
				t.Fatal("handoff not observed")
			}
			sel := object{"target_id": d["id"], "target_generation": d["generation"], "layout_digest": fingerprint("layout"), "id": id, "preview": true, "selections": []object{{"storage": "active", "partition": "opensbi", "artifact_id": file["id"]}}}
			f.call(t, "flash-selection", sel, 409)
			sel["target_generation"] = gen
			if k1 {
				sel["verify"] = "none"
				f.call(t, "flash-selection", sel, 409)
				sel["verify"] = "required"
			}
			plan := child(f.call(t, "flash-selection", sel, 200), "plan")
			delete(sel, "preview")
			delete(sel, "selections")
			delete(sel, "verify")
			sel["plan_id"], sel["request_id"] = plan["plan_id"], randomID()
			f.call(t, "flash-selection", sel, 200)
			if task = f.waitJob(t, id); task["state"] != "completed" || task["outcome"] != "verified" {
				t.Fatalf("workspace: %v %v", task["state"], task["error"])
			}
			f.waitCacheClean(t)
		})
	}
}
