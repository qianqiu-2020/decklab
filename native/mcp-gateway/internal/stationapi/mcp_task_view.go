package stationapi

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"strings"

	"decklab/mcp-gateway/internal/stationflash"
)

// Status messages may be shown outside the authorized tool result. Only use
// fixed labels, measured counters and known partition names here. In particular
// phase, name, error, URLs, commands and log lines can contain user input.
var mcpPartition = regexp.MustCompile(`(?i)^(?:boot|rootfs|system|userdata|vendor|recovery|kernel|dtb|env|uboot|u-boot|opensbi|fsbl|ssbl|bl31|firmware|esp|gpt|ec)(?:_[ab])?$`)

var mcpStages = map[string]string{
	"checking-probe-settings": "检查探测设置", "acquiring-console": "等待串口输入权限",
	"checking-shell": "检查串口 Shell", "verifying-command": "发送并回读校验串口命令",
	"sending-probe": "发送串口命令", "waiting-probe-response": "等待串口回执",
	"reading-probe-result": "解析探测结果", "applying-probe-result": "核对板卡身份",
	"checking-session-target": "核对板卡和会话", "reading-ssh-address-from-console": "通过串口读取 SSH 地址",
	"found-ssh-address": "已找到 SSH 地址", "authenticating-ssh-explicit": "核对 SSH 身份", "session-ready": "终端已就绪",
	"opening-ssh-terminal": "打开 SSH 终端", "opening-adb-terminal": "打开 ADB 终端",
	"listing-adb-usb": "枚举 ADB 设备", "matching-adb-board": "核对 ADB 板卡身份", "waiting-adb-recovery": "等待 ADB 连接恢复",
	"checking-board-control-target": "核对板卡和控制权限", "preparing-board-controller": "准备控制器",
	"sending-board-control": "发送控制请求", "board-controller-acknowledged": "已收到控制器回执",
	"recording-existing-usb-targets": "记录已有 USB 设备", "checking-usb-identity": "等待新 USB 连接并核对板卡",
	"reading-board-serial": "读取板卡序列号", "waiting-slot-boot": "等待板卡启动",
	"inspection-pending": "核对 USB 探测目标", "board-usb-identity-verified": "已核对 USB 板卡身份",
	"observing-boot-output": "观察启动输出", "checking-new-usb": "核对新 USB 设备", "checking-uart-echo": "核对串口回显",
	"pairing-usb-uart": "配对串口和 USB", "classifying-wiring": "核对接线", "wiring-identified": "已核对接线",
	"preparing-batch-slot": "准备识别槽位", "finishing-batch-slot": "整理探测结果", "committing-batch": "检查重复板号",
	"binding-batch-slot": "绑定板卡", "saving-batch-slot": "保存槽位", "restoring-board-os": "复位并核对系统启动",
	"batch-finished": "整理槽位回执",
	"checking":       "检查传输条件", "uploading": "上传文件", "downloading": "下载文件", "copying": "复制文件",
	"creating-team-plan": "创建团队测试计划", "verifying-team-plan": "核对测试用例和板卡",
	"starting-team-plan": "启动团队测试计划", "waiting-team-plan": "等待团队测试结果", "reading-team-results": "读取逐轮结果",
	"board-test-round": "执行板卡用例", "board-test-completed": "整理用例回执",
	"connecting-image-server": "连接镜像服务器", "waiting-image-response": "等待镜像服务器响应",
	"reserving-image-cache": "预留镜像缓存", "image-download": "下载镜像", "sealing-image-cache": "核对并保存镜像",
	"importing-image": "导入镜像", "copying-image-directory": "复制镜像目录", "preparing-image": "准备镜像",
	"checking-upload": "核对上传文件", "checking-image-sha256": "核对镜像 SHA-256", "checking-image": "核对写入计划与载荷",
	"expanding-image": "解压镜像", "checking-payloads": "校验包内文件", "checking-layout": "核对存储布局",
	"reading-payload-metadata": "读取分区信息", "sealing-preview": "保存预览", "preparing-loader": "加载临时刷机器",
	"reading-nor": "读取 NOR", "reading-system-layout": "读取系统盘分区表", "reading-system-metadata": "读取系统盘版本信息",
	"awaiting-selection": "等待核对写入范围", "streaming-image": "读取镜像压缩包", "writing-gpt": "写入系统盘分区表",
	"writing-nor": "写入 NOR", "writing": "写入存储", "verifying": "校验数据", "verifying-nor": "回读校验 NOR",
	"verifying-system": "回读校验系统盘", "resetting": "正在复位板卡", "waiting-ssh-restore": "等待新系统启动",
	"restoring-ssh-key": "恢复 SSH 免密登录", "writing-boot-priority": "保存启动介质设置",
	"reading-eeprom": "读取 EEPROM", "writing-eeprom": "写入 EEPROM",
	"ramboot-identify": "核对板型与内存", "ramboot-prepare": "准备内存镜像", "ramboot-transfer": "传送并核验内存载荷",
	"ramboot-handoff": "交接给临时系统",
}

func mcpCount(p Object, done, total, unit string) string {
	n, ok := number64(p, done)
	if !ok || n < 0 {
		return ""
	}
	if size, ok := number64(p, total); ok && size > 0 && n <= size {
		return fmt.Sprintf("%d/%d %s", n, size, unit)
	}
	return fmt.Sprintf("%d %s", n, unit)
}

func mcpWorking(task Object) string {
	if pendingMCPSelection(task) != nil {
		return "等待核对写入范围"
	}
	p := obj(task, "progress")
	phase := str(p, "phase")
	label := mcpStages[phase]
	if obj(task, "result")["operation"] == "identify-batch" {
		if label == "" {
			label = "批量识别板卡"
		}
		if slot, ok := number64(p, "slot"); ok && slot >= 0 && slot <= 3 {
			label = fmt.Sprintf("槽位 %d · %s", slot, label)
		}
		// done is pass one only. Bindings and OS restore follow the probes.
		if count := mcpCount(p, "done", "total", "个槽位"); count != "" {
			label += " · 首轮已处理 " + count
		}
		return label
	}
	switch phase {
	case "case-plan":
		label = "执行测试计划"
		if step, ok := number64(p, "step"); ok && step > 0 {
			label += " · " + mcpCount(p, "step", "total", "步")
		}
		if rounds := mcpCount(p, "completed_rounds", "total_rounds", "轮"); rounds != "" {
			label += " · 已通过 " + rounds
		}
	case "board-test-round", "board-test-completed":
		if rounds := mcpCount(p, "done", "total", "轮"); rounds != "" {
			label += " · 已通过 " + rounds
		}
	case "writing", "writing-nor", "verifying-system", "verifying-nor", "verifying":
		if name := str(p, "partition"); mcpPartition.MatchString(name) {
			label += " · " + name
		}
		// The outer counters can span multiple partitions. Only the
		// partition counters have been measured against the sealed plan.
		if count := mcpCount(p, "partition_done", "partition_total", "字节"); count != "" {
			return label + " · 当前分区 " + count
		}
		if obj(p, "transfer") != nil {
			return "校验传输文件"
		}
		fallthrough
	case "uploading", "downloading", "copying", "image-download", "importing-image", "copying-image-directory", "streaming-image", "reading-nor":
		if count := mcpCount(p, "done", "total", "字节"); count != "" {
			label += " · " + count
		}
	}
	if label != "" {
		return label
	}
	switch task["kind"] {
	case "ssh-command", "adb-command", "serial-command":
		return "等待命令退出回执"
	case "flash", "flash-preview", "flash-inspect", "nor-backup", "ram-boot":
		if obj(task, "flash")["operation"] == "fastboot-sequence" {
			return "等待 Fastboot 序列回执"
		}
		return "正在执行 USB 任务"
	case "board-test", "team-plan", "case-plan":
		return "正在执行测试"
	case "image-prepare":
		return "正在准备镜像"
	}
	return "任务执行中"
}

// MCPTaskProgress describes one already authorized collector receipt. Never
// infer cancellation, progress or success from a poll or elapsed time.
func MCPTaskProgress(task Object) string {
	message, _ := mcpTaskOutcome(task)
	return message
}

func mcpTaskOutcome(task Object) (string, bool) {
	data, flash := obj(task, "result"), obj(task, "flash")
	switch {
	case task["kind"] == "image-prepare" && task["state"] == "interrupted" && task["image_recovery_pending"] == true:
		return "工位正在自动恢复镜像准备，请继续查询原任务", true
	case data["recovery_required"] == true || flash["recovery_required"] == true ||
		!active(task) && (data["may_still_be_running"] == true || flash["may_still_be_running"] == true):
		return "需核对原任务并确认执行器已停止，请勿重试", true
	case active(task) && task["cancel_requested"] == true:
		return "已请求取消，等待安全停止", true
	case task["state"] == "queued":
		return "任务已排队", true
	case active(task):
		return mcpWorking(task), true
	case imageRetryTaskID(task) != "":
		return "原准备任务已中断，工位已提交重新准备任务，请按 retry_task_id 查询结果", true
	case task["state"] == "interrupted":
		return "任务中断，请核对原任务回执", true
	case data["cleanup_confirmed"] == false || flash["cleanup_confirmed"] == false ||
		data["desktop_cleanup_confirmed"] == false || flash["desktop_cleanup_confirmed"] == false:
		return "任务清理未确认，请核对原任务回执", true
	case task["outcome"] == "unknown":
		return "执行结果未确认，请核对原任务回执", true
	case task["state"] == "cancelled":
		return "任务已取消", true
	case task["state"] == "failed":
		return "任务执行失败", true
	case task["state"] != "completed" || !observed(task):
		return "执行结果未确认，请核对原任务回执", true
	case data["ok"] == false || !absent(data["error"]) || !absent(task["error"]) || !absent(data["download_error"]):
		return "操作未成功，请核对原任务回执", true
	}
	switch task["kind"] {
	case "ssh-command", "adb-command", "serial-command":
		key := strings.TrimSuffix(str(task, "kind"), "-command") + "_receipt"
		receipt := obj(data, key)
		code, known := number64(receipt, "exit_code")
		if task["outcome"] != "observed" || data["cleanup_confirmed"] != true || receipt["state"] != "exited" || !known {
			return "命令退出或清理未确认，请核对原任务回执", true
		}
		if code != 0 {
			return fmt.Sprintf("命令退出码为 %d", code), true
		}
	}
	if code, known := number64(data, "exit_code"); known && code != 0 {
		return fmt.Sprintf("退出码为 %d", code), true
	}
	for _, record := range []Object{data, flash, obj(obj(data, "component_results"), "system"), obj(obj(data, "component_results"), "nor")} {
		if record["write_result"] == "failed" || record["verify_result"] == "failed" || record["boot_result"] == "failed" || record["ec_result"] == "failed" {
			return "设备操作或核验失败，请核对原任务回执", true
		}
	}
	return "任务已完成", false
}

func mcpChild(dst, src Object, key string, names ...string) Object {
	child := obj(src, key)
	if child == nil {
		return nil
	}
	out := flashScalars(child, names...)
	dst[key] = out
	return out
}

// Do not return a partial list of disks, writes or erases. Fetch the original
// get_task receipt before reviewing a plan whose lists did not fit.
func mcpRows(dst, src Object, key string, names ...string) {
	rows := list(src, key)
	if rows == nil {
		return
	}
	if len(rows) > 64 {
		dst[key+"_truncated"] = true
		return
	}
	items := make([]Object, 0, len(rows))
	for _, item := range rows {
		row, _ := item.(Object)
		items = append(items, flashScalars(row, names...))
	}
	dst[key] = items
}

func mcpStorage(dst, src Object) {
	inventory := mcpChild(dst, src, "storage_inventory", "read_only", "inventory_scope", "full_backup",
		"default_storage", "priority_source", "boot_priority_editable", "versions_supported")
	if inventory != nil {
		original := obj(src, "storage_inventory")
		maps.Copy(inventory, pick(original, "unresponsive_slots"))
		mcpRows(inventory, original, "storages", "id", "state", "media_type", "size", "sector_size", "physical_device",
			"capacity_source", "capacity_verified", "error")
	}
	// URL executors report the media actually written independently of
	// component_results. Never derive one medium's success from the other.
	if media := obj(src, "media_written"); media != nil {
		parts := Object{}
		for _, key := range []string{"system", "nor"} {
			if part := mcpChild(parts, media, key, "target", "partition_table"); part != nil {
				mcpRows(part, obj(media, key), "writes", "partition", "size")
			}
		}
		dst["media_written"] = parts
	}
	mcpChild(dst, src, "ssh_key_restore", "status", "channel")
	mcpChild(dst, src, "serial_evidence", "serial", "target_generation", "source", "board_source", "verified", "attachment_proof", "previous_source")
	mcpChild(dst, src, "recovery_confirmation", "confirmed_at", "confirmed_stopped", "process_stopped_confirmed")
	mcpChild(dst, src, "boot_priority_change", "request_id", "state", "expected", "value", "verify_result", "changed", "effective")
}

func mcpFlashResult(row, task, result, data Object) {
	maps.Copy(result, flashScalars(data, "target_id", "target_generation", "operation", "plan_id", "plan_digest", "requires_prepare",
		"written_bytes", "verified_bytes", "readback_bytes", "verification_scope", "system_disk", "layout_source", "eeprom_write_result",
		"priority_source", "value", "effective", "mac", "digest", "handoff", "steps_completed", "control_result"))
	mcpChild(result, data, "flash_target", "target_id", "target_generation", "serial")
	mcpStorage(result, data)
	if plan := mcpChild(result, data, "plan", "id", "plan_id", "digest", "board_serial", "target_id", "target_generation", "binding_revision",
		"ready", "requires_prepare", "mode", "artifact_id", "firmware_artifact_id", "firmware_table", "loader_source",
		"target_storage", "physical_storage", "skip_ec", "verify", "reset_after", "write_layout"); plan != nil {
		original := obj(data, "plan")
		maps.Copy(plan, pick(original, "warnings", "pending_checks"))
		mcpRows(plan, original, "writes", "storage", "component", "partition", "target", "kind", "offset", "size", "sha256")
		mcpRows(plan, original, "erase_ranges", "storage", "component", "name", "id", "offset", "size")
		mcpChild(plan, original, "ec", "state", "version_text")
	}
	if prepared := mcpChild(result, data, "stream_preparation", "target_id", "target_generation", "serial", "binding_revision",
		"source_sha256", "system_storage", "reset_after", "verify_archive", "memory_budget"); prepared != nil {
		maps.Copy(prepared, pick(obj(data, "stream_preparation"), "media"))
	}
	if flash := obj(task, "flash"); flash != nil {
		f := obj(row, "flash")
		if f == nil {
			f = Object{}
			row["flash"] = f
		}
		maps.Copy(f, flashScalars(flash, "operation", "attempt_id", "target_id", "target_generation", "board_serial", "request_serial",
			"binding_revision", "plan_id", "plan_digest", "dispatch_issued", "stream_write_observed", "verify_skip_requested",
			"prepared_loader_observed", "prepared_target_generation", "prepared_k1_disk_loader", "prepared_system_storage",
			"prepared_stream_from", "bootrom_chip", "bootrom_preview", "system_disk", "steps_truncated", "script_truncated", "error_code"))
		mcpChild(f, flash, "fastboot_sequence", "revision", "step_count")
		mcpChild(f, flash, "last_step", "step", "operation", "state", "error", "elapsed_ms")
		mcpChild(f, flash, "current_target", "target_id", "target_generation")
		for _, key := range []string{"nor_before", "nor_after"} {
			if backup := mcpChild(f, flash, key, "layout_digest"); backup != nil {
				mcpChild(backup, obj(flash, key), "artifact", "id", "name", "size", "sha256")
			}
		}
		if offer := mcpChild(f, flash, "builtin_layout", "system_disk", "recommended_sha256"); offer != nil {
			mcpRows(offer, obj(flash, "builtin_layout"), "choices", "name", "family", "archive_sha256")
		}
		if script := str(obj(flash, "fastboot_sequence"), "script"); script != "" && !has(f, "storage_writes") {
			f["storage_writes"] = stationflash.SequenceStorageWrites(script)
		}
		mcpStorage(f, flash)
		copyImageRetry(f, task)
	}
}

func mcpPlanResult(result, data Object) {
	report, _ := result["report"].([]Object)
	steps := list(data, "report")
	for i, row := range report {
		step, _ := steps[i].(Object)
		maps.Copy(row, flashScalars(step, "started", "finished", "case_code", "task_case_id", "project", "stage",
			"target_storage", "target_id", "target_generation", "plan_id", "verify", "skip_ec", "write_count", "team_batch", "batch_index"))
		if !has(row, "attempts") {
			mcpRows(row, step, "attempts", "task_id", "run_id", "request_id", "status", "outcome", "exit_code")
		}
	}
}

func mcpCommandResult(result, data Object) {
	for _, key := range []string{"serial_receipt", "adb_receipt", "ssh_receipt"} {
		receipt, src := obj(result, key), obj(data, key)
		if receipt == nil {
			continue
		}
		maps.Copy(receipt, pick(src, "started_at", "finished_at", "end_off", "adb_exit_code", "ssh_exit_code"))
		mcpChild(receipt, src, "local_case", "id", "name", "revision")
		mcpChild(receipt, src, "serial_window", "connection_id", "start_off")
		if src["output_redacted"] == true || src["command_redacted"] == true {
			continue
		}
		for _, stream := range []string{"stdout", "stderr"} {
			maps.Copy(receipt, pick(src, stream+"_truncated_bytes", stream+"_artifact_id", stream+"_incomplete"))
			if text, ok := src[stream].(string); ok {
				preview, cut := boundedText(text, 1536)
				receipt[stream] = preview
				if cut {
					receipt["output_truncated"] = true
				}
			}
		}
	}
}

func mcpFileResult(dst, src Object) {
	maps.Copy(dst, flashScalars(src, "channel", "source_channel", "destination_channel", "source_device", "destination_device"))
	if transfer := mcpChild(dst, src, "transfer", "direction", "total_bytes", "failed_side", "failed_operation"); transfer != nil {
		for _, side := range []string{"source", "destination"} {
			mcpChild(transfer, obj(src, "transfer"), side, "state", "bytes", "attempted_bytes", "verified_bytes")
		}
	}
}

// Only offer archived streams that survived the receipt's redaction.
// read_download_artifact rechecks the caller's grant on each page.
func mcpArtifactRefs(out, result Object, kind string) {
	refs := Object{}
	add := func(name, id string) {
		if receiptID.MatchString(id) {
			refs[name] = Object{"tool": "read_download_artifact", "arguments": Object{"artifact_id": id, "limit": 4096}}
		}
	}
	if kind == "file-download" {
		add("file", str(result, "artifact_id"))
	}
	add("report", str(result, "report_artifact_id"))
	add("serial", str(result, "serial_artifact_id"))
	if receipt := obj(result, strings.TrimSuffix(kind, "-command")+"_receipt"); receipt != nil {
		add("stdout", str(receipt, "stdout_artifact_id"))
		add("stderr", str(receipt, "stderr_artifact_id"))
	}
	if len(refs) > 0 {
		out["artifacts"] = refs
	}
}

// Match the USB attachment against the collector's immutable registry entry.
// A RAM loader may publish a second generation in the same preview receipt.
func mcpUSBMatches(task, target Object) bool {
	refs := list(task, "flash_targets")
	if len(refs) != 1 || !receiptID.MatchString(str(target, "target_id")) || !receiptID.MatchString(str(target, "target_generation")) {
		return false
	}
	ref, _ := refs[0].(Object)
	return ref["target_id"] == target["target_id"] && ref["generation"] == target["target_generation"]
}

func mcpBootTarget(task Object) bool {
	attachments := list(task, "targets")
	if len(attachments) != 1 {
		return false
	}
	board, _ := attachments[0].(Object)
	a := Attachment{Serial: str(board, "serial"), Connection: str(board, "connection_id")}
	data := obj(task, "result")
	target, proof := obj(data, "flash_target"), obj(data, "serial_evidence")
	// A ROM may be bound by a reserved USB port. Preserve verified=false
	// rather than treating the binding as a new EEPROM observation.
	return a.Serial != "" && a.Connection != "" && bootReceipt(task, a, str(task, "request_id")) &&
		(!has(task, "board_targets") || oneBoard(task, a.Serial)) && data["control_result"] == "acknowledged" &&
		target["serial"] == a.Serial && mcpUSBMatches(task, target) && optional(proof, "serial", a.Serial) &&
		optional(proof, "target_generation", target["target_generation"])
}

func mcpSlotFields(dst, src Object) {
	mcpChild(dst, src, "slot_binding", "state", "reason", "revision", "message")
	mcpChild(dst, src, "diagnosis", "code", "severity", "step", "mode", "identity_status", "serial", "uart_port", "usb_path")
}

// IdentifySlots verifies the selected UART on admission. Recheck what the
// collector actually bound, including the generation of the EEPROM reader.
// Pair-only executors establish a cable pairing, never a writable target.
func mcpSlotMatches(task, attachment Object) bool {
	data, flash := obj(task, "result"), obj(task, "flash")
	slot, control := obj(flash, "slot_control"), obj(data, "control")
	provider := textOr(slot, "provider", "home-assistant")
	if task["outcome"] != "observed" || data["cleanup_confirmed"] != true || str(slot, "controller") == "" || slot["slot_number"] == nil ||
		flash["identify_batch"] != nil || slot["verify"] == true || slot["control_only"] == true || slot["any_uart"] == true ||
		data["control_result"] != "acknowledged" || control["acknowledged"] != true || control["provider"] != provider ||
		control["controller"] != slot["controller"] || control["slot"] != slot["slot_number"] || str(data, "flash_usb") == "" {
		return false
	}
	if paired := obj(data, "paired"); paired != nil {
		diagnosis := obj(data, "diagnosis")
		return data["identity_status"] == "pending" && data["serial"] == "" && data["flash_target"] == nil &&
			receiptID.MatchString(str(paired, "target_id")) && receiptID.MatchString(str(paired, "target_generation")) &&
			paired["connection_id"] == attachment["connection_id"] && paired["slot_digest"] == slot["slot_digest"] &&
			paired["usb_endpoint"] == data["flash_usb"] && diagnosis["code"] == "pair-only-pending-serial" &&
			diagnosis["usb_path"] == data["flash_usb"] && diagnosis["target_id"] == paired["target_id"] &&
			diagnosis["target_generation"] == paired["target_generation"]
	}
	serial, target, proof := str(data, "serial"), obj(data, "flash_target"), obj(flash, "slot_evidence")
	usb := obj(proof, "usb")
	return serial != "" && oneBoard(task, serial) && optional(attachment, "resolved_serial", serial) &&
		(provider == "home-assistant" || provider == "esphome-board" && (str(slot, "prior_serial") == "" || slot["prior_serial"] == serial)) &&
		receiptID.MatchString(str(proof, "reader")) && data["identity_task_id"] == proof["reader"] && usb["endpoint"] == data["flash_usb"] &&
		target["serial"] == serial && mcpUSBMatches(task, target) && target["target_id"] == usb["target_id"] && target["target_generation"] == usb["target_generation"]
}

const mcpSlotMismatch = "槽位回执与原任务不一致，请核对原任务，勿重复复位"

func mcpSlotResult(task, result Object, batch bool, message string, failed bool) (string, bool) {
	data, flash, attachments := obj(task, "result"), obj(task, "flash"), list(task, "targets")
	if task["kind"] != "hardware-enter-download" || len(attachments) != 1 || flash["attempt_id"] != task["request_id"] {
		delete(result, "flash_target")
		return mcpSlotMismatch, true
	}
	attachment, _ := attachments[0].(Object)
	conn := str(attachment, "connection_id")
	if !batch {
		mcpSlotFields(result, data)
		mcpChild(result, data, "control", "provider", "slot", "observation", "acknowledged")
		maps.Copy(result, flashScalars(data, "identity_task_id", "identity_status", "message"))
		if failed || conn == "" || !mcpSlotMatches(task, attachment) {
			delete(result, "flash_target")
			if failed {
				return message, true
			}
			delete(result, "serial")
			delete(result, "slot_binding")
			return mcpSlotMismatch, true
		}
		maps.Copy(result, flashScalars(data, "key", "flash_usb"))
		if mcpChild(result, data, "paired", "connection_id", "by_path", "usb_endpoint", "target_id", "target_generation") != nil {
			return "串口和 USB 已配对，板号待串口登录识别，勿重复复位", false
		}
		// The identity transaction precedes the automatic Home Assistant
		// settings save. A serial controller does not save wiring here.
		switch obj(data, "slot_binding")["state"] {
		case "saved":
			return "板卡已识别，槽位已保存", false
		case "pending-save":
			return "板卡已识别，请查询原任务核对槽位保存结果", false
		case "identity-bound-slot-unsaved":
			return "板卡已绑定，槽位未保存，请核对原任务", true
		}
		return "已核对板卡和串口", false
	}
	delete(result, "flash_target")
	if conn != task["id"] {
		return mcpSlotMismatch, true
	}
	return mcpSlotBatch(task, result, message, failed)
}

// The collector can finish the batch even when individual slots were
// skipped or failed. Binding, saving and observing Linux are separate facts.
func mcpSlotBatch(task, result Object, message string, failed bool) (string, bool) {
	data, binding := obj(task, "result"), obj(obj(task, "flash"), "identify_batch")
	slots, planned := list(data, "slots"), list(binding, "slots")
	if data["operation"] != "identify-batch" || data["controller"] != binding["controller"] ||
		len(planned) < 1 || len(planned) > 4 || len(slots) > len(planned) {
		return mcpSlotMismatch, true
	}
	maps.Copy(result, flashScalars(data, "controller", "allow_agent", "restore_os"))
	mcpChild(result, data, "summary", "planned", "probed", "bound", "rotated", "mismatch", "skipped", "failed", "conflict", "not_run")
	rows := make([]Object, 0, len(slots))
	bound, saved, booted := 0, 0, 0
	expected := map[int64]bool{}
	for _, item := range planned {
		plan, _ := item.(Object)
		if n, ok := number64(plan, "slot"); ok && n >= 0 && n <= 3 {
			expected[n] = true
		}
	}
	for _, item := range slots {
		slot, _ := item.(Object)
		n, ok := number64(slot, "slot")
		if !ok || !expected[n] || slot["controller"] != data["controller"] {
			return mcpSlotMismatch, true
		}
		delete(expected, n)
		row := flashScalars(slot, "slot", "status", "code", "message", "serial", "port_alias", "port", "blocking_task_id", "identity_task_id")
		mcpSlotFields(row, slot)
		mcpChild(row, slot, "usb", "target_id", "target_generation", "endpoint", "linked")
		identity := mcpChild(row, slot, "identity", "serial", "connection_id")
		restore := mcpChild(row, slot, "restore", "requested", "result", "error", "verification", "verified")
		rows = append(rows, row)
		if (slot["status"] == "bound" || slot["status"] == "rotated") && str(identity, "serial") != "" &&
			identity["serial"] == slot["serial"] && str(identity, "connection_id") != "" {
			bound++
			if obj(row, "slot_binding")["state"] == "saved" {
				saved++
			}
			if restore["verified"] == true {
				booted++
			}
		}
	}
	result["slots"] = rows
	if failed {
		if task["state"] == "completed" && task["outcome"] == "not-issued" && data["cleanup_confirmed"] == true {
			return "控制请求未发出，请核对各槽位结果", true
		}
		return message, true
	}
	message = fmt.Sprintf("已绑定 %d/%d 个槽位，已保存 %d 个", bound, len(planned), saved)
	if data["restore_os"] == true {
		message += fmt.Sprintf("，已确认 Linux 启动 %d 个", booted)
		failed = booted != bound
	}
	return message, failed || saved != len(planned)
}

func mcpPreviewMatches(task Object, stream bool) bool {
	data, flash := obj(task, "result"), obj(task, "flash")
	revision, _ := number64(flash, "binding_revision")
	serial := str(flash, "request_serial")
	if task["kind"] != "flash-preview" || data["ok"] != true || !mcpUSBMatches(task, flash) ||
		revision < 1 || serial == "" || has(task, "board_targets") && !oneBoard(task, serial) {
		return false
	}
	generation := str(flash, "target_generation")
	if stream || flash["bootrom_preview"] == true {
		prepared := str(flash, "prepared_target_generation")
		if flash["prepared_loader_observed"] != true || !receiptID.MatchString(prepared) || prepared == generation {
			return false
		}
		generation = prepared
	}
	if stream {
		p := obj(data, "stream_preparation")
		// These fields are required to reconstruct confirm_prepared_stream_flash.
		// Keep the URL in the collector, even if the caller needs to retry.
		for _, key := range []string{"source_url", "source_sha256", "system_storage", "media", "reset_after", "memory_budget", "verify_archive"} {
			if p[key] == nil {
				return false
			}
		}
		return flash["operation"] == "stream-prepare" && data["write_result"] == "not-started" &&
			p["binding_revision"] == flash["binding_revision"] && p["target_id"] == flash["target_id"] && p["target_generation"] == generation && p["serial"] == serial &&
			(flash["bootrom_chip"] != "k1" && p["system_storage"] != "active" || validK1Preparation(flash, p))
	}
	p := obj(data, "plan")
	id := str(p, "plan_id")
	return receiptID.MatchString(id) && p["id"] == id && flash["plan_id"] == id && revisionHash.MatchString(str(p, "digest")) &&
		flash["plan_digest"] == p["digest"] && p["target_id"] == flash["target_id"] && p["target_generation"] == generation &&
		p["binding_revision"] == flash["binding_revision"] && data["requires_prepare"] == false && p["requires_prepare"] != true && p["ready"] == true
}

func mcpToolEvidence(tool string, task Object) bool {
	data, flash := obj(task, "result"), obj(task, "flash")
	switch tool {
	case "reboot_to_bootrom":
		return mcpBootTarget(task)
	case "preview_flash", "prepare_stream_flash":
		return mcpPreviewMatches(task, tool == "prepare_stream_flash")
	case "run_fastboot_sequence":
		count, ok := number64(obj(flash, "fastboot_sequence"), "step_count")
		done, known := number64(data, "steps_completed")
		if task["kind"] != "flash-inspect" || flash["operation"] != "fastboot-sequence" || !ok || !known || count < 1 || count != done {
			return false
		}
		if target := obj(data, "flash_target"); target != nil {
			current := obj(flash, "current_target")
			return mcpUSBMatches(task, flash) && str(target, "serial") != "" && target["serial"] == flash["board_serial"] &&
				receiptID.MatchString(str(target, "target_id")) && receiptID.MatchString(str(target, "target_generation")) &&
				target["target_id"] == current["target_id"] && target["target_generation"] == current["target_generation"]
		}
	case "run_test_plan":
		return task["kind"] == "case-plan" && task["outcome"] == "verified" && len(list(data, "report")) > 0
	}
	return true
}

// MCPTaskResult adds the useful terminal evidence to the same projection
// used by get_task(status_only=true). The bool is CallToolResult.isError.
// The collector remains authoritative for full logs and original receipts.
func MCPTaskResult(task Object) (Object, bool) {
	return MCPToolTaskResult("", task)
}

// MCPToolTaskResult preserves the original tool's terminal fields. Verify
// handoff evidence before returning any USB target or reusable plan.
func MCPToolTaskResult(tool string, task Object) (Object, bool) {
	message, failed := mcpTaskOutcome(task)
	row := taskStatus(task)
	maps.Copy(row, pick(task, "created", "elapsed_seconds", "targets", "board_targets", "flash_targets"))
	if progress := obj(row, "progress"); progress != nil {
		mcpFileResult(progress, obj(task, "progress"))
	}
	data, result := obj(task, "result"), obj(row, "result")
	if result == nil {
		result = Object{}
	}
	maps.Copy(result, flashScalars(data, "code", "reason", "blocking_task_id", "serial", "sid", "ip", "device_key", "already_connected",
		"artifact_id", "name", "size", "sha256", "path", "source", "case_name", "case_code", "case_revision", "project",
		"execution_mode", "platform_created", "target", "script_sha256", "visual_sha256", "report_artifact_id", "serial_artifact_id",
		"report_artifact_error", "serial_artifact_error", "may_still_be_running"))
	compactEnvironment(result, data)
	mcpChild(result, data, "artifact", "id", "name", "size", "sha256", "state", "directory", "revision")
	mcpChild(result, data, "download", "checksum")
	mcpChild(result, data, "preparation_task", "id", "request_id", "state")
	mcpChild(result, data, "preparation", "layout_version", "artifact_sha256", "artifact_size", "ec_checked")
	mcpChild(result, data, "first_issue", "round", "status", "reason", "job_id", "task_case_id")
	mcpFileResult(result, data)
	mcpCommandResult(result, data)
	mcpFlashResult(row, task, result, data)
	mcpPlanResult(result, data)
	if tool == "identify_board_at_control_slot" || tool == "identify_boards_at_control_slots" {
		message, failed = mcpSlotResult(task, result, tool == "identify_boards_at_control_slots", message, failed)
	}
	if !failed && !mcpToolEvidence(tool, task) {
		message, failed = "工具回执与原任务不一致，请核对原始记录，勿重复执行", true
		delete(result, "ok")
		delete(obj(row, "flash"), "plan_id")
		delete(obj(row, "flash"), "plan_digest")
	}
	if failed && (tool == "reboot_to_bootrom" || tool == "run_fastboot_sequence" || tool == "preview_flash" || tool == "prepare_stream_flash") {
		delete(result, "flash_target")
		delete(result, "plan")
		delete(result, "stream_preparation")
	}
	if len(result) > 0 {
		row["result"] = result
	}
	ref := func(name string) Object {
		return Object{"tool": name, "arguments": Object{"task_id": str(task, "id")}}
	}
	out := Object{"task": row, "summary": message, "receipt": ref("get_task")}
	mcpArtifactRefs(out, result, str(task, "kind"))
	if len(list(task, "flash_targets")) > 0 {
		events := ref("get_flash_events")
		obj(events, "arguments")["compact"] = true
		out["events"] = events
	}
	switch tool {
	case "identify_boards_at_control_slots":
		maps.Copy(out, pick(result, "slots"))
	case "reboot_to_bootrom", "run_fastboot_sequence", "run_test_plan":
		out["task_id"], out["ok"] = row["id"], !failed
		maps.Copy(out, pick(row, "state", "outcome", "error", "request_id"))
		switch tool {
		case "reboot_to_bootrom":
			// Polling an archived receipt must not borrow stage evidence
			// from a different connection after a reconnect.
			out["stage"], out["timed_out"], out["flash_target"] = "unknown", active(task), nil
			out["download_error"] = str(result, "download_error")
			if !failed {
				maps.Copy(out, pick(result, "flash_target", "serial_evidence"))
			}
		case "run_fastboot_sequence":
			maps.Copy(out, pick(obj(row, "flash"), "storage_writes", "serial_evidence", "failure", "write_result", "steps_completed", "last_step", "steps_truncated", "script_truncated"))
			maps.Copy(out, pick(result, "flash_target", "serial_evidence", "steps_completed"))
		case "run_test_plan":
			out["pending"] = active(task)
		}
	case "set_boot_priority":
		out["change"] = result["boot_priority_change"]
	}
	if encoded, err := json.Marshal(out); err == nil && len(encoded) <= 20<<10 {
		return out, failed
	}
	// Large plans and reports can exceed the agent's context even after
	// filtering. Retain identifiers, the last step and recovery evidence.
	out["truncated"] = true
	if has(out, "slots") {
		delete(result, "slots") // keep the top-level list once
	}
	if plan := obj(result, "plan"); plan != nil {
		result["plan"] = pick(plan, "id", "plan_id", "digest", "target_id", "target_generation", "binding_revision")
	}
	if report, ok := result["report"].([]Object); ok && len(report) > 0 {
		last := report[len(report)-1]
		delete(last, "attempts")
		result["report"] = []Object{last}
	}
	for _, key := range []string{"serial_receipt", "adb_receipt", "ssh_receipt"} {
		receipt := obj(result, key)
		delete(receipt, "stdout")
		delete(receipt, "stderr")
	}
	if encoded, err := json.Marshal(out); err != nil || len(encoded) > 20<<10 {
		out = pick(out, "receipt", "summary", "events", "artifacts", "truncated", "task_id", "ok")
		out["task"] = flashScalars(task, "id", "request_id", "kind", "state", "outcome", "error", "cancel_requested", "cancel_effective")
	}
	return out, failed
}
