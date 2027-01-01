package stationcases

import (
	"fmt"
	"slices"
	"strings"
)

// Use the probed device tree model, never a user label, slot or project.
func BoardChip(model string) string {
	fields := strings.Fields(strings.ToLower(model))
	if len(fields) >= 2 && fields[0] == "spacemit" {
		switch fields[1] {
		case "k1", "k1-x":
			return "K1"
		case "k3":
			return "K3"
		}
	}
	return ""
}

func ReleaseBoard(model, chip string) bool {
	if BoardChip(model) != chip || chip == "" {
		return false
	}
	if chip == "K1" {
		fields := strings.Fields(strings.ToLower(model))
		return (len(fields) == 3 || len(fields) == 4 && fields[3] == "board") && fields[2] == "muse-pi-pro"
	}
	return true
}

func OtherChip(project, chip string) bool {
	code := strings.TrimPrefix(project, "Debian-")
	return chip != "" && (code == "K1" || code == "K3") && code != chip
}

func ReleaseMedium(check, chip string) string {
	if check == "RBT-01" {
		switch chip {
		case "K1":
			return "emmc"
		case "K3":
			return "ufs"
		}
	}
	return ""
}

// DebianCheck finds the last explicit Debian-only gate before a step.
// A flash invalidates evidence about the previously installed OS.
func DebianCheck(steps []PlanStep, before int) int {
	for i := before - 1; i >= 0; i-- {
		switch steps[i].Kind {
		case "check":
			if slices.Equal(steps[i].Systems, []string{"debian"}) {
				return i
			}
			return -1
		case "flash":
			return -1
		}
	}
	return -1
}

func (c ReleaseCheck) sharedScript() bool {
	if c.Mode == "system" && c.K3 != nil || c.layer != "" && c.Mode == "board" && c.Both != nil {
		return true
	}
	if c.Both == nil {
		return false
	}
	if c.Mode == "titanx" && c.Both.Target == "board" {
		return c.batchOnly || c.ID == "SYS-08" || c.ID == "SYS-09" || c.ID == "SYS-11"
	}
	return c.ID == "PWR-02" && c.Mode == "reboot" && c.Both.Target == "pc"
}

// Project resolves the case owner independently from the physical chip.
// The two chips use the same Debian board scripts. Only the suspend
// check still shares an upstream K3 host script.
func (c ReleaseCheck) Project(chip string, item object) (string, error) {
	invalid := &Error{409, "请核对当前已评审用例的显式项目和板型"}
	ref := c.Reference(chip)
	if ref == nil || chip != "K1" && chip != "K3" {
		return "", invalid
	}
	if item["projects_explicit"] != true {
		return "", invalid
	}
	options, err := visualObjects(item["projects"])
	if err != nil {
		return "", invalid
	}
	codes := make(map[string]bool, len(options))
	for _, p := range options {
		code := str(p["code"])
		if !ValidProjectCode(code) || codes[code] {
			return "", invalid
		}
		codes[code] = true
	}
	if ref.Target == "board" && !c.sharedScript() {
		return "", invalid
	}
	// A copied release reference cannot acquire the old project's permissions
	// by retaining a stale label. Verify the resolved owner as well as options.
	if c.Mode == "system" || ref.Target == "board" || strings.HasPrefix(ref.Code, "DEBIAN_") || codes["Debian"] {
		if !codes["Debian"] || len(codes) != 1 || item["project"] != "Debian" {
			return "", invalid
		}
		return "Debian", nil
	}
	if codes["Debian-"+chip] {
		return "Debian-" + chip, nil
	}
	if codes[chip] {
		return chip, nil
	}
	if chip == "K1" && len(codes) == 1 && codes["K3"] && c.sharedScript() {
		return "K3", nil
	}
	return "", invalid
}

// Match either identifier to find stale references, then require BOTH
// identifiers, the execution site and the digest from the installed index.
// A template is editable; the plan name and its coverage are not proof.
func (idx *ReleaseIndex) ScriptCheck(step PlanStep, chip string, item object) (string, error) {
	if idx == nil || step.Kind != "titanx" {
		return "", nil
	}
	for _, c := range idx.Checks {
		if !c.sharedScript() && c.ID != "RBT-01" {
			continue
		}
		for _, pin := range []*ReleaseReference{c.Both, c.K1, c.K3} {
			if pin == nil || pin.ID != step.CaseID && pin.Code != step.CaseCode {
				continue
			}
			project, err := c.Project(chip, item)
			if c.Mode == "system" && step.Rounds != 1 || err != nil || pin != c.Reference(chip) || step.Project != project ||
				step.CaseID != pin.ID || step.CaseCode != pin.Code || fmt.Sprint(item["id"]) != pin.ID || item["code"] != pin.Code ||
				item["personal"] != true || item["runnable"] != true || item["execution_mode"] != "script" ||
				item["target"] != pin.Target || item["script_sha256"] != pin.SHA ||
				pin.Target == "board" && (step.BoardSHA != pin.SHA || step.ScriptSHA != "" || step.Rounds != 1) ||
				pin.Target == "pc" && (step.ScriptSHA != pin.SHA || step.BoardSHA != "" || item["reviewed"] != true || step.Rounds < 1 || step.Rounds > 500) {
				return "", &Error{409, "发版脚本的编号、项目、芯片、位置、摘要或轮次与工位清单不一致"}
			}
			return c.ID, nil
		}
	}
	return "", nil
}

// This constraint belongs to one admitted child. It is neither a field in
// createTestPlan nor a hint for selecting another device during recovery.
type releaseScript struct {
	index       *ReleaseIndex
	step        PlanStep
	chip, check string
}

func (r releaseScript) validate(item object) error {
	check, err := r.index.ScriptCheck(r.step, r.chip, item)
	if err != nil {
		return err
	}
	if check == "" || check != r.check {
		return ErrReleaseIndex
	}
	return nil
}

// BindRelease pins the original reviewed step for the second getCase
// between platform creation and start, including the singleton-project rule.
func (plan *Plan) BindRelease(p *Platform, step PlanStep, chip, check string, item object) (CaseEnvironment, error) {
	if p.LocalReleaseIndex == nil {
		return CaseEnvironment{}, ErrReleaseIndex
	}
	idx, err := p.LocalReleaseIndex()
	if err != nil {
		return CaseEnvironment{}, err
	}
	return plan.BindIndexedRelease(idx, step, chip, check, item)
}

func (plan *Plan) BindIndexedRelease(idx *ReleaseIndex, step PlanStep, chip, check string, item object) (CaseEnvironment, error) {
	if idx == nil || step.CaseID != fmt.Sprint(plan.CaseID) || step.CaseCode != plan.CaseCode || plan.Project != step.Project ||
		plan.Rounds != step.Rounds || plan.VisualSHA256 != "" || plan.ScriptSHA256 == "" || plan.ScriptSHA256 != step.BoardSHA && plan.ScriptSHA256 != step.ScriptSHA {
		return CaseEnvironment{}, ErrReleaseIndex
	}
	r := &releaseScript{index: idx, step: step, chip: chip, check: check}
	if err := r.validate(item); err != nil {
		return CaseEnvironment{}, err
	}
	plan.release = r
	return CaseEnvironment{Debian: true, GNOME: idx.DesktopBoard(check), stationBoard: idx.requiresBoard(check), Chip: chip, Release: true, Medium: ReleaseMedium(check, chip), MemoryTool: check == "SYS-09"}, nil
}
