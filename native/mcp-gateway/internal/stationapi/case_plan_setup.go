package stationapi

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"

	"decklab/mcp-gateway/internal/stationcases"
)

// The template and the independently editable plan must select the same
// eligible group. Never infer four interactive checks from a default.
type sharedVisualReview struct {
	index         *stationcases.ReleaseIndex
	device, suite string
	ids           []string
}

var errLoginSelection = errors.New("K1 复用登录、桌面或拼音用例时，请按原顺序单选完整组，并核对专用账号、个人设备和 USB 桌面")

func visualSelectionError(suite string) error {
	if suite == "setup" {
		return errSetupSelection
	}
	return errLoginSelection
}

var errSetupSelection = errors.New("K1 复用首次设置用例时，请明确选择仅观察首屏或按原顺序选择完整四项，并使用同一台个人设备的 USB 桌面")

func (g *sharedVisualReview) member(a Attachment, step CaseStep, item Object) (string, error) {
	id, err := g.index.K1VisualMember(step, item)
	if err != nil {
		return "", err
	}
	device := str(item, "device_code")
	suite := stationcases.K1VisualSuite(step)
	if !a.releaseBoard("K1") || g.device != "" && (g.device != device || g.suite != suite) {
		return "", visualSelectionError(suite)
	}
	g.device, g.suite = device, suite
	g.ids = append(g.ids, id)
	return id, nil
}

func (g sharedVisualReview) validate(plan CasePlan, review PlanReview) error {
	if len(g.ids) == 0 {
		return nil
	}
	invalid := visualSelectionError(g.suite)
	if !g.index.K1Selection(g.suite, g.ids) {
		return invalid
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
			return invalid
		}
		count++
	}
	if count != len(g.ids) {
		return invalid
	}
	gate := stationcases.DebianCheck(plan.Steps, first)
	if gate < 0 || !slices.Equal(plan.Steps[gate].Channels, []string{"adb"}) {
		return invalid
	}
	if g.suite != "setup" {
		// These stages have their own account/session lifetime. No flash,
		// intervening operation or second group is part of that lifetime.
		trailing := len(plan.Steps) - first - count
		if gate != 0 || first > 2 || trailing != first-1 {
			return invalid
		}
		if first == 2 {
			before, after := plan.Steps[1], plan.Steps[len(plan.Steps)-1]
			if before.Kind != "shell" || !slices.Equal(before.Channels, []string{"adb"}) || !reflect.DeepEqual(before, after) {
				return invalid
			}
		}
	}
	return nil
}

func validSharedProfile(id, suite string, cat, account Object) bool {
	if cat["debian_release_k1_"+suite] != true {
		return false
	}
	cases := list(cat, "cases")
	p := byID(cases, id)
	if suite != "pinyin" && (p == nil || p["session"] != suite || p["required_system"] != "debian" ||
		p["custom"] == true || p["camera_test_card"] == true || str(p, "fixture") != "" && p["fixture_available"] != true) {
		return false
	}
	if suite == "setup" {
		return true
	}
	login := byID(cases, "GUI-25")
	if cat["session_handoff_supported"] != true || cat["desktop_usb_supported"] != true ||
		login["login_action"] != "sign-in" || login["session"] != "login" || login["custom"] == true || login["required_system"] != "debian" ||
		account["password_saved"] != true || account["can_start_login"] != true || str(account, "username") == "" || !revisionHash.MatchString(str(account, "revision")) {
		return false
	}
	if suite == "desktop" && cat["media_test_user"] != account["username"] {
		return false
	}
	return suite != "login" || p["login_action"] == stationcases.K1LoginRule(id).Action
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
