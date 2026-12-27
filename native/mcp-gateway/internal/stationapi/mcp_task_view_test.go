package stationapi

import (
	"encoding/json"
	"strings"
	"testing"
)

// Go station clients decode /api/task with UseNumber. Also exercise the
// actual wire shape of arrays and exact offsets larger than 2^53.
func mcpViewWire(t *testing.T, value Object) Object {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	out, err := Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestMCPTaskProgress(t *testing.T) {
	for _, tc := range []struct {
		kind     string
		progress Object
		want     string
	}{
		{"flash", Object{"phase": "writing", "partition": "rootfs", "done": 87, "total": 100, "partition_done": 45, "partition_total": 80}, "写入存储 · rootfs · 当前分区 45/80 字节"},
		{"flash", Object{"phase": "writing-nor", "partition": "secret", "done": 12, "total": 0}, "写入 NOR · 12 字节"},
		{"flash", Object{"phase": "verifying-system", "done": -2}, "回读校验系统盘"},
		{"flash-preview", Object{"phase": "reading-system-metadata", "done": 3, "total": 99}, "读取系统盘版本信息"},
		{"flash-preview", Object{"phase": "awaiting-selection"}, "等待核对写入范围"},
		{"flash", Object{"phase": "writing-eeprom"}, "写入 EEPROM"},
		{"file-upload", Object{"phase": "uploading", "done": int64(9007199254740993)}, "上传文件 · 9007199254740993 字节"},
		{"file-copy", Object{"phase": "verifying", "done": 77, "total": 77, "transfer": Object{}}, "校验传输文件"},
		{"image-download", Object{"phase": "image-download", "done": 90, "total": 100}, "下载镜像 · 90/100 字节"},
		{"case-plan", Object{"phase": "case-plan", "step": 12, "done": 10, "total": 100, "completed_rounds": 2, "total_rounds": 5}, "执行测试计划 · 12/100 步 · 已通过 2/5 轮"},
		{"board-test", Object{"phase": "board-test-round", "done": 12, "total": 0}, "执行板卡用例 · 已通过 12 轮"},
		{"team-plan", Object{"phase": "waiting-team-plan", "done": 0, "total": 1000}, "等待团队测试结果"},
		{"serial-command", Object{"phase": "waiting-probe-response"}, "等待串口回执"},
		{"ssh-command", Object{"phase": "secret"}, "等待命令退出回执"},
		{"other", Object{"phase": "secret"}, "任务执行中"},
	} {
		tc.progress["name"], tc.progress["message"] = "secret", "secret"
		task := mcpViewWire(t, Object{"kind": tc.kind, "state": "running", "error": "secret", "progress": tc.progress})
		if got := MCPTaskProgress(task); got != tc.want {
			t.Errorf("%v got %q, want %q", tc.kind, got, tc.want)
		}
		task["cancel_requested"] = true
		if got := MCPTaskProgress(task); got != "已请求取消，等待安全停止" {
			t.Fatalf("reported a premature cancellation %q", got)
		}
	}
}

func TestMCPTaskCommandResult(t *testing.T) {
	for _, channel := range []string{"serial", "adb", "ssh"} {
		key := channel + "_receipt"
		for _, tc := range []struct {
			exit   any
			clean  any
			redact bool
			failed bool
		}{
			{0, true, false, false}, {7, true, false, true}, {nil, true, false, true},
			{0, false, false, true}, {0, nil, false, true}, {0, true, true, false},
		} {
			src := Object{"state": "exited", "exit_code": tc.exit, "command": "secret", "command_hmac": "secret",
				"serial_window": Object{"connection_id": "original", "start_off": 0}, "stdout": "hello",
				"stderr": strings.Repeat("测", 4096), "stderr_truncated_bytes": 16384, "stderr_artifact_id": generation,
				"output_redacted": tc.redact, "identity_channel": "uart"}
			task := mcpViewWire(t, Object{"id": taskID, "kind": channel + "-command", "state": "completed", "outcome": "observed",
				"request_id": request, "result": Object{key: src, "cleanup_confirmed": tc.clean}})
			out, failed := MCPTaskResult(task)
			if failed != tc.failed || obj(obj(out, "receipt"), "arguments")["task_id"] != taskID {
				t.Fatalf("%s exit=%v clean=%v got %v", channel, tc.exit, tc.clean, failed)
			}
			receipt := obj(obj(obj(out, "task"), "result"), key)
			if !has(receipt, "exit_code") || receipt["exit_code"] != obj(obj(task, "result"), key)["exit_code"] || has(receipt, "command") || has(receipt, "command_hmac") || obj(receipt, "serial_window")["connection_id"] != "original" {
				t.Fatal("command evidence missing or private fields returned")
			}
			if tc.redact {
				if has(receipt, "stdout") || has(receipt, "stderr") || has(receipt, "stderr_artifact_id") || has(out, "artifacts") {
					t.Fatal("returned redacted output")
				}
			} else if receipt["stdout"] != "hello" || receipt["output_truncated"] != true || receipt["stderr_artifact_id"] != generation ||
				receipt["stderr_truncated_bytes"] != json.Number("16384") || len([]rune(str(receipt, "stderr"))) != 1536 ||
				obj(obj(obj(out, "artifacts"), "stderr"), "arguments")["artifact_id"] != generation {
				t.Fatal("lost stream, truncation or archive reference")
			}
			if obj(obj(task, "result"), key)["stderr"] != src["stderr"] {
				t.Fatal("projection changed original output")
			}
		}
	}
}

func TestMCPTaskOutcome(t *testing.T) {
	for _, tc := range []struct {
		state, outcome string
		result         Object
		failed         bool
	}{
		{"completed", "acknowledged", Object{"write_result": "completed", "verify_result": "not-requested"}, false},
		{"completed", "unknown", Object{"ok": true}, true},
		{"completed", "not-issued", Object{}, true},
		{"completed", "observed", Object{"ok": false}, true},
		{"completed", "observed", Object{"may_still_be_running": true}, true},
		{"completed", "verified", Object{"desktop_cleanup_confirmed": false}, true},
		{"completed", "observed", Object{"exit_code": 5}, true},
		{"completed", "observed", Object{"verify_result": "failed"}, true},
		{"completed", "observed", Object{"component_results": Object{"system": Object{"verify_result": "failed"}}}, true},
		{"failed", "observed", Object{"ok": true}, true},
		{"interrupted", "unknown", Object{"cleanup_confirmed": false}, true},
		{"cancelled", "not-issued", Object{}, true},
	} {
		task := mcpViewWire(t, Object{"state": tc.state, "outcome": tc.outcome, "result": tc.result})
		out, failed := MCPTaskResult(task)
		if tc.failed != failed || out["summary"] != MCPTaskProgress(task) || obj(out, "task")["outcome"] != tc.outcome {
			t.Errorf("unexpected outcome %v %v", failed, out)
		}
	}
}

func TestMCPTaskFlashResult(t *testing.T) {
	for _, disk := range []string{"mmc:2", "nvme:0"} {
		inventory := Object{"inventory_scope": "physical", "read_only": true, "storages": []Object{{"id": disk, "capacity_verified": true, "capacity_source": "block-count"}}}
		flash := Object{"operation": "stream-prepare", "prepared_target_generation": generation, "request_serial": serial, "storage_inventory": inventory, "prepared_loader_observed": true}
		prepared := Object{"target_id": taskID, "target_generation": generation, "serial": serial, "source_url": "https://example.test/secret",
			"system_storage": disk, "media": []string{"nor", "system"}, "reset_after": false, "verify_archive": true}
		task := Object{"id": taskID, "kind": "flash-preview", "state": "completed", "outcome": "observed", "flash_targets": []Object{{"target_id": taskID, "generation": "before"}},
			"flash": flash, "result": Object{"stream_preparation": prepared, "write_result": "not-started"}}
		out, failed := MCPTaskResult(mcpViewWire(t, task))
		row := obj(mcpViewWire(t, out), "task")
		p := obj(obj(row, "result"), "stream_preparation")
		storage := list(obj(obj(row, "flash"), "storage_inventory"), "storages")[0].(Object)
		if failed || p["target_generation"] != generation || p["serial"] != serial || p["system_storage"] != disk || len(list(p, "media")) != 2 || has(p, "source_url") ||
			storage["id"] != disk || storage["capacity_verified"] != true || obj(out, "events")["tool"] != "get_flash_events" {
			t.Fatal(out)
		}
		flash["recovery_required"] = true
		flash["failure"] = Object{"code": "readback", "command": "secret"}
		task["state"], task["outcome"], task["kind"] = "interrupted", "unknown", "flash"
		task["result"] = Object{"write_result": "partial-or-unknown", "verify_result": "not-completed",
			"component_results": Object{"nor": Object{"write_result": "completed"}, "system": Object{"write_result": "partial-or-unknown"}},
			"media_written":     Object{"nor": Object{"target": "nor", "partition_table": "table", "writes": []Object{{"partition": "uboot"}}}}}
		out, failed = MCPTaskResult(mcpViewWire(t, task))
		row = obj(out, "task")
		result := obj(row, "result")
		if !failed || !strings.Contains(str(out, "summary"), "请勿重试") || has(obj(obj(row, "flash"), "failure"), "command") ||
			obj(obj(result, "component_results"), "system")["write_result"] != "partial-or-unknown" || obj(obj(result, "media_written"), "nor")["target"] != "nor" || has(obj(result, "media_written"), "system") {
			t.Fatal(out)
		}
	}
}

func TestMCPTaskLocalFlashPreviewAndFiles(t *testing.T) {
	plan := Object{"plan_id": taskID, "artifact_id": "system", "firmware_artifact_id": "firmware", "target_storage": "mmc:2", "target_generation": generation, "board_serial": "BOARD-1",
		"writes":   []Object{{"storage": "nor", "partition": "uboot", "size": 1024, "path": "secret"}, {"storage": "mmc:2", "partition": "rootfs", "size": 2048}},
		"warnings": []string{"review"}}
	out, failed := MCPTaskResult(mcpViewWire(t, Object{"kind": "flash-preview", "state": "completed", "outcome": "observed", "result": Object{"plan": plan}}))
	p := obj(obj(obj(mcpViewWire(t, out), "task"), "result"), "plan")
	writes := list(p, "writes")
	if p["board_serial"] != "BOARD-1" || p["target_generation"] != generation {
		t.Fatal("preview lost target identity", p)
	}
	if failed || p["plan_id"] != taskID || p["firmware_artifact_id"] != "firmware" || p["target_storage"] != "mmc:2" || len(writes) != 2 || has(writes[0].(Object), "path") || len(list(p, "warnings")) != 1 {
		t.Fatal(out)
	}
	data := Object{"artifact_id": generation, "size": 65536, "sha256": "hash", "transfer": Object{"destination": Object{"bytes": 65536, "verified_bytes": 65536, "attempted_bytes": 65536}, "stages": []string{"secret"}}}
	out, failed = MCPTaskResult(mcpViewWire(t, Object{"kind": "file-download", "state": "completed", "outcome": "verified", "result": data}))
	result := obj(obj(out, "task"), "result")
	transfer := obj(result, "transfer")
	if failed || result["artifact_id"] != generation || result["sha256"] != "hash" || has(transfer, "stages") ||
		obj(transfer, "destination")["verified_bytes"] != json.Number("65536") || obj(obj(out, "artifacts"), "file")["tool"] != "read_download_artifact" {
		t.Fatal(out)
	}
}

func TestMCPTaskBoundedReport(t *testing.T) {
	report := make([]Object, 180)
	for i := range report {
		report[i] = Object{"step": i + 1, "kind": "titanx", "state": "completed", "case_id": i + 1, "completed_rounds": 100, "total_rounds": 100,
			"attempts": []Object{{"task_id": taskID, "status": "completed"}}, "script": "secret"}
	}
	report[179]["state"] = "failed"
	data := Object{"report": report, "report_artifact_id": generation, "serial_artifact_id": "serial", "first_issue": Object{"round": 1, "status": "failed", "command": "secret"}}
	task := mcpViewWire(t, Object{"id": taskID, "request_id": request, "state": "failed", "kind": "case-plan", "outcome": "observed", "result": data})
	out, failed := MCPTaskResult(task)
	raw, err := json.Marshal(out)
	result := obj(obj(mcpViewWire(t, out), "task"), "result")
	rows := list(result, "report")
	if err != nil || !failed || len(raw) > 20<<10 || out["truncated"] != true || len(rows) != 1 || rows[0].(Object)["step"] != json.Number("180") ||
		result["report_artifact_id"] != generation || has(obj(result, "first_issue"), "command") || obj(obj(out, "receipt"), "arguments")["task_id"] != taskID {
		t.Fatal("missing bounded result, final step or recovery reference", len(raw))
	}
	task["error"] = strings.Repeat("\x00", 1<<20)
	out, failed = MCPTaskResult(task)
	raw, err = json.Marshal(out)
	if !failed || err != nil || len(raw) > 20<<10 || obj(out, "task")["id"] != taskID || out["truncated"] != true ||
		obj(obj(obj(out, "artifacts"), "report"), "arguments")["artifact_id"] != generation || has(obj(out, "artifacts"), "serial") {
		t.Fatal("oversize fallback lost task or exceeded budget", len(raw))
	}
}

func TestMCPToolTaskBootPublication(t *testing.T) {
	for _, change := range []string{"port-hold", "observed", "missing", "other-board", "other-connection", "other-generation", "unacknowledged", "other-proof", "wrong-kind"} {
		t.Run(change, func(t *testing.T) {
			target := Object{"serial": serial, "target_id": taskID, "target_generation": generation}
			board := Object{"serial": serial, "connection_id": "original"}
			proof := Object{"serial": serial, "target_generation": generation, "verified": false, "source": "board-binding", "attachment_proof": "port-hold"}
			data := Object{"control_result": "acknowledged", "flash_target": target, "serial_evidence": proof}
			task := Object{"id": taskID, "kind": "hardware-enter-download", "request_id": request, "state": "completed", "outcome": "observed", "targets": []Object{board},
				"flash_targets": []Object{{"target_id": taskID, "generation": generation}}, "board_targets": []string{serial},
				"result": data, "flash": Object{"resolve_flash_target": true}}
			switch change {
			case "observed":
				proof["verified"], proof["source"], proof["attachment_proof"] = true, "eeprom", "eeprom"
			case "missing":
				delete(data, "flash_target")
			case "other-board":
				target["serial"] = "OTHER"
			case "other-connection":
				board["connection_id"] = ""
			case "other-generation":
				target["target_generation"] = taskID
			case "unacknowledged":
				data["control_result"] = "written"
			case "other-proof":
				proof["target_generation"] = taskID
			case "wrong-kind":
				task["kind"] = "hardware-reset"
			}
			out, failed := MCPToolTaskResult("reboot_to_bootrom", mcpViewWire(t, task))
			if change == "port-hold" || change == "observed" {
				if failed || out["ok"] != true || obj(out, "flash_target")["target_generation"] != generation || obj(out, "serial_evidence")["verified"] != proof["verified"] || out["stage"] != "unknown" {
					t.Fatal(out)
				}
			} else if !failed || out["ok"] != false || out["flash_target"] != nil || has(obj(obj(out, "task"), "result"), "flash_target") {
				t.Fatal("accepted an unverified USB handoff", out)
			}
		})
	}
}

func TestMCPToolTaskPreviewHandoff(t *testing.T) {
	const sourceGeneration = "00112233445566778899aabb"
	for _, tool := range []string{"preview_flash", "prepare_stream_flash"} {
		for _, chip := range []string{"k1", "k3"} {
			t.Run(tool+"/"+chip, func(t *testing.T) {
				digest := strings.Repeat("d", 64)
				flash := Object{"target_id": taskID, "target_generation": sourceGeneration, "request_serial": serial, "binding_revision": 1,
					"bootrom_preview": true, "bootrom_chip": chip, "prepared_target_generation": generation, "prepared_loader_observed": true}
				data := Object{"ok": true}
				child := Object{"target_id": taskID, "target_generation": generation, "binding_revision": 1}
				task := Object{"id": taskID, "kind": "flash-preview", "state": "completed", "outcome": "observed", "request_id": request, "result": data,
					"flash": flash, "flash_targets": []Object{{"target_id": taskID, "generation": sourceGeneration}}}
				field := "plan"
				if tool == "preview_flash" {
					data["requires_prepare"] = false
					flash["plan_id"], flash["plan_digest"] = taskID, digest
					child["id"], child["plan_id"], child["digest"], child["ready"] = taskID, taskID, digest, true
					child["warnings"] = []string{strings.Repeat("large", 8192)}
				} else {
					field = "stream_preparation"
					flash["operation"], flash["prepared_k1_disk_loader"] = "stream-prepare", chip == "k1"
					flash["stream_options"] = Object{"media": []string{"nor"}}
					data["write_result"] = "not-started"
					child["source_url"], child["source_sha256"], child["memory_budget"] = "https://images.example.test/image.zip", digest, 1<<30
					child["serial"], child["system_storage"], child["media"], child["reset_after"], child["verify_archive"] = serial, "auto", []string{"nor"}, false, true
				}
				data[field] = child
				out, failed := MCPToolTaskResult(tool, mcpViewWire(t, task))
				projected := obj(obj(obj(out, "task"), "result"), field)
				if failed || projected["target_generation"] != generation || projected["target_id"] != taskID || has(projected, "source_url") ||
					tool == "preview_flash" && (projected["plan_id"] != taskID || out["truncated"] != true) {
					t.Fatal("lost valid handoff", failed)
				}
				child["target_generation"] = sourceGeneration
				if out, failed = MCPToolTaskResult(tool, mcpViewWire(t, task)); !failed || has(obj(obj(out, "task"), "result"), field) {
					t.Fatal("stale handoff accepted")
				}
				child["target_generation"] = generation
				child["binding_revision"] = 2
				if out, failed = MCPToolTaskResult(tool, mcpViewWire(t, task)); !failed ||
					has(obj(obj(out, "task"), "flash"), "plan_id") || has(obj(obj(out, "task"), "result"), "ok") {
					t.Fatal("published a reusable plan with a different binding revision")
				}
				child["binding_revision"] = 1
				if tool == "preview_flash" {
					child["ready"] = false
				} else {
					delete(child, "verify_archive")
				}
				if _, failed = MCPToolTaskResult(tool, mcpViewWire(t, task)); !failed {
					t.Fatal("accepted incomplete preparation")
				}
				if tool == "preview_flash" {
					child["ready"] = true
				} else {
					child["verify_archive"] = true
				}
				flash["plan_id"], flash["request_serial"] = generation, "OTHER"
				if _, failed = MCPToolTaskResult(tool, mcpViewWire(t, task)); !failed {
					t.Fatal("changed plan or serial accepted")
				}
			})
		}
	}
}

func TestMCPToolTaskSequenceAndPlan(t *testing.T) {
	flash := Object{"operation": "fastboot-sequence", "fastboot_sequence": Object{"script": "getvar serialno\ncontinue", "step_count": 2},
		"storage_writes": "none", "step_receipts": []Object{{"command": "secret"}}}
	data := Object{"steps_completed": 2, "cleanup_confirmed": true}
	task := Object{"kind": "flash-inspect", "id": taskID, "request_id": request, "outcome": "observed", "state": "completed", "result": data,
		"flash": flash, "flash_targets": []Object{{"target_id": taskID, "generation": generation}}}
	out, failed := MCPToolTaskResult("run_fastboot_sequence", mcpViewWire(t, task))
	raw, _ := json.Marshal(out)
	if failed || out["ok"] != true || out["steps_completed"] != json.Number("2") || out["storage_writes"] != "none" ||
		obj(out, "events")["tool"] != "get_flash_events" || strings.Contains(string(raw), "getvar") || strings.Contains(string(raw), "secret") {
		t.Fatal(out)
	}
	data["steps_completed"] = 1
	if _, failed = MCPToolTaskResult("run_fastboot_sequence", mcpViewWire(t, task)); !failed {
		t.Fatal("accepted an incomplete sequence")
	}
	// wait-usb updates the current target while retaining the original
	// flash_targets row. A stale enumeration cannot be offered for reuse.
	next := Object{"serial": serial, "target_id": generation, "target_generation": taskID}
	flash["target_id"], flash["target_generation"], flash["board_serial"] = taskID, generation, serial
	flash["current_target"] = Object{"target_id": generation, "target_generation": taskID}
	data["steps_completed"], data["flash_target"] = 2, next
	if out, failed = MCPToolTaskResult("run_fastboot_sequence", mcpViewWire(t, task)); failed || obj(out, "flash_target")["target_generation"] != taskID {
		t.Fatal("lost the re-enumerated target", out)
	}
	next["target_generation"] = generation
	if out, failed = MCPToolTaskResult("run_fastboot_sequence", mcpViewWire(t, task)); !failed || has(out, "flash_target") {
		t.Fatal("published a stale generation", out)
	}
	step := Object{"step": 1, "state": "completed", "kind": "flash", "plan_id": taskID, "target_generation": generation,
		"attempts": []Object{{"task_id": taskID, "request_id": request, "status": "completed"}}}
	task = Object{"id": taskID, "kind": "case-plan", "request_id": request, "outcome": "verified", "state": "completed", "result": Object{"report": []Object{step}}}
	out, failed = MCPToolTaskResult("run_test_plan", mcpViewWire(t, task))
	rows := list(obj(obj(mcpViewWire(t, out), "task"), "result"), "report")
	if failed || out["ok"] != true || out["pending"] != false || out["task_id"] != taskID || len(rows) != 1 || rows[0].(Object)["plan_id"] != taskID ||
		list(rows[0].(Object), "attempts")[0].(Object)["request_id"] != request {
		t.Fatal(out)
	}
}

func TestMCPToolTaskSlotIdentity(t *testing.T) {
	for _, mode := range []string{"saved", "pending-save", "identity-bound-slot-unsaved", "serial-controller", "pair", "mismatch", "failed"} {
		t.Run(mode, func(t *testing.T) {
			slot := Object{"slot_number": 2, "controller": "controller", "slot_digest": "digest"}
			control := Object{"provider": "home-assistant", "controller": "controller", "acknowledged": true, "slot": 2}
			usb := Object{"target_id": taskID, "target_generation": generation, "endpoint": "1-2", "fingerprint": "private"}
			flash := Object{"slot_control": slot, "slot_evidence": Object{"reader": generation, "usb": usb}, "attempt_id": request}
			data := Object{"control_result": "acknowledged", "control": control, "cleanup_confirmed": true, "key": "fixture", "serial": serial,
				"identity_task_id": generation, "flash_usb": "1-2", "flash_target": Object{"target_id": taskID, "target_generation": generation, "serial": serial},
				"slot_binding": Object{"state": mode}, "diagnosis": Object{"code": "identified", "debug": "private"}}
			task := Object{"id": taskID, "kind": "hardware-enter-download", "request_id": request, "state": "completed", "outcome": "observed",
				"targets": []Object{{"connection_id": generation, "serial": ""}}, "board_targets": []string{serial},
				"flash_targets": []Object{{"target_id": taskID, "generation": generation}}, "flash": flash, "result": data}
			switch mode {
			case "pair":
				delete(data, "flash_target")
				delete(data, "slot_binding")
				delete(task, "flash_targets")
				delete(task, "board_targets")
				data["serial"], data["identity_status"] = "", "pending"
				data["paired"] = Object{"connection_id": generation, "target_id": taskID, "target_generation": generation, "usb_endpoint": "1-2", "slot_digest": "digest"}
				data["diagnosis"] = Object{"code": "pair-only-pending-serial", "target_id": taskID, "target_generation": generation, "usb_path": "1-2"}
			case "serial-controller":
				delete(data, "slot_binding")
				control["provider"], slot["provider"], slot["prior_serial"] = "esphome-board", "esphome-board", serial
			case "mismatch":
				usb["target_generation"] = taskID
			case "failed":
				task["state"] = "failed"
				data["diagnosis"] = Object{"code": "echo-not-seen", "message": "private"}
			}
			out, failed := MCPToolTaskResult("identify_board_at_control_slot", mcpViewWire(t, task))
			got := obj(obj(out, "task"), "result")
			raw, _ := json.Marshal(out)
			if strings.Contains(string(raw), "private") || failed != (mode == "mismatch" || mode == "failed" || mode == "identity-bound-slot-unsaved") {
				t.Fatal("wrong identity result", out)
			}
			switch mode {
			case "pair":
				if got["serial"] != "" || got["identity_status"] != "pending" || obj(got, "paired")["connection_id"] != generation || has(got, "flash_target") {
					t.Fatal("claimed a board on a pair-only receipt", out)
				}
			case "mismatch", "failed":
				if has(got, "flash_target") || obj(got, "diagnosis")["code"] == nil {
					t.Fatal("lost diagnosis or offered stale target", out)
				}
			default:
				if got["serial"] != serial || got["identity_task_id"] != generation || obj(got, "flash_target")["target_generation"] != generation ||
					mode != "serial-controller" && obj(got, "slot_binding")["state"] != mode {
					t.Fatal("identity and wiring evidence missing", out)
				}
			}
		})
	}
}

func TestMCPToolTaskSlotBatch(t *testing.T) {
	for _, mode := range []string{"bound", "rotated", "failed", "skipped", "conflict", "timeout", "duplicate"} {
		t.Run(mode, func(t *testing.T) {
			batch := Object{"controller": "fixture", "slots": []Object{{"slot": 0}, {"slot": 2}}}
			slot := func(n int, serial string) Object {
				return Object{"slot": n, "controller": "fixture", "serial": serial, "status": "bound", "port_alias": "fixture",
					"slot_binding": Object{"state": "saved"}, "identity": Object{"serial": serial, "connection_id": generation},
					"restore": Object{"requested": true, "result": "reset", "verification": "linux", "verified": true},
					"usb":     Object{"endpoint": "1-2", "linked": false, "internal": "private"}}
			}
			second := slot(2, "BOARD-2")
			switch mode {
			case "timeout":
				second["restore"] = Object{"requested": true, "result": "reset", "verification": "timeout", "verified": false}
			case "duplicate":
				second["slot"] = 0
			default:
				second["status"] = mode
			}
			data := Object{"controller": "fixture", "operation": "identify-batch", "allow_agent": false, "restore_os": true,
				"summary": Object{"planned": 2}, "slots": []Object{slot(0, serial), second}}
			task := Object{"id": taskID, "kind": "hardware-enter-download", "request_id": request, "state": "running", "outcome": "observed",
				"targets": []Object{{"connection_id": taskID}}, "result": data, "flash": Object{"attempt_id": request, "identify_batch": batch},
				"progress": Object{"phase": "restoring-board-os", "slot": 2, "done": 2, "total": 2}}
			if got := MCPTaskProgress(mcpViewWire(t, task)); got != "槽位 2 · 复位并核对系统启动 · 首轮已处理 2/2 个槽位" {
				t.Fatal("the probe count is not a successful bind count", got)
			}
			task["state"] = "completed"
			out, failed := MCPToolTaskResult("identify_boards_at_control_slots", mcpViewWire(t, task))
			if failed != (mode != "bound" && mode != "rotated") {
				t.Fatal("partial identification not distinguished", out)
			}
			if mode == "duplicate" {
				return
			}
			rows := list(mcpViewWire(t, out), "slots")
			result := obj(obj(out, "task"), "result")
			if len(rows) != 2 || result["allow_agent"] != false || obj(result, "summary")["planned"] != json.Number("2") ||
				has(obj(rows[0].(Object), "usb"), "internal") || obj(rows[1].(Object), "restore")["verified"] != (mode != "timeout") {
				t.Fatal("lost per-slot evidence", out)
			}
		})
	}
}
