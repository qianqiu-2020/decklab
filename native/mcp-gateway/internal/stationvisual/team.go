//go:build decklab_registry_slice

package stationvisual

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"decklab/mcp-gateway/internal/stationagent"
	"decklab/mcp-gateway/internal/stationcases"
)

// LoadTeam reads the collector's current, board-scoped team catalogue.
// The caller supplies a reference and a reviewed digest, never executable steps.
type LoadTeam func(id int64) (Object, error)

// One reviewed step can require several inputs. Keep this guidance out of
// the source definition and its digest. The model sees a frame after each
// confirmed input, even when the requested action is not yet complete.
const teamStepInstructions = `按顺序完成本步的全部动作。每轮只调用一个工具，核对输入回执和新画面。还有动作可以完成时，直接调用工具继续，不要只描述下一步。不要重复未确认的输入。
如果需要通过指定入口打开目标，必须操作该入口并核对跳转后的画面。仅看到入口或目标已经打开，不能证明跳转成功。
最后调用 report_test_result，说明哪些画面和操作支持判定。证据不足时报告 INCONCLUSIVE。
`

func teamSteps(payload Object, load LoadTeam) (Object, []Object, error) {
	ref, hash := str(payload, "case_id"), str(payload, "visual_sha256")
	id, e := strconv.ParseInt(strings.TrimPrefix(ref, "TX-"), 10, 54)
	if e != nil || id <= 0 || ref != "TX-"+strconv.FormatInt(id, 10) || !digestPattern.MatchString(hash) {
		return nil, nil, problem(400, "请选择一条团队图形用例并核对版本")
	}
	detail, e := load(id)
	if e != nil {
		return nil, nil, e
	}
	item := obj(detail, "case")
	if detail["configured"] != true || detail["mapped"] != true || item["personal"] != true ||
		item["desktop_access"] != "allowed" || item["execution_mode"] != "ai_visual" || item["target"] != "desktop" ||
		item["runnable"] != true || item["reviewed"] != true || integer(item["review_status"]) != 2 {
		return nil, nil, problem(409, "请核对本板的 TitanX 个人接入、桌面授权和团队用例评审状态")
	}
	if payload["desktop_transport"] == "usb" && item["desktop_usb_available"] != true {
		return nil, nil, problem(409, "当前工位或板卡未开放已核实的 USB 桌面")
	}
	code, name, pre := str(item, "code"), str(item, "name"), str(item, "prerequisite")
	steps := rows(item["steps"])
	raw, decoded := item["steps"].([]any)
	if int64(integer(item["id"])) != id || decoded && len(raw) != len(steps) || item["visual_sha256"] != hash ||
		has(payload, "case_code") && code != payload["case_code"] ||
		stationcases.VisualDigest(code, name, pre, steps) != hash {
		return nil, nil, problem(409, "团队图形用例已变化，请重新查看操作和每步预期")
	}
	// Keep the reviewed snapshot separate from local execution instructions.
	// It never enters the editable catalogue or the automatic release group.
	def := Object{"id": id, "code": code, "name": name, "prerequisite": pre, "steps": steps, "visual_sha256": hash}
	if stationcases.RequiresDebian(item, "") {
		if item["projects_explicit"] == false {
			return nil, nil, problem(409, "请核对 Debian 图形用例的显式项目归属")
		}
		def["required_system"] = "debian"
		def["required_desktop"] = "gnome"
	}
	if len(steps) > 100 || !fits(name, 120) || strings.ContainsRune(name, 0) {
		return nil, nil, problem(400, "团队用例超过本地执行范围（名称 120 字，最多 100 步）")
	}
	business := make([]Object, 0, len(steps))
	for i, step := range steps {
		command, expected := str(step, "command"), str(step, "expected")
		title := fmt.Sprintf("第 %d 步 · %s", i+1, command)
		message := fmt.Sprintf("用例：%s\n前置条件：%s\n在同一桌面继续第 %d/%d 步。只执行本步，不要重做前面的操作或提前做后续步骤。操作后截图，按本步预期判断。\n%s", name, pre, i+1, len(steps), command)
		if !fits(message, 2000) || !fits(expected, 2000) || strings.ContainsRune(message, 0) || strings.ContainsRune(expected, 0) {
			return nil, nil, problem(400, fmt.Sprintf("第 %d 步超出本地图形用例的文本限制，未执行", i+1))
		}
		business = append(business, Object{
			"id": fmt.Sprintf("%s-%d", ref, i+1), "title": title, "session": "desktop", "desktop": "interact",
			"steps": teamStepInstructions + message, "assertion": expected, "required_inputs": []any{},
		})
	}
	return def, business, nil
}

// A migrated case carries the user's instructions in TitanX. Only the
// installed catalogue can supply execution constraints, fixture names and
// private login actions. Never accept those controls from a remote step.
func bindTeamEnvironment(stage string, definition Object, steps, catalogue []Object, camera bool) error {
	target := strings.TrimPrefix(stage, "team-")
	if target == "login-desktop" {
		target = "desktop"
	}
	ref := stationcases.VisualProfile(str(definition, "prerequisite"))
	if ref == "" {
		if target != "desktop" || camera {
			return problem(400, "普通团队图形用例需要已登录桌面，请核对用例前置条件")
		}
		if stationcases.IsPinyin(fmt.Sprintf("TX-%d", integer(definition["id"])), str(definition, "code"), str(definition, "visual_sha256")) {
			if len(steps) != 10 {
				return problem(409, "请核对拼音专项的十个原步骤")
			}
			for i, step := range steps {
				step["pinyin_step"] = i + 1
			}
		}
		return nil
	}
	profile := find(catalogue, ref)
	if profile == nil || profile["custom"] == true || profile["session"] != target {
		return problem(409, "此工位缺少匹配的内置执行环境，请核对用例前置条件、阶段和工位版本")
	}
	if profile["required_system"] == "debian" {
		definition["required_system"], definition["required_desktop"] = "debian", "gnome"
	}
	if (profile["camera_test_card"] == true) != camera {
		return problem(409, "请核对相机用例并确认相机只对准测试卡")
	}
	// The local login state machine performs an exact operation without
	// sending passwords to the AI. A modified instruction cannot invoke it.
	if target == "login" {
		source := rows(definition["steps"])
		if len(source) != 1 || source[0]["command"] != profile["steps"] || source[0]["expected"] != profile["assertion"] {
			return problem(409, "登录步骤与本机受保护的登录操作不一致，未执行")
		}
	}
	// The reviewed digest includes the case code, instructions and expected
	// result. Neither a team field nor a similarly named local case opts in.
	if (stage == "team-login-desktop" || stage == "team-desktop") && (definition["visual_sha256"] == "0dbfb5f3af37bb71c6004a96644926022d4c275d58d5c0e58a248341fc50dc6e" ||
		definition["visual_sha256"] == "4d8ff553ff2ce44b9bbee46b666c056821757af231bbd82bed894753deaa75ac") {
		source := rows(definition["steps"])
		if ref != "GUI-20" || len(steps) != 1 || len(source) != 1 || profile["desktop"] != "interact" || camera || profile["fixture"] != "release-video.mp4" ||
			source[0]["command"] != profile["steps"] || source[0]["expected"] != profile["assertion"] {
			return problem(409, "视频样例、操作或预期与本机内置用例不一致")
		}
		steps[0][stationagent.VideoComparison] = true
	}
	if (stage == "team-login-desktop" || stage == "team-desktop") && (integer(definition["id"]) == 4951 &&
		definition["code"] == "OS_DESKTOP_VISUAL_0017" && definition["visual_sha256"] == "3289d8b336dbef640b574109ac55abdded668ac3c214dbc095a55c7379fb093c" ||
		integer(definition["id"]) == 4978 && definition["code"] == "DEBIAN_OS_DESKTOP_VISUAL_0017" &&
			definition["visual_sha256"] == "9de58a2937894685eecbd0ef02f7c224baf6e23c667ffbecbe59b3526d9e9ed5") {
		source := rows(definition["steps"])
		inputs, _ := profile["required_inputs"].([]any)
		if ref != "GUI-21" || len(steps) != 1 || len(source) != 1 || profile["desktop"] != "interact" || camera || profile["fixture"] != "release-tone.ogg" ||
			source[0]["command"] != profile["steps"] || source[0]["expected"] != profile["assertion"] || !slices.Equal(inputs, []any{"click_desktop"}) {
			return problem(409, "音乐样例、操作或预期与本机内置用例不一致")
		}
		steps[0][stationagent.MusicComparison] = true
	}
	if stage == "team-login-desktop" && (definition["visual_sha256"] == "1c2ce0f8624a637bd1d3a07479f40ab5d17ce5b97f7ffcfbd496385559fcba7b" ||
		definition["visual_sha256"] == "66eebe29f008a90e2036e5d47815e5960cfc83831a95b1fac9777bfbed958613") {
		source := rows(definition["steps"])
		inputs, _ := profile["required_inputs"].([]any)
		if len(steps) != 1 || len(source) != 1 || profile["desktop"] != "interact" || camera || str(profile, "fixture") != "" ||
			source[0]["command"] != profile["steps"] || source[0]["expected"] != profile["assertion"] ||
			!slices.Equal(inputs, []any{"drag_desktop", "drag_desktop"}) {
			return problem(409, "音量操作或预期与本机内置用例不一致")
		}
		steps[0]["volume_comparison"] = true
	}
	if stage == "team-setup" && len(steps) == 1 && profile["desktop"] == "interact" && !camera && str(profile, "fixture") == "" {
		var kind string
		var required []any
		switch str(definition, "visual_sha256") {
		case "5481eb59a8a5615d2593a9a227200c49346106198c718a4a2445f439a7a7b771",
			"6fba2eb9f7a0b4b24368d7a305958e7e0ce7f253cf67c9d91f9d2bec132a5d73":
			kind, required = stationagent.SetupMenu, []any{"click_desktop", "press_desktop_key"}
		case "2d8da378cce28ae187438ddc19e3329fb43ea92ee9c313616dc4d854f9540b9e",
			"beaae73234e208683ae86ee28090d692f9c14f79c8896741bfd1553a36a0e0be":
			kind, required = stationagent.SetupLanguage, []any{"click_desktop", "type_desktop_text", "click_desktop"}
		}
		if kind != "" {
			source := rows(definition["steps"])
			inputs, _ := profile["required_inputs"].([]any)
			if len(source) != 1 || source[0]["command"] != profile["steps"] || source[0]["expected"] != profile["assertion"] || !slices.Equal(inputs, required) {
				return problem(409, "首次设置的操作或预期与本机内置用例不一致")
			}
			steps[0]["setup_comparison"] = kind
		}
	}
	for _, step := range steps {
		for _, key := range []string{"session", "desktop", "fixture", "camera_test_card", "login_action", "input_limits", "required_inputs", "pixel_check", "requirement", "input_proof", "desktop_probe", "team_only"} {
			if value, ok := profile[key]; ok {
				step[key] = value
			}
		}
	}
	return nil
}
