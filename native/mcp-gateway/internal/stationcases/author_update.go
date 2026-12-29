package stationcases

import (
	"context"
	"reflect"
	"strings"
)

// updateCase replaces the entire definition. Only patch the three editable
// fields, taking everything else from the same snapshot as the revision.
// The upstream tool has no conditional write or draft selector.
func (p *Platform) updateDefinition(ctx context.Context, d object) (object, error) {
	code, revision := str(d["case_code"]), str(d["revision"])
	if !validDefinitionCode(code) || !definitionRevision.MatchString(revision) || len(d) < 3 ||
		!authorFields(d, "case_code revision name prerequisite steps") {
		return nil, &Error{400, "请提供用例编号、当前版本及要修改的名称、前置条件或完整步骤"}
	}
	name, pre := strings.TrimSpace(str(d["name"])), strings.TrimSpace(str(d["prerequisite"]))
	_, rename := d["name"]
	_, replacePre := d["prerequisite"]
	if rename && !definitionText(name, 200) || replacePre && !definitionText(pre, 500) {
		return nil, &Error{400, "名称和前置条件不可改为空白，分别最多 200 字和 500 字"}
	}
	var steps []object
	if input, ok := d["steps"]; ok {
		var err error
		if steps, err = definitionSteps(input); err != nil {
			return nil, err
		}
	}

	raw, err := p.tool(ctx, "getCase", object{"caseCode": code})
	snapshot, _, parseErr := p.definitionSnapshot(ctx, code, raw)
	if err != nil || parseErr != nil || snapshot["revision"] != revision {
		return nil, &Error{409, "用例或草稿已变化，或无法核对当前版本。请重新读取用例再修改"}
	}
	item := snapshot["case"].(object)
	if snapshot["draft"] != nil || item["review_status"] == int64(1) {
		return nil, &Error{409, "用例已有草稿或正在评审，请先在 TitanX 处理，避免覆盖已有修改"}
	}
	args, err := replacementDefinition(raw, item)
	if err != nil {
		return nil, err
	}
	if !rename {
		name = str(item["name"])
	}
	if !replacePre {
		pre = str(item["prerequisite"])
	}
	projects, _ := args["projects"].([]string)
	project := str(item["project"])
	if project != "" {
		projects = []string{project}
	}
	visual := item["execution_mode"] == "ai_visual"
	if old := str(item["prerequisite"]); old != pre {
		if err := p.checkDefinitionScope(code, old, projects, visual); err != nil {
			return nil, err
		}
	}
	if err := p.checkDefinitionScope(code, pre, projects, visual); err != nil {
		return nil, err
	}
	if steps == nil {
		steps = args["steps"].([]object)
	}
	if name == item["name"] && pre == item["prerequisite"] && reflect.DeepEqual(steps, args["steps"]) {
		return nil, &Error{409, "用例内容未变化，未提交修改"}
	}
	args["caseName"], args["steps"] = name, steps
	if pre != "" {
		args["testPreCondition"] = pre
	}
	result, err := p.writeDefinition(ctx, "updateCase", args, project != "")
	if err != nil {
		return nil, err
	}
	if result["success"] == false && result["caseId"] == nil && result["caseCode"] == nil && result["effective"] == nil {
		return nil, &Error{409, "TitanX 未接受修改，请核对用例负责人、修改权限、标签和项目"}
	}
	if result["success"] != true || result["caseCode"] != code || number(result["caseId"]) < 1 ||
		definitionID(result["caseId"]) != item["case_id"] {
		return nil, invalid
	}
	out := object{"case_id": item["case_id"], "case_code": code, "message": "修改已提交，请重新读取用例确认是否生效"}
	if effective, known := result["effective"].(bool); known {
		out["effective"] = effective
		out["message"] = "修改已保存为草稿，评审通过后生效"
		if effective {
			out["message"] = "用例修改已生效"
		}
	}
	return out, nil
}

func replacementDefinition(raw, item object) (object, error) {
	// The read API exposes fields the replacement tool cannot carry.
	// Missing project metadata is also unsafe: omission clears all projects.
	blocked := &Error{409, "无法完整保留原用例的标签、项目、步骤或其他信息，请在 TitanX 修改"}
	main := raw["caseInfo"].(object)
	labels, _ := raw["caseLabels"].(object)
	// On single-project servers, omitting the firmware, environment and
	// remark fields preserves them. Never send an editable project.
	single := str(item["project"]) != ""
	if main["hasDraft"] != false || !single && labels["projects"] == nil || len(item["device_labels"].([]string)) != 0 ||
		main["testPreCondition"] != nil && main["testPreCondition"] != item["prerequisite"] ||
		!single && (main["dependsOnSpecialFirmware"] != nil && main["dependsOnSpecialFirmware"] != false ||
			main["remark"] != nil && main["remark"] != "" || main["testEnvDesc"] != nil && main["testEnvDesc"] != "") ||
		item["execution_mode"] != "script" && item["execution_mode"] != "ai_visual" {
		return nil, blocked
	}
	steps, err := definitionSteps(item["steps"])
	if err != nil {
		return nil, blocked
	}
	// getCase supplies project names. updateCase resolves them and rejects
	// ambiguous names. Omit both automation flags to preserve server values.
	args := object{"caseCode": item["case_code"], "executionMode": item["execution_mode"], "steps": steps, "projects": item["projects"]}
	for src, dest := range map[string]string{
		"level": "level", "functionalDomain": "domain", "systemModule1": "systemModule1",
		"systemModule2": "systemModule2", "caseType": "caseType", "priorityLevel": "priority",
	} {
		if (src == "caseType" || src == "priorityLevel") && (labels[src] == nil || labels[src] == "") {
			continue
		}
		if strings.TrimSpace(str(labels[src])) == "" {
			return nil, blocked
		}
		args[dest] = labels[src]
	}
	return args, nil
}
