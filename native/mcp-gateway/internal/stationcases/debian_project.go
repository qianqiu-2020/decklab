package stationcases

import (
	"context"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A project may own several chips. Only use platform model names from the
// enabled project, intersected with the chips it actually advertises.
func debianModels(row object) []string {
	models, err := definitionStrings(row["boardModels"])
	out := []string{}
	if err != nil {
		return out
	}
	chips := strings.Split(str(row["chip"]), ",")
	for i := range chips {
		chips[i] = strings.TrimSpace(chips[i])
	}
	for _, model := range models {
		family, _, ok := strings.Cut(model, "-")
		if ok && (family == "K1" || family == "K3") && slices.Contains(chips, "SPACEMIT-"+family) &&
			ValidProjectCode(model) && !slices.Contains(out, model) {
			out = append(out, model)
		}
	}
	return out
}

// The board is selected by its probed device-tree model, not the station
// nickname, the case prefix or the first chip in listProjects.
func debianModel(model string) string {
	if ReleaseBoard(model, "K1") {
		return "K1-MUSE-Pi-Pro"
	}
	switch strings.ToLower(strings.Join(strings.Fields(model), " ")) {
	case "spacemit k3 com260 ifx", "spacemit k3 com260":
		return "K3-CoM260"
	case "spacemit k3 pico-itx", "spacemit k3 pico itx":
		return "K3-Pico-ITX"
	case "spacemit k3 deb1":
		return "K3-Deb1"
	}
	return ""
}

// The platform assigns a project prefix to new copies. A stale response
// with the original owner must not bypass the board check. A code alone
// never grants access: the live project and its board list are mandatory.
func dedicatedDebianCase(item object) bool {
	code := strings.ToUpper(str(item["code"]))
	return strings.HasPrefix(code, "DEBIAN_") && DebianDefinition(code, str(item["prerequisite"]))
}

func CheckProjectBoard(item object, model string) error {
	if item["project"] != "Debian" && !dedicatedDebianCase(item) {
		return nil
	}
	name := debianModel(model)
	projects, err := visualObjects(item["projects"])
	if name != "" && err == nil && item["project"] == "Debian" && item["projects_explicit"] == true && len(projects) == 1 && projects[0]["code"] == "Debian" {
		models, ok := projects[0]["board_models"].([]string)
		if !ok {
			models, err = definitionStrings(projects[0]["board_models"])
		}
		if err == nil && slices.Contains(models, name) {
			return nil
		}
	}
	return &Error{409, "无法确认当前板型属于 TitanX 的 Debian 项目，请核对板型和项目配置"}
}

// Keep the physical model for the final definition refresh, independently
// of the plan's project code. A family-specific pin still limits the chip.
func (plan *Plan) BindProjectBoard(item object, model string, env *CaseEnvironment) error {
	if plan.Project != "Debian" {
		return nil
	}
	if item["project"] != plan.Project {
		return invalid
	}
	if err := CheckProjectBoard(item, model); err != nil {
		return err
	}
	if err := env.BindDebianModel(model); err != nil {
		return err
	}
	plan.boardModel = model
	return nil
}

// BindDebianModel makes the last ADB probe check the exact approved board
// model, even for two different models of the same chip.
func (env *CaseEnvironment) BindDebianModel(model string) error {
	chip, name := BoardChip(model), debianModel(model)
	if env.stationBoard && !BatchBoard(model) || name == "" || chip == "" || env.Chip != "" && env.Chip != chip {
		return &Error{409, "此 Debian 用例与实板芯片不匹配"}
	}
	// The project groups several aliases. A layered script is approved for
	// the specific station model, just like the full board-script batch.
	if env.stationBoard {
		env.BatchModel = model
	}
	env.Chip, env.projectModel = chip, name
	return nil
}

// MatchesProjectBoard compares the live model with the one bound to this plan,
// including plans that contain several board scripts for one device.
func (plan Plan) MatchesProjectBoard(model string) bool {
	return plan.Project != "Debian" || plan.boardModel != "" && debianModel(plan.boardModel) == debianModel(model)
}

// A multi-chip project is a case namespace, not a hardware selection.
// Use the project-scoped model catalogue before the only write. Never
// retry a draft without chip after an error or an ambiguous acknowledgement.
func (plan Plan) draftChip(ctx context.Context, session *mcp.ClientSession) (string, error) {
	if plan.Project != "" && plan.Project != "Debian" {
		// Existing single-chip groups, including legacy cross-project cases.
		return "", nil
	}
	fields, err := projectToolProperties(ctx, session, "createTestPlan")
	if err != nil {
		return "", err
	}
	if fields["project"] != nil && plan.Project == "" {
		return "", &Error{409, "当前 TitanX 要求创建计划时选择所属项目，请重新读取用例"}
	}
	field, present := fields["chip"]
	if !present {
		// Older case-only drafts are still bound to the exact device code.
		return "", nil
	}
	spec, _ := field.(object)
	if spec["type"] != "string" || fields["project"] == nil || plan.Project == "" {
		return "", invalid
	}
	raw, err := callInSession(ctx, session, "listBoardModels", object{"project": plan.Project})
	if err != nil {
		return "", err
	}
	models, err := objects(raw)
	if err != nil {
		return "", err
	}
	name, expected := debianModel(plan.boardModel), "SPACEMIT-"+BoardChip(plan.boardModel)
	match := ""
	for _, model := range models {
		if model["name"] == name {
			if match != "" || model["chip"] != expected {
				return "", badPlan
			}
			match = str(model["chip"])
		}
	}
	if match == "" {
		return "", &Error{409, "当前板型不在 TitanX 项目中，请核对项目的芯片和板型"}
	}
	return match, nil
}
