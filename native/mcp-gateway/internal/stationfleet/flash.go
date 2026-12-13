//go:build decklab_registry_slice

package stationfleet

import "maps"

func (c *command) flashCapabilities() (object, error) {
	caps, err := c.get("flash-capabilities", c.target())
	if err != nil {
		return nil, err
	}
	if !truth(caps["configured"]) && !truth(caps["supported"]) {
		found, err := c.get("flash-capabilities", extend(c.target(), object{"resolve_target": 1}))
		if err != nil {
			return nil, err
		}
		usb := obj(found["automatic_target"])
		if usb == nil && !truth(found["configured"]) {
			// Native collectors expose the discovery list separately. Resolve only
			// one live, already identified generation of this allocation's board.
			discovery, err := c.get("flash-discover", object{"serial": c.serial})
			if err != nil {
				return nil, err
			}
			targets, _ := discovery["targets"].([]any)
			for _, raw := range targets {
				target := obj(raw)
				if target["serial"] != c.serial || target["present"] != true {
					continue
				}
				if usb != nil {
					return nil, issue(409, "刷机设备连接不唯一，请核对工位")
				}
				usb = target
			}
		}
		if usb["serial"] == c.serial && str(usb, "target_id") != "" && str(usb, "target_generation") != "" {
			caps, err = c.get("flash-capabilities", pick(usb, "target_id", "target_generation", "serial"))
			if err != nil {
				return nil, err
			}
		}
	}
	if caps["board_serial"] != c.serial || caps["supported"] != true {
		return nil, issue(409, "当前板卡没有已核实且允许执行的刷机绑定")
	}
	return pick(caps, "board_serial", "binding_revision", "profile", "target_id", "target_generation", "storages", "modes", "verification", "artifacts"), nil
}

func (c *command) flashSelection() (object, error) {
	preview, ok := c.args["preview"].(bool)
	field := "plan_id"
	if preview {
		field = "selections"
	}
	layout := str(c.args, "layout_digest")
	if !ok || !layoutDigest.MatchString(layout) || !exact(c.args, "task_id", "layout_digest", "preview", field) && !exact(c.args, "task_id", "layout_digest", "preview") {
		return nil, issue(400, "无效的分区选择")
	}
	task, err := c.allocatedTask()
	if err != nil {
		return nil, err
	}
	if task["kind"] != "flash" {
		return nil, issue(400, "该任务不支持刷机确认")
	}
	id := str(task, "id")
	body := extend(c.board(), object{"id": id, "layout_digest": layout, "execution_lease": c.proof()})
	if targets, _ := task["flash_targets"].([]any); len(targets) > 0 {
		if len(targets) != 1 {
			return nil, issue(409, "刷机任务目标不唯一")
		}
		target := obj(targets[0])
		body["target_id"], body["target_generation"] = target["target_id"], target["generation"]
	}
	if preview {
		body["preview"], body["selections"] = true, []any{}
		if selections, has := c.args["selections"]; has {
			body["selections"] = selections
		}
		reply, err := c.post("flash-selection", body)
		if err != nil {
			return nil, err
		}
		return pick(reply, "plan", "inspection", "payload_candidates"), nil
	}
	plan := str(c.args, "plan_id")
	if !taskID.MatchString(plan) {
		return nil, issue(400, "请先核对本任务的分区预览")
	}
	identity := object{"plan_id": plan, "request_id": c.id, "layout_digest": layout}
	if !c.replay {
		reply, err := c.post("flash-selection", extend(body, identity))
		if err == nil && obj(reply["task"])["id"] == id {
			return object{"task_id": id, "confirmed": true, "plan_id": plan}, nil
		}
		if err != nil && !uncertain(err) {
			return nil, err
		}
		task, err = c.readTask(id)
		if err != nil {
			return nil, err
		}
	}
	if !maps.Equal(obj(obj(task["flash"])["selection_request"]), identity) {
		return nil, issue(409, "原分区确认结果待核实", "lease-recovery")
	}
	return object{"task_id": id, "confirmed": true, "plan_id": plan}, nil
}
