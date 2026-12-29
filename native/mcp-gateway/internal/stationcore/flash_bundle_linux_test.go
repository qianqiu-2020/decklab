//go:build decklab_registry_slice

package stationcore

import (
	"bytes"
	"context"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"decklab/mcp-gateway/internal/stationflash"
)

// The package's last NOR partition fills the chip. Its length and digest
// differ from those of both a fixed-size map and the short payload itself.
func TestFlashBundlePublishesNORReadback(t *testing.T) {
	t.Run("embedded", func(t *testing.T) { testFlashBundleReadback(t, false) })
	t.Run("separate", func(t *testing.T) { testFlashBundleReadback(t, true) })
}

func testFlashBundleReadback(t *testing.T, separate bool) {
	f := apiStation(t, false)
	system := []byte("system")
	file := f.stageNamed(t, "fixture.tar.gz", system)
	firmware := file
	if separate {
		firmware = f.stageNamed(t, "firmware.tar.gz", []byte("standalone NOR"))
	}
	const table = "partition_4M.json"
	nor := bytes.Repeat([]byte{0xff}, 8<<20)
	digest := fingerprint("firmware layout")
	names := []string{"bootinfo", "fsbl", "env", "esos", "opensbi", "uboot"}
	offsets := []int{0, 128 << 10, 640 << 10, 704 << 10, 1728 << 10, 2112 << 10, len(nor)}
	var live, reported []any
	payloadBytes := 0
	for i, name := range names {
		data := nor[offsets[i]:offsets[i+1]]
		payloadBytes += copy(data, name)
		part := object{"name": name, "offset": offsets[i], "size": len(data)}
		live = append(live, maps.Clone(part))
		part["sha256"] = fingerprint(string(data))
		reported = append(reported, part)
	}
	sum := fingerprint(string(nor))
	var calls atomic.Int32
	params := f.diskSetup(t, func(ctx context.Context, op string, q object, event stationflash.EventSink) (object, error) {
		if op == "execute" {
			step := calls.Add(1)
			profile, plan := child(q, "profile"), child(q, "plan")
			expected := file
			if step == 1 {
				expected = firmware
			}
			if q["nor_baseline"] != nil || plan["verify"] != "required" || plan["ec"] != nil || child(plan, "artifact")["id"] != expected["id"] {
				t.Error("unexpected execution scope")
			}
			result := object{"ok": true, "write_result": "completed", "verify_result": "verified"}
			if step == 2 {
				// The journal may still say "verifying-nor". The system
				// executor has already started and must be protected again.
				reply, err := f.s.cancelTask(request{ctx: ctx, actor: "web", data: object{"id": q["task_id"]}})
				if err == nil || reply["code"] != "unsafe-task-cancel" {
					t.Error("stale readback progress allowed cancellation of the next write")
				}
				if q["reset_after"] != true || plan["physical_storage"] != "nvme:0" {
					t.Error("expected system disk and final reset")
				}
				result["boot_result"] = "reset-command-acknowledged"
				result["written_bytes"], result["verified_bytes"] = len(system), len(system)
				return result, nil
			}
			if step != 1 || q["reset_after"] == true || profile["ram_loader_protocol"] != stationflash.K3RAM || profile["nor_fill_tail"] != true {
				t.Error("expected checked K3 firmware first")
			}
			if err := event(object{"event": "phase", "phase": "verifying-nor"}); err != nil {
				return nil, err
			}
			id := text(q, "task_id")
			path := filepath.Join(text(q, "workspace"), "nor-"+id+"-"+id+"-after.bin")
			if err := os.WriteFile(path, nor, 0600); err != nil {
				return nil, err
			}
			result["written_bytes"], result["verified_bytes"], result["readback_bytes"] = payloadBytes, payloadBytes, len(nor)
			result["nor_after"] = object{"path": path, "size": len(nor), "sha256": sum, "layout_digest": digest, "partitions": reported}
			return result, nil
		}
		out, err := imageFixture(t, op, q)
		if err != nil || op == "prepare-image" {
			return out, err
		}
		p := child(out, "plan")
		scope := text(q, "package_scope")
		if separate {
			if scope != "" {
				t.Error("separate packages were given an embedded table scope")
			}
			scope = "system"
			if child(q, "artifact")["id"] == firmware["id"] {
				scope = table
			}
		}
		if scope == table && q["target_storage"] != nil || scope == "system" && q["target_storage"] != "nvme:0" {
			t.Errorf("disk not bound to the system component only: %s, %v, %v", op, scope, q["target_storage"])
		}
		switch scope {
		case table:
			if op == "image-plan" {
				profile := maps.Clone(child(q, "profile"))
				profile["nor_fill_tail"] = true
				profile["storages"] = []any{object{"id": "active", "label": "MTD (NOR firmware package)", "layout_source": "spacemit-nor",
					"size_getvar": "mtd-size", "sector_size": 512, "partitions": nil, "package_tables": []string{"partition_nor.json"}, "layout_target": "mtd", "sparse": false}}
				out["execution_profile"] = profile
				break
			}
			var writes []any
			for i, name := range names {
				path := filepath.Join(text(q, "workspace"), name+".bin")
				if err := os.WriteFile(path, []byte(name), 0600); err != nil {
					return nil, err
				}
				writes = append(writes, object{"kind": "partition", "storage": "active", "partition": name, "offset": offsets[i],
					"path": path, "size": len(name), "sha256": fingerprint(name)})
			}
			p["layout_digest"], p["writes"] = digest, writes
			disk := object{"id": "active", "size": len(nor), "capacity_source": stationflash.K3RAM, "capacity_verified": true, "verify": true, "partitions": live}
			out["inspection"] = object{"layout_digest": digest, "storages": []any{disk}}
		case "system":
			p["target_storage"] = q["target_storage"]
			if op == "check-plan" {
				p["catalogue"] = []any{object{"name": "partition_universal.json", "format": "gpt", "selected": true}}
				p["physical_storage"] = "nvme:0"
				p["writes"].([]any)[0].(object)["storage"] = "active"
				out["inspection"] = object{"layout_digest": p["layout_digest"], "storages": []any{object{"id": "active", "physical_device": "nvme:0"}}}
			}
		default:
			t.Errorf("unexpected package scope %v", q["package_scope"])
		}
		return out, nil
	})
	preview := planInput(params, text(file, "id"))
	delete(preview, "selections")
	preview["mode"], preview["firmware_table"], preview["skip_ec"], preview["reset_after"] = "full", table, true, true
	preview["target_storage"] = "nvme:0"
	if separate {
		delete(preview, "firmware_table")
		preview["firmware_artifact_id"] = firmware["id"]
	}
	job := child(f.call(t, "flash-plan", preview, 202), "task")
	checked := f.waitJob(t, text(job, "id"))
	plan := child(checked, "result", "plan")
	if checked["state"] != "completed" || plan["image_type"] != "bundle" || plan["can_backup_nor"] != true ||
		plan["physical_storage"] != "nvme:0" || plan["target_storage"] != "nvme:0" || calls.Load() != 0 {
		t.Fatal("missing combined preview", checked["state"], checked["error"])
	}
	submit := object{"kind": "flash", "request_id": randomID(), "plan_id": plan["plan_id"], "target_id": plan["target_id"],
		"target_generation": plan["target_generation"], "binding_revision": 1, "temporary_snapshot": false, "retain_backup": false}
	job = child(f.call(t, "task-start", submit, 202), "task")
	task := f.waitJob(t, text(job, "id"))
	flash, result := child(task, "flash"), child(task, "result")
	if calls.Load() != 2 || task["state"] != "completed" || task["outcome"] != "verified" || result["write_result"] != "completed" ||
		result["verify_result"] != "verified" || result["boot_result"] != "reset-command-acknowledged" ||
		result["verified_bytes"] != float64(payloadBytes+len(system)) || result["readback_bytes"] != float64(len(nor)) {
		t.Fatal("bundle failed", task["state"], task["error"], result)
	}
	after, artifact := child(flash, "nor_after"), child(flash, "nor_after", "artifact")
	parts, _ := after["partitions"].([]any)
	if flash["retain_backup"] != false || flash["temporary_snapshot"] != false || flash["nor_before"] != nil {
		t.Fatal("unexpected pre-write backup")
	}
	if flash["nor_after_unavailable"] == true || after["phase"] != "after" || after["layout_digest"] != digest ||
		artifact["state"] != "available" || artifact["size"] != float64(len(nor)) || artifact["sha256"] != sum || len(parts) != len(names) {
		t.Fatal("missing or incorrect NOR readback", after)
	}
	saved := child(f.call(t, "artifact?serial=BOARD-1&id="+text(artifact, "id"), nil, 200), "artifact")
	if saved["task_id"] != task["id"] || saved["state"] != "available" || saved["sha256"] != sum {
		t.Fatal("NOR readback not attached to completed task", saved)
	}
	for i, name := range names {
		part := parts[i].(object)
		comparison := child(part, "content", "payload_comparison")
		if part["name"] != name || part["offset"] != float64(offsets[i]) || part["size"] != float64(offsets[i+1]-offsets[i]) ||
			child(part, "content")["sha256"] != reported[i].(object)["sha256"] || comparison["matches"] != true ||
			comparison["size"] != float64(len(name)) || comparison["sha256"] != fingerprint(name) || comparison["expected_sha256"] != comparison["sha256"] {
			t.Fatalf("wrong readback for %s: %v", name, part)
		}
	}
}

// A second upload of the OS archive has a different ID, even if its
// bytes are identical. It must never reach the disk-less NOR check.
func TestRejectSystemAsCompanionBeforeInspectingDisks(t *testing.T) {
	for _, disk := range []string{"nvme:0", "auto", ""} {
		t.Run("disk-"+disk, func(t *testing.T) {
			f := apiStation(t, false)
			payload := []byte("same package")
			system := f.stageNamed(t, "example-system.tar.gz", payload)
			duplicate := f.stageNamed(t, "different-name.tar.gz", payload)
			if system["id"] == duplicate["id"] {
				t.Fatal("expected two independent uploads")
			}
			var attempts atomic.Int32
			params := f.diskSetup(t, func(ctx context.Context, op string, q object, event stationflash.EventSink) (object, error) {
				attempts.Add(1)
				return nil, problem(400, "unexpected executor call: "+op)
			})
			req := planInput(params, text(system, "id"))
			delete(req, "selections")
			req["mode"], req["firmware_artifact_id"] = "full", duplicate["id"]
			if disk != "" {
				req["target_storage"] = disk
			}
			job := child(f.call(t, "flash-plan", req, 202), "task")
			id := text(job, "id")
			result := f.waitJob(t, id)
			intent := child(result, "flash", "preview_intent")
			if result["state"] != "failed" || !strings.Contains(text(result, "error"), "同一") || attempts.Load() != 0 ||
				intent["firmware_artifact_id"] != duplicate["id"] || text(intent, "target_storage") != disk {
				t.Fatalf("unexpected result %v %v, executor calls %d", result["state"], result["error"], attempts.Load())
			}
			if child(f.call(t, "flash-plan", req, 202), "task")["id"] != id || attempts.Load() != 0 {
				t.Fatal("replaying the rejected preview touched the device")
			}
		})
	}
}

func TestBlockSecondSystemProfileBeforeDiskCheck(t *testing.T) {
	f := apiStation(t, false)
	system := f.stageNamed(t, "system.tar.gz", []byte("OS"))
	bad := f.stageNamed(t, "other.tar.gz", []byte("another OS"))
	var planned, inspected atomic.Int32
	params := f.diskSetup(t, func(ctx context.Context, op string, q object, event stationflash.EventSink) (object, error) {
		if op == "image-plan" {
			planned.Add(1)
		}
		if op == "check-plan" {
			inspected.Add(1)
		}
		// Older preparation receipts contain no table catalogue.
		return imageFixture(t, op, q)
	})
	req := planInput(params, text(system, "id"))
	delete(req, "selections")
	req["mode"], req["firmware_artifact_id"], req["target_storage"] = "full", bad["id"], "nvme:0"
	job := child(f.call(t, "flash-plan", req, 202), "task")
	result := f.waitJob(t, text(job, "id"))
	if result["state"] != "failed" || !strings.Contains(text(result, "error"), "NOR") || planned.Load() != 1 || inspected.Load() != 0 {
		t.Fatalf("unexpected second OS result: %v, %v, planned=%d inspected=%d", result["state"], result["error"], planned.Load(), inspected.Load())
	}
}
