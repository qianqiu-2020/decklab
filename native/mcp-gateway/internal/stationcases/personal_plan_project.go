package stationcases

import (
	"context"
	"regexp"
	"strings"
	"unicode/utf8"
)

var planProjectCode = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$`)

func ValidProjectCode(code string) bool { return planProjectCode.MatchString(code) }

// Only expose enabled projects and the fields needed to choose one. In
// particular, remarks and device metadata don't belong in a case definition.
func (p *Platform) personalPlanProjects(ctx context.Context) ([]object, error) {
	raw, err := p.call(ctx, "listProjects", object{})
	if err != nil {
		return nil, err
	}
	rows, err := objects(raw)
	if err != nil {
		return nil, err
	}
	out := make([]object, 0, len(rows))
	seen := make(map[string]bool)
	for _, row := range rows {
		code, name := str(row["code"]), str(row["name"])
		if !planProjectCode.MatchString(code) || seen[code] || strings.TrimSpace(name) == "" || utf8.RuneCountInString(name) > 64 {
			return nil, invalid
		}
		seen[code] = true
		out = append(out, object{"code": code, "name": name})
	}
	return out, nil
}

// getCase returns applicable project names with the active labels, not
// project codes in caseInfo. Pending draft labels never govern a run.
func (p *Platform) personalPlanLabels(ctx context.Context, data, item object) error {
	labels, ok := data["caseLabels"].(object)
	if !ok && data["caseLabels"] != nil {
		return invalid
	}
	raw, present := labels["projects"]
	if !present {
		// Older endpoints have no project dimension on plans or cases.
		return nil
	}
	names, ok := raw.([]any)
	if !ok {
		return invalid
	}
	allowed := make(map[string]bool)
	for _, v := range names {
		if strings.TrimSpace(str(v)) == "" {
			return invalid
		}
		allowed[str(v)] = true
	}
	projects, err := p.personalPlanProjects(ctx)
	if err != nil {
		return err
	}
	options := make([]object, 0, len(projects))
	dedicated := len(allowed) > 0
	for _, project := range projects {
		if len(allowed) == 0 || allowed[str(project["name"])] {
			options = append(options, project)
			dedicated = dedicated && debianProject(str(project["code"]))
		}
	}
	item["projects_explicit"] = len(allowed) > 0
	if dedicated && len(options) == len(allowed) {
		item["required_system"] = "debian"
	}
	item["projects"], item["project"] = options, ""
	if len(options) == 1 {
		item["project"] = options[0]["code"]
	}
	return nil
}

// DefaultProject chooses between multiple applicable projects only if
// TitanX identifies this exact board model. Never infer a chip from a
// display label, serial prefix or the first entry in a list.
func (p *Platform) DefaultProject(ctx context.Context, m *Mapping, item object) string {
	options, _ := item["projects"].([]object)
	if len(options) < 2 || m == nil || m.model == "" {
		return str(item["project"])
	}
	raw, err := p.call(ctx, "listBoardModels", object{})
	if err != nil {
		return ""
	}
	models, err := objects(raw)
	if err != nil {
		return ""
	}
	var match object
	for _, model := range models {
		if strings.TrimSpace(str(model["model"])) != m.model {
			continue
		}
		if match != nil {
			return ""
		}
		match = model
	}
	if item["projects_explicit"] == true && (match["projectCode"] == "K1" || match["projectCode"] == "K3") && RequiresDebian(item, "") {
		for _, option := range options {
			if option["code"] == "Debian-"+str(match["projectCode"]) {
				return str(option["code"])
			}
		}
	}
	for _, option := range options {
		if option["code"] == match["projectCode"] && option["name"] == match["projectName"] {
			return str(option["code"])
		}
	}
	return ""
}

// CheckProject runs before admitting the task and again on the refreshed
// definition before starting the exact platform plan.
func (plan Plan) CheckProject(item object) error {
	projects, required := item["projects"].([]object)
	if !required && plan.Project == "" {
		return nil
	}
	if !required {
		return &Error{409, "当前 TitanX 接入不支持指定项目，请重新查看用例详情"}
	}
	if len(projects) == 0 {
		return &Error{409, "此用例没有适用的已启用项目，请在 TitanX 核对项目设置"}
	}
	if item["projects_explicit"] == false && RequiresDebian(item, plan.Project) {
		return &Error{409, "Debian 用例需要已评审的显式项目归属"}
	}
	if plan.Project == "" {
		return &Error{409, "无法唯一确定测试项目，请从团队用例详情的 projects 中选择项目并填写 project 标识"}
	}
	for _, project := range projects {
		if project["code"] == plan.Project {
			return nil
		}
	}
	return &Error{409, "所选项目不在此用例的适用项目中，请重新查看团队用例详情"}
}
