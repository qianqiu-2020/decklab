//go:build decklab_registry_slice

package stationvisual

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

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

var teamProfile = regexp.MustCompile("^DeckLab (GUI-[0-9]+) · ")

// A migrated case carries the user's instructions in TitanX. Only the
// installed catalogue can supply execution constraints, fixture names and
// private login actions. Never accept those controls from a remote step.
func bindTeamEnvironment(stage string, definition Object, steps, catalogue []Object, camera bool) error {
	target := strings.TrimPrefix(stage, "team-")
	if target == "login-desktop" {
		target = "desktop"
	}
	ref := teamProfile.FindStringSubmatch(str(definition, "prerequisite"))
	if ref == nil {
		if target != "desktop" || camera {
			return problem(400, "普通团队图形用例需要已登录桌面，请核对用例前置条件")
		}
		return nil
	}
	profile := find(catalogue, ref[1])
	if profile == nil || profile["custom"] == true || profile["session"] != target {
		return problem(409, "此工位缺少匹配的内置执行环境，请核对用例前置条件、阶段和工位版本")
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
	for _, step := range steps {
		for _, key := range []string{"session", "desktop", "fixture", "camera_test_card", "login_action", "input_limits", "required_inputs", "pixel_check", "requirement"} {
			if value, ok := profile[key]; ok {
				step[key] = value
			}
		}
	}
	return nil
}
