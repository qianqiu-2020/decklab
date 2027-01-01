package stationcases

import (
	"slices"
	"strings"

	"decklab/mcp-gateway/internal/stationshell"
)

// DebianDefinition recognizes the reserved namespace and the station's
// explicit GUI profile marker. A case title alone never changes execution.
func DebianDefinition(code, pre string) bool {
	code = strings.TrimPrefix(strings.ToUpper(code), "DEBIAN_")
	return code == "OS_DEBIAN" || strings.HasPrefix(code, "OS_DEBIAN_") || (code == "OS_DESKTOP_VISUAL" || strings.HasPrefix(code, "OS_DESKTOP_VISUAL_")) && VisualProfile(pre) != ""
}

func debianProject(code string) bool {
	return code == "Debian" || code == "Debian-K1" || code == "Debian-K3"
}

// RequiresDebian uses the resolved catalogue profile as well as legacy
// identifiers. Admission and the last check before start use the same rule.
func RequiresDebian(item object, project string) bool {
	return item["required_system"] == "debian" || debianProject(project) ||
		DebianDefinition(str(item["code"]), str(item["prerequisite"]))
}

func onlyDebianProjects(projects []string) bool {
	return len(projects) != 0 && !slices.ContainsFunc(projects, func(p string) bool { return !debianProject(p) })
}

func (p *Platform) checkDefinitionScope(code, pre string, projects []string, visual bool) error {
	env, err := p.CaseEnvironment(code, pre, "", visual)
	if err != nil {
		return err
	}
	if env.Debian && !onlyDebianProjects(projects) {
		return &Error{409, "Debian 专用用例请选择已启用的 Debian 项目（兼容 Debian-K1、Debian-K3），避免被其他系统的计划自动选中"}
	}
	return nil
}

type CaseEnvironment struct {
	BatchModel   string
	projectModel string
	stationBoard bool
	Debian       bool
	GNOME        bool
	Chip         string
	MemoryTool   bool
	Release      bool
	Medium       string
}

// A missing index is a supported legacy installation. Never drop checks
// of a present but unreadable index, including on publication.
func (p *Platform) CaseEnvironment(code, pre, project string, visual bool) (CaseEnvironment, error) {
	var idx *ReleaseIndex
	if p.LocalReleaseIndex != nil {
		var err error
		idx, err = p.LocalReleaseIndex()
		if err != nil {
			return CaseEnvironment{}, err
		}
	}
	return idx.Environment(code, pre, project, visual)
}

// Eligibility binds the installed reference, not a case's human label.
// A shared smoke script stays available to other systems. Require its
// offline dependency on Debian to avoid an implicit package installation.
func (idx *ReleaseIndex) Environment(code, pre, project string, visual bool) (CaseEnvironment, error) {
	env := CaseEnvironment{Debian: DebianDefinition(code, pre) || debianProject(project)}
	if idx != nil {
		profile := VisualProfile(pre)
		for _, c := range idx.Checks {
			// A new prefix cannot change the system of a built-in profile.
			if visual && profile != "" && c.ID == profile {
				env.Debian = true
			}
			for _, family := range []string{"K1", "K3"} {
				ref := c.Reference(family)
				if ref == nil || ref.Code != code {
					continue
				}
				if c.layer != "" || c.Mode == "system" {
					env.Debian = true
					env.GNOME = c.layer == "desktop"
					env.stationBoard = true
					if c.Mode == "system" {
						env.Chip = "K3"
					}
				}
				if ref.Target == "board" {
					env.MemoryTool = c.ID == "SYS-09"
					continue
				}
				env.Debian = true
				if c.Both == nil && project == "Debian" {
					env.Chip = family
					continue
				}
				if c.Both == nil && project != "" && project != family && project != "Debian-"+family {
					return env, &Error{409, "此发版用例与所选项目的芯片不匹配"}
				}
			}
		}
	}
	if !env.Debian {
		return env, nil
	}
	env.GNOME = visual || env.GNOME
	if project != "" && project != "Debian" {
		env.Chip = strings.TrimPrefix(project, "Debian-")
		if env.Chip != "K1" && env.Chip != "K3" {
			return env, &Error{409, "无法核对 Debian 用例的适用芯片"}
		}
	}
	return env, nil
}

func (e CaseEnvironment) Required() bool { return e.Debian || e.MemoryTool }

// Fixed read-only probes. No case definition, label or user input is
// interpolated into the shell. Validate each field before storing evidence.
const ReadCaseEnvironment = stationshell.ReadOSID + `
test -x /usr/bin/gnome-shell && echo gnome || echo other
tr -d '\000' </proc/device-tree/model 2>/dev/null || true
printf '\n'
command -v memtester >/dev/null 2>&1 && echo present || echo absent`

func (e CaseEnvironment) Check(raw string) (object, error) {
	lines := strings.Split(strings.TrimSuffix(strings.ReplaceAll(raw, "\r\n", "\n"), "\n"), "\n")
	if len(lines) != 4 || lines[0] == "" || lines[1] != "gnome" && lines[1] != "other" || lines[3] != "present" && lines[3] != "absent" {
		return nil, &Error{409, "未能核实当前板卡的执行环境，已停止下发"}
	}
	if e.Debian && lines[0] != "debian" {
		return nil, &Error{409, "该用例仅适用于 Debian，当前系统不匹配"}
	}
	if e.GNOME && lines[1] != "gnome" {
		return nil, &Error{409, "该图形用例需要 Debian GNOME 桌面"}
	}
	evidence := object{"debian": lines[0] == "debian", "gnome": lines[1] == "gnome"}
	if e.Chip != "" {
		if BoardChip(lines[2]) != e.Chip || e.projectModel != "" && debianModel(lines[2]) != e.projectModel || e.Release && !ReleaseBoard(lines[2], e.Chip) ||
			e.BatchModel != "" && !SameBatchModel(e.BatchModel, lines[2]) {
			return nil, &Error{409, "实读板卡型号与所选项目的芯片不符或无法确认"}
		}
		evidence["chip"] = e.Chip
	}
	if e.MemoryTool && lines[0] == "debian" {
		if lines[3] != "present" {
			return nil, &Error{409, "Debian 内存测试需要已核实的 memtester，已阻止在线安装"}
		}
		evidence["memtester"] = true
	}
	return evidence, nil
}
