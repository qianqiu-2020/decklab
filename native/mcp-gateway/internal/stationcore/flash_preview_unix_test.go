//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"decklab/mcp-gateway/internal/stationflash"
)

func planInput(d object, id string) object {
	m := maps.Clone(d)
	for _, k := range []string{"kind", "inventory_only", "read_system", "serial"} {
		delete(m, k)
	}
	m["artifact_id"], m["verify"], m["mode"] = id, "required", "partitions"
	m["selections"] = []any{object{"storage": "mmc:0", "partition": "os"}}
	return m
}
func imageFixture(t *testing.T, op string, q object) (object, error) {
	t.Helper()
	file := child(q, "artifact")
	switch op {
	case "prepare-image":
		data, e := os.ReadFile(text(file, "path"))
		if e != nil || fingerprint(string(data)) != file["sha256"] {
			return nil, problem(409, "changed upload")
		}
		dir := text(q, "workspace")
		path := filepath.Join(dir, "prepared-"+text(file, "sha256")+".json")
		proof, _ := json.Marshal(object{"artifact_sha256": file["sha256"], "files": []any{file}})
		if e = os.WriteFile(path, proof, 0600); e != nil {
			return nil, e
		}
		return object{"receipt_path": path}, nil
	case "image-plan":
		return object{"plan": object{"artifact": file, "mode": q["mode"], "verify": q["verify"], "selections": q["selections"]}, "payload_candidates": []any{}}, nil
	case "check-plan":
		p := child(q, "plan")
		p["ready"], p["write_layout"] = true, false
		p["layout_digest"] = fingerprint("layout")
		p["writes"] = []any{object{"kind": "partition", "storage": "mmc:0", "partition": "os", "size": file["size"], "path": file["path"], "sha256": file["sha256"]}}
		return object{"plan": p, "inspection": object{"storages": []any{object{"id": "mmc:0"}}}, "requires_prepare": false}, nil
	}
	t.Errorf("unplanned executor action %s", op)
	return nil, problem(409, "unexpected operation")
}
func TestFlashPreviewTask(t *testing.T) {
	for _, kind := range []string{"ok", "chip", "expanded", "layout", "mismatch", "overlay", "badreceipt", "badsource", "multi-disk", "unreviewed-code", "cancelled"} {
		t.Run(kind, func(t *testing.T) {
			f := apiStation(t, false)
			name := "image.img"
			if kind == "chip" {
				name = "Debian-13-GNOME-K1.zip"
			}
			file := f.stageNamed(t, name, []byte("sealed"))
			var checked, prepared atomic.Int32
			d := f.diskSetup(t, func(ctx context.Context, op string, q object, event stationflash.EventSink) (object, error) {
				value, e := imageFixture(t, op, q)
				if e != nil {
					return nil, e
				}
				if op == "prepare-image" {
					prepared.Add(1)
					if kind == "badreceipt" {
						value["receipt_path"] = filepath.Join(t.TempDir(), "wrong.json")
					}
				}
				if op == "check-plan" {
					checked.Add(1)
					p := child(value, "plan")
					if q["board_serial"] != "BOARD-1" || q["target_generation"] == nil || q["verify"] != "required" {
						t.Error("preview lost its original target")
					}
					wr := p["writes"].([]any)
					first := wr[0].(object)
					switch kind {
					case "expanded":
						p["writes"] = append(wr, first)
					case "layout":
						p["write_layout"] = true
					case "mismatch":
						first["partition"] = "other"
					case "overlay":
						first["kind"] = "disk"
					case "multi-disk", "unreviewed-code", "cancelled":
						failure := &stationflash.Failure{Status: 502, Code: "system-disk-selection-required",
							Message: "flashing executor reported failure（诊断 abcdef012345）"}
						if kind == "unreviewed-code" {
							failure.Code = "private-usb-text"
						} else if kind == "cancelled" {
							failure.Message = "task cancelled"
						}
						return nil, failure
					}
				}
				return value, nil
			})
			id := text(file, "id")
			q := planInput(d, id)
			if kind == "badsource" {
				if e := os.WriteFile(filepath.Join(f.s.config.Base, "transfers", id+".bin"), []byte("broken"), 0600); e != nil {
					t.Fatal(e)
				}
			}
			if kind == "ok" {
				for _, patch := range []object{{"selections": []any{}}, {"binding_revision": 2}, {"target_generation": randomID()}} {
					m := maps.Clone(q)
					maps.Copy(m, patch)
					f.call(t, "flash-plan", m, 409)
				}
				for _, patch := range []object{{"artifact_id": nil}, {"target_storage": true}, {"skip_ec": "yes"}, {"workspace": "/"}, {"selections": []any{object{"storage": "mmc:0", "partition": "os", "path": "x"}}}} {
					m := maps.Clone(q)
					maps.Copy(m, patch)
					f.call(t, "flash-plan", m, 400)
				}
			}
			start := func() string { return text(child(f.call(t, "flash-plan", q, 202), "task"), "id") }
			task := start()
			row := f.waitJob(t, task)
			if row["kind"] != "flash-preview" || start() != task {
				t.Fatal("preview replay detached from original task")
			}
			p := child(child(row, "result"), "plan")
			code := text(child(row, "flash"), "error_code")
			if kind == "multi-disk" {
				if code != "system-disk-selection-required" || !strings.Contains(text(row, "error"), "系统盘") ||
					!strings.Contains(text(row, "error"), "abcdef012345") || child(row, "flash")["cleanup_confirmed"] != true {
					t.Fatalf("lost disk selection failure: %v", row)
				}
			} else if code != "" {
				t.Errorf("unexpected preview failure code %q", code)
			}
			if raw, _ := json.Marshal(row); strings.Contains(string(raw), "private-usb-text") {
				t.Fatal("unreviewed executor code leaked into public receipt")
			}
			if kind == "ok" {
				if row["state"] != "completed" || p["ready"] != true || p["id"] != p["plan_id"] || len(text(p, "digest")) != 64 || p["target_generation"] != q["target_generation"] {
					t.Fatalf("preview result %s %s %v", row["state"], row["error"], p)
				}
				raw, _ := json.Marshal(row["result"])
				if strings.Contains(string(raw), f.s.config.Base) {
					t.Error("private source path escaped")
				}
				q["verify"] = "none"
				f.call(t, "flash-plan", q, 409)
			} else if kind == "cancelled" {
				if row["state"] != "cancelled" || p != nil {
					t.Fatalf("preview cancellation lost: %v", row)
				}
			} else if row["state"] != "failed" || p != nil {
				t.Fatalf("unsafe preview accepted %s", kind)
			}
			early := kind == "badreceipt" || kind == "chip" || kind == "badsource"
			if checked.Load() > 1 || early != (checked.Load() == 0) || prepared.Load() > 1 {
				t.Errorf("prepare %d check %d", prepared.Load(), checked.Load())
			}
			file = f.call(t, "artifact?id="+id+"&serial=BOARD-1", nil, 200)
			if child(file, "artifact")["state"] != "ready" {
				t.Errorf("preview consumed the upload")
			}
		})
	}
}

// Only host-side import reaches the installed helper. Even with the fixture
// enabled no discovery, inspection or write may reach real USB hardware.
func TestOfflinePreviewImport(t *testing.T) {
	program := os.Getenv("DECKLAB_TEST_FLASH_EXECUTOR")
	if program == "" {
		t.Skip("host image helper not selected")
	}
	f := apiStation(t, false)
	offline := stationflash.Executor(program, f.s.flashRoot())
	if offline == nil {
		t.Fatal("missing test helper")
	}
	file := f.stageNamed(t, "disk.img", []byte(strings.Repeat("ABCD", 4096)))
	var prepared, reused atomic.Int32
	d := f.diskSetup(t, func(ctx context.Context, op string, q object, event stationflash.EventSink) (object, error) {
		if op == "prepare-image" {
			prepared.Add(1)
			result, e := offline(ctx, op, q, event)
			if e != nil {
				t.Errorf("host import %v", e)
				return nil, e
			}
			if result["reused"] == true {
				reused.Add(1)
			}
			return result, nil
		}
		return imageFixture(t, op, q)
	})
	for range 2 {
		q := planInput(d, text(file, "id"))
		q["request_id"] = randomID()
		task := child(f.call(t, "flash-plan", q, 202), "task")
		row := f.waitJob(t, text(task, "id"))
		if row["state"] != "completed" {
			t.Fatalf("host import failed %v", row["error"])
		}
	}
	if prepared.Load() != 2 || reused.Load() != 1 {
		t.Fatalf("import count %d reused %d", prepared.Load(), reused.Load())
	}
}

func TestFlashPreviewAutoSystemDisk(t *testing.T) {
	for _, kind := range []string{"ssd", "superspeed", "ufs", "explicit", "explicit-missing", "explicit-mismatch", "explicit-target", "missing", "mismatch", "unknown"} {
		t.Run(kind, func(t *testing.T) {
			explicit := strings.HasPrefix(kind, "explicit")
			f := apiStation(t, false)
			file := f.stageNamed(t, "image.img", []byte("sealed"))
			want, source := "nvme:0", "eeprom:SSD"
			if kind == "ufs" {
				want, source = "scsi:0", "eeprom:UFS"
			}
			if explicit {
				want = "scsi:0"
			}
			var reads, plans atomic.Int32
			executor := func(ctx context.Context, op string, q object, event stationflash.EventSink) (object, error) {
				if op == "storage-inventory" {
					reads.Add(1)
					raw := diskInventoryFixture()
					disks := raw["storages"].([]any)
					raw["storages"] = append(disks, object{"id": "scsi:0", "sector_size": 4096, "size": 128 << 20, "capacity_verified": true, "partitions": []any{}})
					raw["priority_source"], raw["default_storage"] = source, want
					if kind == "unknown" {
						raw["priority_source"], raw["default_storage"] = "ram-policy", ""
					}
					return raw, nil
				}
				value, err := imageFixture(t, op, q)
				if err != nil {
					return nil, err
				}
				if op == "image-plan" || op == "check-plan" {
					plans.Add(1)
					if q["target_storage"] != want || q["verify"] != "required" || q["identity_only"] != nil {
						t.Error("unresolved live disk or misplaced loader flag")
					}
					p := child(value, "plan")
					p["target_storage"] = want
					if op == "check-plan" {
						p["physical_storage"] = want
						p["writes"].([]any)[0].(object)["storage"] = "active"
						if kind == "missing" || kind == "explicit-missing" {
							delete(p, "physical_storage")
						}
						if kind == "mismatch" {
							p["physical_storage"] = "scsi:0"
						}
						if kind == "explicit-mismatch" {
							p["physical_storage"] = "nvme:0"
						}
						if kind == "explicit-target" {
							p["target_storage"] = "nvme:0"
						}
					}
				}
				return value, nil
			}
			setup := f.diskSetup
			if kind == "superspeed" {
				setup = f.superSpeedPreviewSetup
			}
			target := setup(t, executor)
			req := planInput(target, text(file, "id"))
			req["mode"], req["target_storage"] = "full", "auto"
			delete(req, "selections")
			if explicit {
				req["target_storage"] = want
			}
			submit := func() string { return text(child(f.call(t, "flash-plan", req, 202), "task"), "id") }
			id := submit()
			row := f.waitJob(t, id)
			if submit() != id || reads.Load() != 1 && !explicit || explicit && reads.Load() != 0 {
				t.Fatal("inventory or receipt replay", reads.Load())
			}
			plan := child(child(row, "result"), "plan")
			choice := child(plan, "storage_selection")
			if kind == "unknown" || kind == "missing" || kind == "mismatch" || strings.HasPrefix(kind, "explicit-") {
				code := "target-changed"
				if kind == "unknown" {
					code = "system-disk-selection-required"
					if plans.Load() != 0 {
						t.Fatal("ambiguous disk reached planner")
					}
				}
				if row["state"] != "failed" || child(row, "flash")["error_code"] != code || plan != nil {
					t.Fatalf("unsafe preview %v %v %s", row["state"], row["error"], text(plan, "plan_id"))
				}
				return
			}
			if row["state"] != "completed" || plans.Load() != 2 || plan["target_storage"] != want || plan["physical_storage"] != want ||
				!explicit && (choice["storage"] != want || choice["source"] != source) || explicit && choice != nil {
				t.Fatal(row["state"], row["error"], choice, plans.Load())
			}
		})
	}
}

// Follow the same BootROM read, refresh, capability probe and local full-image
// preview as the browser. A second prepare or a stale USB selector is a failure.
func (f *apiFixture) superSpeedPreviewSetup(t *testing.T, plan func(context.Context, string, object, stationflash.EventSink) (object, error)) object {
	t.Helper()
	sim := &usbReaderFixture{family: "k3", scenario: "ss-ok", preferUSB3: true}
	reader := sim.executor(t)
	f.s.config.Loaders = loaderFixture(t)
	f.s.config.FlashFlags = func(context.Context) map[string]bool {
		return map[string]bool{"eeprom_identity": true, "k3_usb_speed": true}
	}
	f.s.config.Flash = func(ctx context.Context, op string, q object, sink stationflash.EventSink) (object, error) {
		switch op {
		case "discover", "prepare", "nor-read-profile", "eeprom-identity":
			return reader(ctx, op, q, sink)
		case "storage-inventory", "check-plan":
			if stationflash.PhysicalPort(child(q, "device")) != "2-3" || q["board_serial"] != "BOARD-1" {
				t.Errorf("%s used stale USB or board", op)
			}
		}
		return plan(ctx, op, q, sink)
	}
	rom := f.discoverOne(t)
	read := object{"target_id": rom["id"], "target_generation": rom["generation"], "action": "eeprom-read", "request_id": randomID(), "expected_serial": "BOARD-1"}
	task := child(f.call(t, "flash-target", read, 202), "task")
	result := child(f.waitJob(t, text(task, "id")), "result")
	fresh := f.discoverOne(t)
	if fresh["id"] != rom["id"] || fresh["generation"] != result["target_generation"] {
		t.Fatalf("refresh changed handoff %v %v", fresh, result)
	}
	q := object{"target_id": fresh["id"], "target_generation": fresh["generation"]}
	live := child(f.call(t, "flash-target", q, 200), "target")
	if live["serial"] != "BOARD-1" || stationflash.PhysicalPort(child(live, "usb")) != "2-3" || live["usb_link_speed"] != float64(4) {
		t.Fatalf("unexpected probe after USB 3 handoff: %v", live)
	}
	t.Cleanup(func() {
		if sim.loads.Load() != 1 {
			t.Errorf("loaded RAM %d times", sim.loads.Load())
		}
	})
	q["binding_revision"], q["request_id"] = 1, randomID()
	return q
}
