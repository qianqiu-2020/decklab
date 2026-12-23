//go:build decklab_registry_slice

package stationvisual

import "decklab/mcp-gateway/internal/stationcases"

// Eligibility is re-evaluated on the fresh, effective definition. The
// reference comes from the plan context, never from the request body.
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
	step := stationcases.PlanStep{Kind: "visual", Stage: str(payload, "stage"), CaseID: str(payload, "case_id"), CaseCode: str(payload, "case_code"),
		Catalog: str(payload, "revision"), VisualSHA: str(payload, "visual_sha256"), DesktopTransport: str(payload, "desktop_transport")}
	id, err := idx.K1SetupMember(step, item)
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
	return !has(run, "release_check") && sameLink(run, caller.Sequence)
}
