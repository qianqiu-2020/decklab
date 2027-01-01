package stationcases

import (
	"context"
	"regexp"
	"strings"
	"unicode/utf8"
)

var planProjectCode = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$`)

func ValidProjectCode(code string) bool { return planProjectCode.MatchString(code) }

// A key may identify one enabled project by code, display name, or both.
// A code must never silently win over another project's name.
func uniqueProjectCode(projects []object, key string) (string, error) {
	var code string
	for _, project := range projects {
		if key == project["code"] || key == project["name"] {
			if code != "" {
				return "", &Error{409, "TitanX 项目名称或标识不唯一，请核对项目目录"}
			}
			code = str(project["code"])
		}
	}
	return code, nil
}

// Only expose enabled projects and the fields needed to choose one. In
// particular, remarks and device metadata don't belong in a case definition.
func (p *Platform) personalPlanProjects(ctx context.Context) ([]object, error) {
	raw, err := p.call(ctx, "listProjects", object{})
	if err != nil {
		return nil, err
	}
	return enabledProjects(raw)
}

func enabledProjects(raw any) ([]object, error) {
	rows, err := objects(raw)
	if err != nil {
		return nil, err
	}
	out := make([]object, 0, len(rows))
	seen := make(map[string]bool)
	for _, row := range rows {
		// listProjects normally returns enabled rows only. Do not revive a
		// disabled project if a server includes it with an explicit flag.
		if enabled, ok := row["enabled"]; ok && enabled != true {
			continue
		}
		if enabled, ok := row["isEnabled"]; ok && enabled != true {
			continue
		}
		code, name := str(row["code"]), str(row["name"])
		if !planProjectCode.MatchString(code) || seen[code] || strings.TrimSpace(name) == "" || utf8.RuneCountInString(name) > 64 {
			return nil, invalid
		}
		seen[code] = true
		option := object{"code": code, "name": name}
		if code == "Debian" {
			option["board_models"] = debianModels(row)
		}
		out = append(out, option)
	}
	return out, nil
}

// getCase can return one name or code, or the older array of names.
// Never take a project from caseInfo, a draft or the device's own project.
func (p *Platform) personalPlanLabels(ctx context.Context, data, item object) error {
	labels, ok := data["caseLabels"].(object)
	if !ok && data["caseLabels"] != nil {
		return invalid
	}
	raw, plural := labels["projects"]
	one, single := labels["project"]
	item["projects_explicit"] = false
	if !plural && !single {
		// Older endpoints have no project dimension. Keep their no-project
		// requests working without making the case eligible for a release.
		return nil
	}
	var names []string
	if plural {
		var err error
		if names, err = definitionStrings(raw); err != nil {
			return err
		}
	}
	if single && (str(one) == "" || strings.TrimSpace(str(one)) != one || strings.ContainsRune(str(one), 0) || plural && len(names) != 1) {
		return invalid
	}
	projects, err := p.personalPlanProjects(ctx)
	if err != nil {
		return err
	}
	// Resolve each label independently. Counts alone cannot distinguish a
	// missing name plus a duplicate from two distinct enabled projects.
	allowed := make(map[string]bool)
	explicit := len(names) > 0 || single
	for _, name := range names {
		matches := 0
		for _, project := range projects {
			if name == project["name"] {
				code := str(project["code"])
				explicit = explicit && !allowed[code]
				allowed[code] = true
				matches++
			}
		}
		explicit = explicit && matches == 1
	}
	if single && one == "通用" && !plural {
		// Generic cases can be planned, but the label is never an explicit
		// project binding for a dedicated Debian run.
		explicit = false
		single = false
	}
	if single {
		code, err := uniqueProjectCode(projects, str(one))
		if err != nil {
			return err
		}
		if plural && (!explicit || !allowed[code]) {
			return &Error{409, "TitanX 生效项目与旧项目列表不一致"}
		}
		if code != "" {
			allowed[code] = true
		}
		explicit = code != ""
	}
	options := make([]object, 0, len(projects))
	dedicated := explicit
	for _, project := range projects {
		code := str(project["code"])
		if !single && len(names) == 0 || allowed[code] {
			options = append(options, project)
			dedicated = dedicated && debianProject(code)
		}
	}
	item["projects_explicit"] = explicit
	if dedicated {
		item["required_system"] = "debian"
	}
	item["projects"], item["project"] = options, ""
	if len(options) == 1 && (explicit || !single && len(names) == 0) {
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
		name := str(model["model"])
		if name == "" {
			name = str(model["name"])
		}
		if strings.TrimSpace(name) != m.model {
			continue
		}
		if match != nil {
			return ""
		}
		match = model
	}
	// A multi-chip project can share the model with the chip project.
	// Without an explicit project mapping, only the exact chip project
	// can be suggested for a generic case, never the Debian project.
	if match != nil && match["projectCode"] == nil && match["projectName"] == nil && !RequiresDebian(item, "") {
		chip, ok := strings.CutPrefix(str(match["chip"]), "SPACEMIT-")
		if ok && (chip == "K1" || chip == "K3") && strings.HasPrefix(m.model, chip+"-") {
			for _, option := range options {
				if option["code"] == chip {
					return chip
				}
			}
		}
		return ""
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
	if dedicatedDebianCase(item) && (plan.Project != "Debian" || item["project"] != "Debian" || item["projects_explicit"] != true) {
		return &Error{409, "请核对 Debian 用例的显式项目归属"}
	}
	if plan.release != nil {
		if err := plan.release.validate(item); err != nil {
			return err
		}
	}
	projects, err := visualObjects(item["projects"])
	if item["projects"] == nil && plan.Project == "" {
		return nil
	}
	if err != nil {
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
			if plan.Project == "Debian" && (item["project"] != plan.Project || plan.boardModel != "" && CheckProjectBoard(item, plan.boardModel) != nil) {
				return &Error{409, "Debian 所属项目或板型范围已变化，请重新核对用例"}
			}
			return nil
		}
	}
	return &Error{409, "所选项目不在此用例的适用项目中，请重新查看团队用例详情"}
}
