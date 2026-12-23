package stationapi

import (
	"encoding/json"
	"errors"
	"slices"

	"decklab/mcp-gateway/internal/stationcases"
)

// The template and the independently editable plan must select the same
// eligible group. Never infer four interactive checks from a default.
type setupReview struct {
	index  *stationcases.ReleaseIndex
	device string
	ids    []string
}

var errSetupSelection = errors.New("K1 复用首次设置用例时，请明确选择仅观察首屏或按原顺序选择完整四项，并使用同一台个人设备的 USB 桌面")

func (g *setupReview) member(a Attachment, step CaseStep, item Object) (string, error) {
	id, err := g.index.K1SetupMember(step, item)
	if err != nil {
		return "", err
	}
	device := str(item, "device_code")
	if !a.releaseBoard("K1") || g.device != "" && g.device != device {
		return "", errSetupSelection
	}
	g.device = device
	g.ids = append(g.ids, id)
	return id, nil
}

func (g setupReview) validate(plan CasePlan, review PlanReview) error {
	if len(g.ids) == 0 {
		return nil
	}
	if !g.index.SetupSelection(g.ids) {
		return errSetupSelection
	}
	first, count := -1, 0
	for i, step := range plan.Steps {
		if step.Kind != "visual" {
			continue
		}
		if first < 0 {
			first = i
		}
		if count >= len(g.ids) || first+count != i || review.Items[i]["release_check"] != g.ids[count] {
			return errSetupSelection
		}
		count++
	}
	if count != len(g.ids) {
		return errSetupSelection
	}
	gate := stationcases.DebianCheck(plan.Steps, first)
	if gate < 0 || !slices.Equal(plan.Steps[gate].Channels, []string{"adb"}) {
		return errSetupSelection
	}
	return nil
}

// A successful team verdict must be backed by this original business step,
// the actual device-tree observation and an actual USB session.
func verifiedSetupResult(data Object, step CaseStep, boot string) bool {
	env := obj(obj(data, "environment"), "observed")
	cases, results := list(data, "cases"), list(data, "results")
	if env["chip"] != "K1" || env["debian"] != true || env["gnome"] != true || len(cases) != 1 || len(results) != 1 {
		return false
	}
	c, _ := cases[0].(Object)
	result, _ := results[0].(Object)
	conn := obj(data, "desktop_connection")
	actual := obj(result, "desktop_connection")
	frame := str(obj(result, "screenshot"), "id")
	if c["id"] != step.CaseID+"-1" || c["session"] != "setup" || result["id"] != c["id"] ||
		result["verdict"] != "PASS" || str(result, "turn_id") == "" || frame == "" ||
		!verifiedUSB(conn) || boot != "" && conn["boot_id"] != boot || !verifiedUSB(actual) || actual["boot_id"] != conn["boot_id"] {
		return false
	}
	observations := list(result, "input_observations")
	switch data["release_check"] {
	case "GUI-01":
		value, ok := result["nonblack_ratio"].(json.Number)
		ratio, err := value.Float64()
		return c["desktop"] == "observe" && c["pixel_check"] == true && len(observations) == 0 &&
			ok && err == nil && ratio > .02 && ratio <= 1
	case "GUI-02":
		return c["desktop"] == "observe" && len(observations) == 0
	case "GUI-03", "GUI-17":
		// The search field may need one extra click to clear an existing filter.
		comparison := obj(result, "setup_comparison")
		n, ok := number64(comparison, "before_input")
		if !ok || n != int64(len(observations)) || comparison["current_frame_id"] != frame || c["desktop"] != "interact" ||
			data["release_check"] == "GUI-03" && (n != 2 || c["setup_comparison"] != "menu") ||
			data["release_check"] == "GUI-17" && (n < 3 || n > 4 || c["setup_comparison"] != "language") {
			return false
		}
		last, _ := observations[n-1].(Object)
		id := str(obj(last, "frame"), "id")
		return id != "" && id != frame && comparison["frame_id"] == id
	}
	return false
}
