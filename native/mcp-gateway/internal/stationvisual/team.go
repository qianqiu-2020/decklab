//go:build decklab_registry_slice

package stationvisual

import (
	"fmt"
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
	code, name, pre := str(item, "code"), str(item, "name"), str(item, "prerequisite")
	steps := rows(item["steps"])
	raw, decoded := item["steps"].([]any)
	if int64(integer(item["id"])) != id || decoded && len(raw) != len(steps) || item["visual_sha256"] != hash ||
		stationcases.VisualDigest(code, name, pre, steps) != hash {
		return nil, nil, problem(409, "团队图形用例已变化，请重新查看操作和每步预期")
	}
	// Keep the reviewed snapshot separate from local execution instructions.
	// It never enters the editable catalogue or the automatic release group.
	def := Object{"id": id, "code": code, "name": name, "prerequisite": pre, "steps": steps, "visual_sha256": hash}
	if len(steps) > 100 || !fits(name, 120) || strings.ContainsRune(name, 0) {
		return nil, nil, problem(400, "团队用例超过本地执行范围（名称 120 字，最多 100 步）")
	}
	instructions := teamStepInstructions
	if browser := str(payload, "preferred_browser"); browser != "" {
		instructions += fmt.Sprintf("本轮未指定浏览器名称的操作统一使用 %s。用例明确指定的应用优先。若无法使用所选浏览器，请报告 INCONCLUSIVE，不要安装软件或更改系统默认浏览器。\n", browser)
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
			"steps": instructions + message, "assertion": expected, "required_inputs": []any{},
		})
	}
	return def, business, nil
}
