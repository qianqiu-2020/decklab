//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"context"
	"decklab/mcp-gateway/internal/stationflash"
	"encoding/json"
	"maps"
	"strings"
	"sync/atomic"
	"testing"
)

const streamLink = "https://images.example.test/k3/system.tar.gz"

func streamInventoryFixture() object {
	raw := diskInventoryFixture()
	raw["storages"].([]any)[0].(object)["id"] = "mmc:0"
	raw["default_storage"] = "mmc:0"
	return raw
}

func TestK1MaintenanceStreamScope(t *testing.T) {
	f := apiStation(t, false)
	f.s.config.FlashFlags = func(context.Context) map[string]bool {
		return map[string]bool{"stream_flash_v2": true, "k1_disk_inventory": true}
	}
	var calls atomic.Int32
	f.s.config.Flash = func(ctx context.Context, op string, q object, sink stationflash.EventSink) (object, error) {
		if op == "discover" {
			if q["probe"] != true {
				return singleUSB(testUSB(43, "")), nil
			}
			d := k1DiskUSB()
			d["serial_source"] = "eeprom"
			child(d, "identity")["eeprom-serial"] = "BOARD-1"
			child(d, "profile")["identity"] = child(d, "identity")
			delete(d, "inspection")
			return singleUSB(d), nil
		}
		calls.Add(1)
		if op != "stream-flash" || q["system_storage"] != "active" {
			t.Errorf("unexpected operation %s for %v", op, q["system_storage"])
		}
		return nil, &stationflash.Failure{Code: "stream-buffer-unverified", DiagnosticID: "012345abcdef", Outcome: object{"write_result": "not-started"}}
	}
	target := f.discoverOne(t)
	p := usbParams(target)
	caps := child(f.call(t, "flash-target", p, 200), "capabilities")
	if caps["stream_active_only"] != true || caps["stream_flash_extended"] != true || caps["stream_flash_supported"] != true {
		t.Fatalf("missing K1 stream capabilities: %v", caps["reason"])
	}
	p["serial"], p["url"] = "BOARD-1", "https://images.example.test/k1/system.tar.gz"
	for _, choice := range []object{
		{"system_storage": "mmc:2"}, {"system_storage": "nvme:0"},
		{"media": []string{"nor"}}, {"media": []string{"system", "nor"}},
	} {
		q := maps.Clone(p)
		q["request_id"] = randomID()
		maps.Copy(q, choice)
		resp := f.call(t, "flash-stream", q, 409)
		if !strings.Contains(text(resp, "error"), "活动系统盘") || calls.Load() != 0 {
			t.Fatalf("raw selection not refused before dispatch: %v", resp)
		}
	}
	p["request_id"], p["system_storage"] = randomID(), "active"
	id := text(child(f.call(t, "flash-stream", p, 202), "task"), "id")
	task := f.waitJob(t, id)
	if calls.Load() != 1 || task["state"] != "failed" || !strings.Contains(text(task, "error"), "Fastboot") || !strings.Contains(text(task, "error"), "012345abcdef") {
		t.Fatalf("unexpected failure receipt: %v", task["error"])
	}
}

func streamWrittenFixture(disk string) object {
	written := object{"nor": object{"target": "nor0", "partition_table": "partition_nor.json", "writes": []any{object{"partition": "fsbl"}}}}
	if disk != "" {
		written["system"] = object{"target": disk, "partition_table": "partition_universal.json", "writes": []any{object{"partition": "rootfs"}}}
	}
	return written
}

// A live loader can choose the disk itself without a prior storage inventory.
func TestStreamMediaReceipts(t *testing.T) {
	for _, chip := range []string{"k1", "k3"} {
		cases := []string{"both", "explicit", "wrong-explicit", "missing", "system-only", "wrong-system", "wrong-nor",
			"empty-write", "missing-table", "missing-disk", "active",
			"nor", "nor-missing", "nor-wrong", "nor-with-disk", "legacy-omitted", "legacy-system", "legacy-conflict", "legacy-extra"}
		if chip == "k3" {
			cases = append(cases, "old-auto", "old-explicit", "old-missing", "old-wrong")
		}
		for _, tc := range cases {
			t.Run(chip+"/"+tc, func(t *testing.T) {
				f := apiStation(t, false)
				old := strings.HasPrefix(tc, "old-")
				f.s.config.FlashFlags = func(context.Context) map[string]bool {
					if old {
						return nil
					}
					return map[string]bool{"stream_flash_v2": true}
				}
				var writes atomic.Int32
				disk := "mmc:0"
				media := []string{"system", "nor"}
				if tc == "active" {
					disk = "active"
				} else if strings.HasPrefix(tc, "nor") {
					media, disk = []string{"nor"}, ""
				} else if old || strings.HasPrefix(tc, "legacy-") {
					media = []string{"system"}
				}
				f.s.config.Flash = func(_ context.Context, op string, q object, _ stationflash.EventSink) (object, error) {
					if op == "discover" {
						if q["probe"] == true {
							d := testUSB(43, "BOARD-1")
							child(d, "profile")["chip_family"] = chip
							return singleUSB(d), nil
						}
						return singleUSB(testUSB(43, "")), nil
					}
					if op != "stream-flash" || writes.Add(1) != 1 {
						t.Errorf("unexpected call %s", op)
						return nil, context.Canceled
					}
					written := streamWrittenFixture(disk)
					if chip == "k3" {
						child(written, "nor")["target"] = "test-nor"
					}
					result := object{"ok": true, "write_result": "completed", "media_written": written}
					if disk != "" {
						result["system_disk"] = disk
					}
					if old {
						delete(result, "media_written")
					}
					switch tc {
					case "old-wrong":
						result["system_disk"] = "mmc:1"
					case "missing", "nor-missing", "legacy-omitted":
						delete(result, "media_written")
					case "missing-disk", "old-missing", "old-auto":
						delete(result, "system_disk")
					case "system-only":
						delete(written, "nor")
					case "wrong-system":
						child(written, "system")["target"] = "mmc:1"
					case "wrong-nor", "nor-wrong":
						child(written, "nor")["target"] = "mmc:0"
					case "empty-write":
						child(written, "nor")["writes"] = []any{nil}
					case "missing-table":
						delete(child(written, "nor"), "partition_table")
					case "nor-with-disk":
						result["system_disk"] = "mmc:0"
					case "legacy-system", "legacy-conflict":
						delete(written, "nor")
						written["system"] = object{"target": disk}
						if tc == "legacy-conflict" {
							child(written, "system")["target"] = "usb:0"
						}
					}
					return result, nil
				}
				p := usbParams(f.discoverOne(t))
				f.call(t, "flash-target", p, 200)
				p["serial"], p["request_id"], p["url"], p["media"] = "BOARD-1", randomID(), streamLink, media
				if tc == "explicit" || old && tc != "old-auto" {
					p["system_storage"] = disk
				} else if tc == "wrong-explicit" {
					p["system_storage"] = "mmc:1"
				}
				run := func() string { return text(child(f.call(t, "flash-stream", p, 202), "task"), "id") }
				id := run()
				task := f.waitJob(t, id)
				if run() != id || writes.Load() != 1 {
					t.Fatal("stream replayed")
				}
				state, write := "failed", "partial-or-unknown"
				if tc == "both" || tc == "explicit" || tc == "nor" || tc == "legacy-system" || tc == "legacy-omitted" ||
					tc == "old-auto" || tc == "old-explicit" || tc == "active" && chip == "k1" {
					state, write = "completed", "completed"
				}
				flash, result := child(task, "flash"), child(task, "result")
				if task["state"] != state || flash["write_result"] != write || result["write_result"] != write || flash["builtin_layout"] != nil {
					t.Fatalf("got %v, %v, %v", task["state"], flash["write_result"], result["write_result"])
				}
				if old && state == "failed" && !strings.Contains(text(task, "error"), "selected system disk") {
					t.Fatalf("expected disk check before post-flash work, got %v", task["error"])
				}
				if state == "completed" && !old && tc != "legacy-omitted" && len(child(result, "media_written")) != len(media) ||
					state == "failed" && task["outcome"] != "unknown" {
					t.Fatalf("wrong media or outcome %v", task["outcome"])
				}
			})
		}
	}
}

func TestStreamThroughCollector(t *testing.T) {
	for _, tc := range []string{"system", "mixed", "layout", "lost", "invalid", "old", "wrong-disk", "no-write", "missing-table-unknown", "archive-checksum-unavailable", "archive-checksum-mismatch", "spoof-preflight"} {
		t.Run(tc, func(t *testing.T) {
			f := apiStation(t, false)
			var calls atomic.Int32
			sha := strings.Repeat("a", 64)
			f.s.config.FlashFlags = func(context.Context) map[string]bool { return map[string]bool{"stream_flash_v2": tc != "old"} }
			p := f.diskSetup(t, func(ctx context.Context, op string, q object, sink stationflash.EventSink) (object, error) {
				if op == "storage-inventory" {
					return streamInventoryFixture(), nil
				}
				n := calls.Add(1)
				if op != "stream-flash" || q["source_url"] != streamLink || q["system_storage"] != "mmc:0" || q["reset_after"] != true {
					t.Errorf("wrong request %s %+v", op, q)
				}
				if tc == "mixed" && (q["memory_budget"] != int64(1280<<20) || q["verify_archive"] != true || strings.Join(q["media"].([]string), ",") != "system,nor") {
					t.Error("mixed media parameters")
				}
				if tc == "layout" {
					if n == 1 {
						return nil, &stationflash.Failure{Status: 502, Message: "missing layout", Code: "stream-layout-builtin-available", Outcome: object{"system_disk": "mmc:0", "recommended_layout": sha, "builtin_layouts": []any{object{"name": "layout.bin", "family": "debian", "archive_sha256": sha}}}}
					}
					if q["archive_sha256"] != sha || q["use_builtin_layout"] != true {
						t.Error("lost confirmed layout")
					}
				}
				if e := sink(object{"event": "progress", "phase": "streaming-image", "done": 23, "total": 345}); e != nil {
					return nil, e
				}
				if tc == "archive-checksum-unavailable" {
					return nil, &stationflash.Failure{Code: tc, DiagnosticID: "012345abcdef"}
				}
				if tc == "missing-table-unknown" {
					return nil, &stationflash.Failure{Code: "stream-layout-missing", DiagnosticID: "012345abcdef"}
				}
				if tc == "no-write" {
					return nil, &stationflash.Failure{Code: "bad-archive", Outcome: object{"write_result": "not-started"}}
				}
				if e := sink(object{"event": "progress", "phase": "writing", "partition": "boot", "done": 130, "total": 345}); e != nil {
					return nil, e
				}
				switch tc {
				case "lost":
					return nil, &stationflash.Failure{Code: "disconnected", CleanupUnknown: true}
				case "invalid":
					return object{"ok": true}, nil
				case "archive-checksum-mismatch":
					return nil, &stationflash.Failure{Code: tc, DiagnosticID: "012345abcdef", Outcome: object{"write_result": "not-started"}}
				case "spoof-preflight":
					return nil, &stationflash.Failure{Code: "bad-archive", Outcome: object{"write_result": "not-started"}}
				}
				disk := "mmc:0"
				if tc == "wrong-disk" {
					disk = "mmc:1"
				}
				result := object{"ok": true, "system_disk": disk, "write_result": "completed", "verify_result": "archive-sha256", "internal": "discard"}
				if tc == "mixed" {
					result["media_written"] = streamWrittenFixture(disk)
				}
				return result, nil
			})
			for _, k := range []string{"kind", "binding_revision", "inventory_only", "read_system"} {
				delete(p, k)
			}
			p["url"], p["system_storage"] = streamLink, "mmc:0"
			if strings.HasPrefix(tc, "archive-checksum-") {
				p["verify_archive"] = true
			}
			if tc == "mixed" {
				p["media"] = []string{"nor", "system"}
				p["verify_archive"] = true
			}
			for k, v := range (object{"url": "file:///bad.tar", "system_storage": "wrong", "media": []string{"nor", "nor"}, "reset_after": 1, "sha256": "wrong", "memory_budget": 1}) {
				bad := maps.Clone(p)
				bad[k] = v
				f.call(t, "flash-stream", bad, 400)
			}
			if tc == "old" {
				mixed := maps.Clone(p)
				mixed["media"] = []string{"system", "nor"}
				f.call(t, "flash-stream", mixed, 409)
				for k, v := range (object{"media": []string{"nor"}, "verify_archive": true, "url": "https://images.example.test/k1/image.zip"}) {
					bad := maps.Clone(p)
					bad[k] = v
					f.call(t, "flash-stream", bad, 409)
				}
			}
			run := func(m object) string { return text(child(f.call(t, "flash-stream", m, 202), "task"), "id") }
			id := run(p)
			task := f.waitJob(t, id)
			if run(p) != id || calls.Load() != 1 {
				t.Fatal("stream replayed")
			}
			bad := maps.Clone(p)
			bad["reset_after"] = false
			f.call(t, "flash-stream", bad, 409)
			if tc == "layout" {
				retry := maps.Clone(p)
				delete(retry, "url")
				delete(retry, "system_storage")
				retry["request_id"], retry["builtin_layout_from"], retry["builtin_layout_sha256"] = randomID(), id, strings.Repeat("b", 64)
				f.call(t, "flash-stream", retry, 409)
				retry["builtin_layout_sha256"] = sha
				if child(task, "flash")["builtin_layout"] == nil {
					t.Fatal(task)
				}
				next := run(retry)
				task = f.waitJob(t, next)
				if calls.Load() != 2 || run(retry) != next {
					t.Fatal("retry count")
				}
			}
			d := child(task, "flash")
			switch tc {
			case "no-write":
				if d["write_result"] != "not-started" || task["state"] != "failed" {
					t.Fatal(task)
				}
			case "archive-checksum-unavailable", "archive-checksum-mismatch":
				msg := text(task, "error")
				expected := "未能获取与此镜像匹配的整包摘要"
				if tc == "archive-checksum-mismatch" {
					expected = "整包摘要不匹配"
				}
				if d["write_result"] != "partial-or-unknown" || task["state"] != "failed" || !strings.Contains(msg, expected) || !strings.HasSuffix(msg, "（诊断 012345abcdef）: "+tc) {
					t.Fatal(task)
				}
			case "missing-table-unknown":
				msg := text(task, "error")
				if d["write_result"] != "partial-or-unknown" || task["state"] != "failed" || !strings.Contains(msg, "partition_universal.json") || !strings.HasSuffix(msg, "（诊断 012345abcdef）: stream-layout-missing") {
					t.Fatal(task)
				}
			case "lost", "wrong-disk", "invalid", "spoof-preflight":
				if d["write_result"] != "partial-or-unknown" || task["state"] != "failed" || tc == "lost" && d["recovery_required"] != true {
					t.Fatal(task)
				}
			default:
				if task["state"] != "completed" || d["write_result"] != "completed" || child(task, "result")["internal"] != nil {
					t.Fatal(task)
				}
				if stream := child(child(task, "progress"), "stream"); stream["read"] == nil || stream["write"] == nil {
					t.Fatal(task["progress"])
				}
			}
		})
	}
}

func TestStreamPreparationRequiresConfirmation(t *testing.T) {
	f := apiStation(t, false)
	f.s.config.Loaders = loaderFixture(t)
	var prepares, writes atomic.Int32
	f.s.config.Flash = func(ctx context.Context, op string, q object, sink stationflash.EventSink) (object, error) {
		switch op {
		case "discover":
			if prepares.Load() == 0 {
				return singleUSB(bootUSB("k3")), nil
			}
			if q["probe"] != true {
				return singleUSB(testUSB(43, "")), nil
			}
			d := testUSB(43, "BOARD-1")
			child(d, "profile")["ram_loader_protocol"] = stationflash.K3RAM
			return singleUSB(d), nil
		case "nor-read-profile":
			return preparedLoader(q), nil
		case "prepare":
			prepares.Add(1)
			return object{"prepared": true, "final_checked": true, "write_result": "not-started", "final_device": child(testUSB(43, ""), "device"), "final_identity": object{"serialno": "BOARD-1", "eeprom-serial": "BOARD-1"}}, nil
		case "storage-inventory":
			return streamInventoryFixture(), nil
		case "stream-flash":
			if q["system_storage"] != "mmc:0" {
				t.Error("did not pin the prepared disk")
			}
			writes.Add(1)
			if q["source_url"] != streamLink {
				t.Error("wrong url")
			}
			return object{"ok": true, "system_disk": "mmc:0", "write_result": "completed", "verify_result": "verified"}, nil
		}
		t.Errorf("unexpected call %s", op)
		return nil, context.Canceled
	}
	d := f.discoverOne(t)
	db, e := openFixtureRegistry(f.s)
	if e != nil {
		t.Fatal(e)
	}
	raw, _ := json.Marshal(bootUSB("k3"))
	_, e = db.Exec("UPDATE flash_targets SET serial='BOARD-1',document=json_patch(document,?) WHERE id=?", string(raw), d["id"])
	db.Close()
	if e != nil {
		t.Fatal(e)
	}
	p := usbParams(d)
	maps.Copy(p, object{"serial": "BOARD-1", "prepare_only": true, "binding_revision": 1, "request_id": randomID(), "url": streamLink})
	run := func(m object) string { return text(child(f.call(t, "flash-stream", m, 202), "task"), "id") }
	direct := maps.Clone(p)
	delete(direct, "prepare_only")
	delete(direct, "binding_revision")
	refusal := f.call(t, "flash-stream", direct, 409)
	if refusal["code"] != "stream-prepare-required" || refusal["target_generation"] != p["target_generation"] || !strings.Contains(text(refusal, "error"), "prepare_stream_flash") {
		t.Fatal(refusal)
	}
	id := run(p)
	task := f.waitJob(t, id)
	receipt := child(child(task, "result"), "stream_preparation")
	if task["state"] != "completed" || receipt["system_storage"] != "mmc:0" || run(p) != id || prepares.Load() != 1 || writes.Load() != 0 {
		t.Fatal(task)
	}
	delete(p, "prepare_only")
	delete(p, "binding_revision")
	p["request_id"], p["prepared_stream_from"], p["target_generation"] = randomID(), id, receipt["target_generation"]
	p["system_storage"] = receipt["system_storage"]
	for k, v := range (object{"system_storage": "auto", "url": "https://images.example.test/k3/other.tar", "reset_after": false, "target_generation": d["generation"], "prepared_stream_from": randomID()}) {
		bad := maps.Clone(p)
		bad[k] = v
		f.call(t, "flash-stream", bad, 409)
	}
	next := run(p)
	if row := f.waitJob(t, next); row["state"] != "completed" || prepares.Load() != 1 || writes.Load() != 1 || run(p) != next {
		t.Fatal(row)
	}
	p["request_id"] = randomID()
	f.call(t, "flash-stream", p, 409)
}

func TestStreamUsesCurrentStorageInventory(t *testing.T) {
	for _, tc := range []string{"inspected", "unknown", "automatic", "explicit", "missing-default", "changed", "nor-only", "wrong-receipt", "wrong-layout"} {
		t.Run(tc, func(t *testing.T) {
			f := apiStation(t, false)
			f.s.config.FlashFlags = func(context.Context) map[string]bool { return map[string]bool{"stream_flash_v2": true} }
			var scans, writes atomic.Int32
			p := f.diskSetup(t, func(_ context.Context, op string, q object, _ stationflash.EventSink) (object, error) {
				switch op {
				case "nor-read-profile":
					return maps.Clone(child(q, "profile")), nil
				case "storage-inventory":
					n := scans.Add(1)
					raw := diskInventoryFixture()
					other := maps.Clone(raw["storages"].([]any)[0].(object))
					other["id"] = "scsi:0"
					raw["storages"] = append(raw["storages"].([]any), other)
					raw["default_storage"] = "scsi:0"
					if tc == "missing-default" {
						delete(raw, "default_storage")
					}
					if tc == "changed" && n == 2 {
						raw["storages"] = []any{other}
					}
					return raw, nil
				case "stream-flash":
					writes.Add(1)
					disk := "scsi:0"
					if tc == "explicit" {
						disk = "nvme:0"
					}
					if tc != "nor-only" && q["system_storage"] != disk {
						t.Errorf("selected %v, want %s", q["system_storage"], disk)
					}
					if tc == "wrong-layout" {
						sha := strings.Repeat("a", 64)
						return nil, &stationflash.Failure{Code: "stream-layout-builtin-available", Outcome: object{
							"system_disk": "nvme:0", "recommended_layout": sha,
							"builtin_layouts": []any{object{"name": "layout.bin", "family": "debian", "archive_sha256": sha}}}}
					}
					if tc == "nor-only" {
						return object{"ok": true, "write_result": "completed", "media_written": streamWrittenFixture("")}, nil
					}
					if tc == "wrong-receipt" {
						disk = "nvme:0"
					}
					return object{"ok": true, "write_result": "completed", "system_disk": disk}, nil
				}
				t.Errorf("unexpected operation %s", op)
				return nil, context.Canceled
			})
			if tc == "inspected" || tc == "changed" {
				id := text(child(f.call(t, "task-start", p, 202), "task"), "id")
				task := f.waitJob(t, id)
				if task["state"] != "completed" {
					t.Fatal(task)
				}
				p["target_generation"] = child(task, "result")["target_generation"]
			}
			for _, k := range []string{"kind", "binding_revision", "inventory_only", "read_system"} {
				delete(p, k)
			}
			p["request_id"], p["url"] = randomID(), streamLink
			switch tc {
			case "inspected", "unknown":
				p["system_storage"] = "usb:0"
			case "changed", "explicit":
				p["system_storage"] = "nvme:0"
			case "nor-only":
				p["media"] = []string{"nor"}
			}
			if tc == "inspected" {
				resp := f.call(t, "flash-stream", p, 409)
				if resp["code"] != "storage-not-found" || !strings.Contains(text(resp, "error"), "storage usb:0 not found; available: nvme:0, scsi:0") || len(resp["available"].([]any)) != 2 || scans.Load() != 1 || writes.Load() != 0 {
					t.Fatalf("refusal %+v, scans %d, writes %d", resp, scans.Load(), writes.Load())
				}
				return
			}
			run := func() string { return text(child(f.call(t, "flash-stream", p, 202), "task"), "id") }
			id := run()
			task := f.waitJob(t, id)
			if run() != id {
				t.Fatal("duplicate task")
			}
			if tc == "automatic" || tc == "explicit" || tc == "nor-only" {
				if writes.Load() != 1 || task["state"] != "completed" || tc == "nor-only" && scans.Load() != 0 {
					t.Fatal(task)
				}
			} else if tc == "wrong-receipt" || tc == "wrong-layout" {
				flash := child(task, "flash")
				if writes.Load() != 1 || task["state"] != "failed" || flash["write_result"] != "partial-or-unknown" || flash["builtin_layout"] != nil {
					t.Fatal(task)
				}
			} else if task["state"] != "failed" || child(task, "flash")["write_result"] != "not-started" || !strings.Contains(text(task, "error"), "available:") || writes.Load() != 0 {
				t.Fatal(task)
			}
		})
	}
}
