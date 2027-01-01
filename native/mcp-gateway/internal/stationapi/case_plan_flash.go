package stationapi

import (
	"encoding/json"
	"errors"

	"decklab/mcp-gateway/internal/stationflash"
)

// A missing skip_ec is the older, automatic policy. An explicitly
// excluded EC must be confirmed by the sealed plan, not just by the UI.
func matchesFlashScope(s CaseStep, p Object) bool {
	return p["mode"] == "full" && p["artifact_id"] == s.Artifact && p["reset_after"] == true &&
		p["physical_storage"] == s.Storage && p["target_storage"] == s.Storage &&
		str(p, "firmware_artifact_id") == s.Firmware && str(p, "firmware_table") == "" &&
		p["verify"] == s.Verify && (p["skip_ec"] == s.SkipEC || !s.SkipEC && !has(p, "skip_ec")) &&
		len(list(p, "writes")) != 0 && stationflash.CheckScope(planFlashFields(s), p) == nil
}

// Before a plan promises a post-flash image check, match the sealed
// preview to both hashes in the operator's review. An artifact ID alone
// is insufficient if the firmware or the system component was replaced.
func matchesImageInputs(review, plan Object) bool {
	matches := func(artifact, source Object) bool {
		return receiptID.MatchString(str(artifact, "id")) && artifact["id"] == source["id"] &&
			revisionHash.MatchString(str(artifact, "sha256")) && artifact["sha256"] == source["sha256"]
	}
	os := obj(review, "image")
	if !matches(os, obj(plan, "artifact")) {
		return false
	}
	if review["firmware"] == nil {
		return plan["image_type"] != "bundle" && len(list(plan, "components")) == 0
	}
	parts := list(plan, "components")
	if plan["image_type"] != "bundle" || len(parts) != 2 {
		return false
	}
	fw, _ := parts[0].(Object)
	system, _ := parts[1].(Object)
	return fw["label"] == "Firmware" && system["label"] == "OS" && matches(obj(review, "firmware"), fw) && matches(os, system)
}

// A recipe names artifacts and a physical disk, never a reusable USB handle.
// Discover the USB generation on the selected board, preview once, and consume
// only that sealed preview. The RAM loader can re-enumerate exactly once.
func (r *planRun) flash(step CaseStep) error {
	a, e := r.intent("hardware-enter-download", 0)
	if e != nil {
		return e
	}
	reply, err := r.session.Action(r.ctx, r.board, "start_task", Object{
		"request_id": a["request_id"], "connection_id": r.board.Connection, "kind": "hardware-enter-download",
		"wiring_revision": r.review.wiring, "resolve_flash_target": true,
	})
	task, e := r.wait(a, reply, err, nil, nil)
	if e != nil {
		return e
	}
	result := obj(task, "result")
	target := obj(result, "flash_target")
	id, gen := str(target, "target_id"), str(target, "target_generation")
	refs := list(task, "flash_targets")
	if task["kind"] != "hardware-enter-download" || task["state"] != "completed" || !observed(task) ||
		result["control_result"] != "acknowledged" || target["serial"] != r.board.Serial || !receiptID.MatchString(id) ||
		!receiptID.MatchString(gen) || len(refs) != 1 {
		return errors.New("进入刷机模式后未核实当前板卡的 USB 目标")
	}
	ref, _ := refs[0].(Object)
	if ref["target_id"] != id || ref["generation"] != gen {
		return r.unknown(a)
	}
	r.row["target_id"], r.row["original_generation"], r.row["target_storage"] = id, gen, step.Storage
	caps, err := r.session.Flash(r.ctx, "flash_capabilities", Object{"target": target})
	rev, _ := caps["binding_revision"].(json.Number)
	if n, e := rev.Int64(); err != nil || e != nil || n <= 0 || caps["target_id"] != id || caps["target_generation"] != gen ||
		caps["board_serial"] != r.board.Serial || caps["present"] != true ||
		(caps["mode"] != "bootrom" && caps["mode"] != "loader") {
		return errors.New("进入刷机模式后无法核实 USB 绑定，未下发预览")
	}
	a, e = r.intent("flash-preview", 0)
	if e != nil {
		return e
	}
	args := planFlashFields(step)
	args["target"], args["request_id"], args["binding_revision"] = target, a["request_id"], rev
	reply, err = r.session.Flash(r.ctx, "preview_flash", args)
	task, e = r.wait(a, reply, err, target, nil)
	if e != nil {
		return e
	}
	plan := obj(obj(task, "result"), "plan")
	details := obj(task, "flash")
	planID := textOr(plan, "id", str(plan, "plan_id"))
	if task["kind"] != "flash-preview" || task["state"] != "completed" || !observed(task) ||
		details["request_serial"] != r.board.Serial || details["target_id"] != id || details["target_generation"] != gen ||
		details["binding_revision"] != rev || plan["binding_revision"] != rev || plan["target_id"] != id ||
		!receiptID.MatchString(planID) || !optional(plan, "plan_id", planID) ||
		obj(task, "result")["requires_prepare"] == true || plan["requires_prepare"] == true || plan["ready"] != true ||
		!revisionHash.MatchString(str(plan, "digest")) || !matchesFlashScope(step, plan) {
		return errors.New("预览未确认指定磁盘、固件、EC 策略或校验范围，未下发写入")
	}
	if next := len(r.report); next < len(r.review.Items) && r.review.Items[next]["after_flash"] == true && !matchesImageInputs(r.row, plan) {
		return errors.New("刷机预览和测试计划中的镜像或固件不符，未下发写入")
	}
	if _, ok := stationflash.ExpectedEC(plan); !ok {
		return errors.New("预览未确认 EC 适用范围，未下发写入")
	}
	if plan["ec"] != nil {
		r.row["ec_state"] = str(obj(plan, "ec"), "state")
	}
	if details["bootrom_preview"] == true {
		prepared := str(details, "prepared_target_generation")
		if !receiptID.MatchString(prepared) || prepared == gen {
			return r.unknown(a)
		}
		gen = prepared
	}
	if plan["target_generation"] != gen {
		return r.unknown(a)
	}
	target = Object{"target_id": id, "target_generation": gen, "serial": r.board.Serial}
	r.row["target_generation"], r.row["plan_id"], r.row["write_count"] = gen, planID, len(list(plan, "writes"))
	caps, err = r.session.Flash(r.ctx, "flash_capabilities", Object{"target": target})
	if err != nil || caps["target_id"] != id || caps["target_generation"] != gen || caps["board_serial"] != r.board.Serial ||
		caps["binding_revision"] != rev || caps["present"] != true || caps["supported"] != true || caps["mode"] != "loader" {
		return errors.New("预览后 USB 连接或目标板卡已变化，未下发写入")
	}
	a, e = r.intent("flash", 0)
	if e != nil {
		return e
	}
	reply, err = r.session.Flash(r.ctx, "start_flash", Object{"target": target, "request_id": a["request_id"], "binding_revision": rev, "plan_id": planID})
	task, e = r.wait(a, reply, err, target, nil)
	if e != nil {
		return e
	}
	result, details = obj(task, "result"), obj(task, "flash")
	sealed := obj(details, "plan")
	if task["kind"] != "flash" || details["plan_id"] != planID || details["request_serial"] != r.board.Serial ||
		sealed["digest"] != plan["digest"] || sealed["plan_id"] != planID || !matchesFlashScope(step, sealed) ||
		details["binding_revision"] != rev || details["recovery_required"] == true || result["write_result"] == "unknown" {
		return r.unknown(a)
	}
	if task["state"] != "completed" || !observed(task) || result["ok"] != true || result["write_result"] != "completed" ||
		step.Verify == "required" && result["verify_result"] != "verified" {
		return errors.New("未确认全部写入和预期校验，请查看刷机记录")
	}
	if !stationflash.ConfirmsEC(plan, result) {
		return r.unknown(a)
	}
	if step.Firmware != "" {
		for _, medium := range []string{"nor", "system"} {
			part := obj(obj(result, "component_results"), medium)
			if part["write_result"] != "completed" || step.Verify == "required" && part["verify_result"] != "verified" {
				return r.unknown(a)
			}
		}
	}
	if result["boot_result"] != "reset-command-acknowledged" && result["boot_result"] != "observed" {
		return errors.New("写盘已完成，复位结果未确认，请检查串口和原刷机记录")
	}
	return nil
}
