//go:build decklab_registry_slice

package stationvisual

import "decklab/mcp-gateway/internal/stationcases"

// Eligibility is re-evaluated on the fresh, effective definition. The
// reference comes from the plan context, never from the request body.
func checkVisualLink(caller Caller, board, payload, item, catalogue Object) error {
	if err := stationcases.CheckProjectBoard(item, str(board, "model")); err != nil {
		return err
	}
	if item["project"] == "Debian" && str(item, "device_code") == "" {
		return problem(409, "请核对 Debian 图形用例的个人设备")
	}
	index, _ := catalogue["_release_index"].(*stationcases.ReleaseIndex)
	if err := index.CheckDesktopStep(visualStep(payload), item, str(board, "model")); err != nil {
		return problem(409, err.Error())
	}
	q := caller.Sequence
	if q == nil || q.Release == nil {
		if payload["stage"] != "team-setup" && stationcases.VisualNeedsBinding(stationcases.BoardChip(str(board, "model")), item) {
			return problem(409, "项目与实板不一致，请在原计划中使用已评审的完整登录、桌面或拼音专项")
		}
		return checkSetupLink(caller.Setup, board, payload, item, catalogue)
	}
	b := q.Release
	invalid := problem(409, "登录计划与当前板型、USB 桌面、个人设备或已评审用例不一致")
	if !q.ValidRelease() || caller.Setup != nil || caller.FromAgent || b.Stage() != payload["stage"] ||
		b.Key != board["key"] || b.Serial != board["serial"] || b.Connection != board["connection_id"] ||
		!stationcases.ReleaseBoard(str(board, "model"), "K1") || b.Device != item["device_code"] ||
		catalogue["revision"] != payload["revision"] || b.Boot != "" && !bootPattern.MatchString(b.Boot) ||
		has(payload, "preferred_app") || has(payload, "preferred_browser") || payload["camera_test_card"] == true {
		return invalid
	}
	idx, _ := catalogue["_release_index"].(*stationcases.ReleaseIndex)
	id, e := idx.K1VisualMember(visualStep(payload), item)
	if e != nil || id != b.Profile {
		return invalid
	}
	return nil
}

func visualStep(payload Object) stationcases.PlanStep {
	return stationcases.PlanStep{Kind: "visual", Stage: str(payload, "stage"), CaseID: str(payload, "case_id"), CaseCode: str(payload, "case_code"),
		Catalog: str(payload, "revision"), VisualSHA: str(payload, "visual_sha256"), DesktopTransport: str(payload, "desktop_transport")}
}

func checkSetupLink(link *stationcases.SetupBinding, board, payload, item, catalogue Object) error {
	model := str(board, "model")
	if link == nil && !stationcases.VisualNeedsBinding(stationcases.BoardChip(model), item) {
		return nil
	}
	invalid := problem(409, "首次设置需要原计划、原 K1 板卡、同一台个人设备和已核对的 USB 图形用例")
	if link == nil || !link.Valid() || link.Key != board["key"] || link.Serial != board["serial"] ||
		link.Connection != board["connection_id"] || !stationcases.ReleaseBoard(model, "K1") || link.Device != item["device_code"] ||
		catalogue["revision"] != payload["revision"] || link.Boot != "" && !bootPattern.MatchString(link.Boot) {
		return invalid
	}
	idx, _ := catalogue["_release_index"].(*stationcases.ReleaseIndex)
	id, err := idx.K1SetupMember(visualStep(payload), item)
	if err != nil || id != link.Profile {
		return invalid
	}
	return nil
}

func samePlanLink(run Object, caller Caller) bool {
	if link := caller.Setup; link != nil {
		board := obj(run, "board")
		return link.Valid() && board["key"] == link.Key && board["serial"] == link.Serial && board["connection_id"] == link.Connection &&
			caller.Sequence == nil && run["stage"] == "team-setup" && run["plan_task_id"] == link.Plan &&
			integer(run["plan_step"]) == link.Step && run["release_check"] == link.Profile && run["device_code"] == link.Device &&
			run["project"] == "K3" && run["chip"] == "K1" && str(run, "previous_boot_id") == link.Boot
	}
	if q := caller.Sequence; q != nil && q.Release != nil {
		b, board := q.Release, obj(run, "board")
		return q.ValidRelease() && sameLink(run, q) && board["key"] == b.Key && board["serial"] == b.Serial && board["connection_id"] == b.Connection &&
			run["stage"] == b.Stage() && run["release_check"] == b.Profile && run["device_code"] == b.Device &&
			run["project"] == "K3" && run["chip"] == "K1" && str(run, "previous_boot_id") == b.Boot
	}
	return !has(run, "release_check") && sameLink(run, caller.Sequence)
}
