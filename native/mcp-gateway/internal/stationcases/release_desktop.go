package stationcases

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// These are workflows, not additional platform groups. In particular the
// upgrade recheck references existing application and desktop cases.
var desktopSelections = map[string][]string{
	"desktop-basics":  {"GUI-04", "GUI-07", "GUI-14"},
	"applications":    {"GUI-29", "GUI-30", "GUI-40", "GUI-41"},
	"appearance":      {"GUI-31", "GUI-32", "GUI-33"},
	"sound":           {"GUI-34", "GUI-35", "GUI-36", "GUI-37", "GUI-38"},
	"video-site":      {"GUI-39"},
	"upgrade-desktop": {"GUI-40", "GUI-41", "GUI-06", "GUI-15"},
}

var probeNames = map[string]string{
	"GUI-29": "codium", "GUI-30": "keyboard", "GUI-31": "wallpaper", "GUI-32": "image", "GUI-33": "solid",
	"GUI-34": "mute", "GUI-35": "volume", "GUI-36": "balance", "GUI-37": "music", "GUI-38": "mpv",
	"GUI-39": "firefox", "GUI-40": "writer", "GUI-41": "about",
}

func DesktopProbe(id string) string     { return probeNames[id] }
func DesktopWorkflow(suite string) bool { return desktopSelections[suite] != nil }
func basicDesktop(id string) bool       { return slices.Contains(desktopSelections["desktop-basics"], id) }
func desktopExtension(id string) bool   { return basicDesktop(id) || DesktopProbe(id) != "" }

func (c ReleaseCheck) DesktopSuite() string {
	if c.Mode == "desktop" && c.Both != nil {
		for _, name := range []string{"desktop-basics", "applications", "appearance", "sound", "video-site"} {
			if slices.Contains(desktopSelections[name], c.ID) {
				return name
			}
		}
	}
	return ""
}

func (c ReleaseCheck) validDesktop(p object) bool {
	probe := DesktopProbe(c.ID)
	if c.DesktopProbe != probe {
		return false
	}
	if basicDesktop(c.ID) {
		mode := "interact"
		if c.ID == "GUI-04" {
			mode = "observe"
		}
		return c.Mode == "desktop" && c.K1 == nil && c.K3 == nil && p["desktop"] == mode
	}
	if probe == "" {
		return true
	}
	fixture := map[string]string{"image": "release-image.png", "music": "release-tone.ogg", "mpv": "release-av.mp4"}[probe]
	raw, _ := p["required_inputs"].([]any)
	if c.Mode != "desktop" || c.Both == nil || p["desktop"] != "interact" || str(p["fixture"]) != fixture || len(raw) == 0 {
		return false
	}
	for field, needed := range map[string]bool{"{file}": probe == "codium" || probe == "keyboard" || probe == "writer", "{url}": probe == "firefox", "{sample}": fixture != ""} {
		n := strings.Count(str(p["steps"]), field)
		if n > 1 || (n == 1) != needed {
			return false
		}
	}
	return true
}

// Bind the complete installed profiles, their exact references and the
// dedicated sign-in dependency. A writable override or a matching title
// cannot opt a model into a readback or a cleanup operation.
const desktopApproval = "81422d768e6e2739b98a82ec1b74df253ff8e476fcaf6d70d84604917c1e56d7"

func approvedDesktop(doc object, approval string) map[string]visualPin {
	plan, _ := doc["release_plan"].(object)
	checks, e := objects(plan["checks"])
	profiles, pe := objects(doc["gui_checks"])
	if e != nil || pe != nil {
		return nil
	}
	var rows, local []object
	lookup := map[string]object{}
	for _, r := range checks {
		if desktopExtension(str(r["id"])) {
			rows = append(rows, r)
		}
	}
	for _, p := range profiles {
		id := str(p["id"])
		if id == signIn || desktopExtension(id) {
			local = append(local, p)
			lookup[id] = p
		}
	}
	canonical, err := json.Marshal([]any{rows, local, doc["media_test_user"]})
	if err != nil || len(rows) != len(probeNames)+3 || fmt.Sprintf("%x", sha256.Sum256(canonical)) != approval || lookup[signIn]["login_action"] != "sign-in" {
		return nil
	}
	pins := map[string]visualPin{}
	for _, r := range rows {
		id := str(r["id"])
		ref, _ := r["both"].(object)
		p := lookup[id]
		if p == nil || ref["target"] != "desktop" {
			return nil
		}
		pins[id] = visualPin{profile: id, ref: ReleaseReference{ID: str(ref["id"]), Code: str(ref["code"]), SHA: str(ref["sha256"]), Target: "desktop"}, command: str(p["steps"]), expected: str(p["assertion"])}
	}
	return pins
}

func (idx *ReleaseIndex) SupportsDesktopChecks() bool {
	return idx != nil && len(idx.desktop) == len(probeNames)+3
}

func (idx *ReleaseIndex) DesktopSelection(suite string) []string {
	if !idx.SupportsDesktopChecks() || suite == "upgrade-desktop" && !idx.debianGroups["desktop"] {
		return nil
	}
	return slices.Clone(desktopSelections[suite])
}

// Check matches by profile, ID or code so changing any one of the three
// cannot turn a protected step into an ordinary screenshot-only test.
func (idx *ReleaseIndex) CheckDesktopStep(step PlanStep, item object, model string) error {
	id := VisualProfile(str(item["prerequisite"]))
	needed := DesktopProbe(id) != "" || basicDesktop(id) && (step.Stage == "team-desktop" || step.Stage == "team-login-desktop")
	if idx != nil {
		for _, pin := range idx.desktop {
			if step.CaseID == "TX-"+pin.ref.ID || item["code"] == pin.ref.Code {
				needed = true
				break
			}
		}
	}
	if !needed {
		return nil
	}
	invalid := errors.New("请核对桌面专项的工位版本、Debian 项目、实板、USB 登录授权和已评审步骤")
	if !idx.SupportsDesktopChecks() || !releaseHash.MatchString(step.Catalog) || step.Kind != "visual" || step.Stage != "team-login-desktop" || step.DesktopTransport != "usb" ||
		item["project"] != "Debian" || CheckProjectBoard(item, model) != nil || item["personal"] != true ||
		!planLabel(str(item["device_code"]), 256) || item["desktop_usb_available"] != true || item["desktop_access"] != "allowed" ||
		item["device_state"] != "idle" || item["runnable"] != true || item["reviewed"] != true || fmt.Sprint(item["review_status"]) != "2" ||
		item["target"] != "desktop" || item["execution_mode"] != "ai_visual" {
		return invalid
	}
	steps, e := visualObjects(item["steps"])
	if step.CaseCode == "" {
		step.CaseCode = str(item["code"])
	}
	if e != nil || !idx.desktop[id].matches(step, item, steps) {
		return invalid
	}
	return nil
}
