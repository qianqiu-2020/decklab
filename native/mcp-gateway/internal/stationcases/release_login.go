package stationcases

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

// A published project selects the definition. It never selects a different
// board. Each exception has a separate approval of the shipped raw rows and
// profiles in catalogue order. Execution order follows the reviewed groups.
const PinyinCheck = "TX-4931"
const signIn = "GUI-25"

type loginGroup struct {
	suite, approval string
	order           []string
}

var loginGroups = []loginGroup{
	{"login", "ad0b40f5e9635e87ca1e1b694d1b7a2991a85f590a01f2e829668212aaf0a130",
		[]string{"GUI-27", "GUI-25", "GUI-26", "GUI-28"}},
	{"desktop", "f75205c58d728be42f4fb88c1d1349f858139c5180f8507d40ea33b1990dbfca",
		[]string{"GUI-05", "GUI-06", "GUI-08", "GUI-09", "GUI-10", "GUI-11", "GUI-16", "GUI-13", "GUI-15", "GUI-18", "GUI-19", "GUI-20", "GUI-21", "GUI-12"}},
	{"pinyin", "42a7bc5e651d182373199146059ded8a801ea90cddbc45e5092cbe101608f753", []string{PinyinCheck}},
}

// The ten-step case has no local GUI alias. Its only local dependency is
// the protected sign-in profile. Never add it to the general release index.
// Only the legacy K3 project uses the cross-chip exception below.
var pinyinReference = ReleaseReference{ID: "4931", Code: "OS_DEBIAN_FCITX_0001", SHA: "500a22725e84bbc306efb20a2e4af30edf2c65e11af6df799550a66c47509a7a", Target: "desktop"}
var debianPinyin = ReleaseReference{ID: "4990", Code: "DEBIAN_OS_DEBIAN_FCITX_0001", SHA: "ea7666cfa6073c6a6d5fc775eb9e91eef6bd9bc90a618558ce4b61529a5e0c83", Target: "desktop"}

// IsPinyin identifies only the reviewed ten-step definition, even when
// another desktop case references the same input method.
func IsPinyin(id, code, sha string) bool {
	return id == PinyinCheck && code == pinyinReference.Code && sha == pinyinReference.SHA ||
		id == "TX-"+debianPinyin.ID && code == debianPinyin.Code && sha == debianPinyin.SHA
}

func approvedLogin(doc object, groups []loginGroup) map[string]visualPin {
	plan, _ := doc["release_plan"].(object)
	checks, e := objects(plan["checks"])
	profiles, pe := objects(doc["gui_checks"])
	if e != nil || pe != nil {
		return nil
	}
	pins := map[string]visualPin{}
	for _, group := range groups {
		// Sign-in is the first local step for both desktop and pinyin.
		rows, local := []object{}, []object{}
		lookup := map[string]object{}
		for _, r := range checks {
			if r["mode"] == group.suite && r["both"] != nil && !desktopExtension(str(r["id"])) {
				rows = append(rows, r)
			}
		}
		for _, p := range profiles {
			id := str(p["id"])
			if id == signIn || slices.Contains(group.order, id) {
				local = append(local, p)
				lookup[id] = p
			}
		}
		parts := []any{rows, local}
		if group.suite == "desktop" {
			parts = append(parts, doc["media_test_user"])
		}
		canonical, err := json.Marshal(parts)
		if err != nil || fmt.Sprintf("%x", sha256.Sum256(canonical)) != group.approval || lookup[signIn]["login_action"] != "sign-in" {
			continue
		}
		if group.suite == "pinyin" {
			pins[PinyinCheck] = visualPin{profile: PinyinCheck, ref: pinyinReference}
			continue
		}
		for _, r := range rows {
			id := str(r["id"])
			ref, _ := r["both"].(object)
			p := lookup[id]
			if p != nil && ref["target"] == "desktop" {
				pins[id] = visualPin{profile: id, ref: ReleaseReference{ID: str(ref["id"]), Code: str(ref["code"]), SHA: str(ref["sha256"]), Target: "desktop"}, command: str(p["steps"]), expected: str(p["assertion"])}
			}
		}
	}
	return pins
}

func (idx *ReleaseIndex) HasK1Group(suite string) bool {
	if idx != nil {
		for _, g := range loginGroups {
			if g.suite == suite {
				for _, id := range g.order {
					if idx.login[id].profile != id {
						return false
					}
				}
				return true
			}
		}
	}
	return false
}

func (idx *ReleaseIndex) K1Selection(suite string, ids []string) bool {
	if suite == "setup" {
		return idx.SetupSelection(ids)
	}
	for _, g := range loginGroups {
		if g.suite == suite && slices.Equal(ids, g.order) {
			return idx.HasK1Group(suite)
		}
	}
	return false
}

func (idx *ReleaseIndex) K1VisualMember(step PlanStep, item object) (string, error) {
	if step.Stage == "team-setup" {
		return idx.K1SetupMember(step, item)
	}
	invalid := errors.New("请核对登录、桌面或拼音专项的原目录、已评审项目、个人设备和 USB 授权")
	if idx == nil {
		return "", invalid
	}
	id := VisualProfile(str(item["prerequisite"]))
	if step.CaseID == PinyinCheck {
		id = PinyinCheck
	}
	suite := K1VisualSuite(step)
	p, ok := idx.login[id]
	if !ok || !idx.HasK1Group(suite) || groupFor(id).suite != suite || !p.matches(step, item, checkedVisualSteps(step, item)) {
		return "", invalid
	}
	return id, nil
}

func K1VisualSuite(step PlanStep) string {
	switch step.Stage {
	case "team-setup":
		return "setup"
	case "team-login":
		return "login"
	case "team-login-desktop":
		if step.CaseID == PinyinCheck {
			return "pinyin"
		}
		return "desktop"
	}
	return ""
}

func groupFor(id string) loginGroup {
	for _, g := range loginGroups {
		if slices.Contains(g.order, id) {
			return g
		}
	}
	return loginGroup{}
}

// These are the only allowed transitions between shared visual runs.
// The same rules apply to a preview, the parent and the private worker.
type LoginRule struct {
	Suite, Action, Previous, Handoff string
	Offset                           int
}

func K1LoginRule(profile string) LoginRule {
	g := groupFor(profile)
	i := slices.Index(g.order, profile)
	if i < 0 {
		return LoginRule{}
	}
	rule := LoginRule{Suite: g.suite, Offset: i, Action: "sign-in"}
	if g.suite == "login" {
		rule.Action = []string{"reject-password", "sign-in", "lock-unlock", "logout-login"}[i]
	}
	if i > 0 {
		rule.Previous = g.order[i-1]
	}
	if i+1 < len(g.order) {
		stage := "team-login-desktop"
		if g.suite == "login" {
			stage = "team-login"
		}
		rule.Handoff = LoginHandoff(rule.Action, stage)
	}
	return rule
}
