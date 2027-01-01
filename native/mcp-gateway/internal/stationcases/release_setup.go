package stationcases

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
)

// The approval covers the original ordered setup rows AND local profiles,
// including the case numbers, codes, business digests and input budgets.
// Hash the two arrays of objects as read, before the UI supplies defaults.
// Re-review changes explicitly. A matching title or a "both" pin is not an
// authorization to borrow an arbitrary desktop case from another project.
const setupApproval = "308aa17544ca5b32a302238a0ca7cc4053336fd3238bae214f66b41b57880b68"

var errSetup = errors.New("请核对首次设置原目录、实板型号、个人设备、已评审项目及 USB 桌面授权")

type visualPin struct {
	profile           string
	ref               ReleaseReference
	command, expected string
}

// CatalogueIndex is shared by the collector and desktop executor. A stale
// local override may still serve its own cases, but cannot add this exception.
func CatalogueIndex(doc object, profiles []object, root string) (*ReleaseIndex, error) {
	idx, err := ParseReleaseIndex(doc["release_plan"], profiles)
	if err != nil || root == "" {
		return idx, err
	}
	path := filepath.Join(root, "visual-cases.json")
	same := false
	if st, e := os.Lstat(path); e == nil && st.Mode().IsRegular() {
		bundle, e := readCatalogue(root, root)
		same = e == nil && reflect.DeepEqual(bundle, doc)
	}
	// Keep the old anchored batch with a matching local override. Only
	// attach additional layers to the complete, identical packaged index.
	path = filepath.Join(root, "release-batch.json")
	if info, e := os.Lstat(path); e == nil && info.Mode().IsRegular() {
		if extra, e := readCatalogueObject(path); e == nil {
			if !same {
				delete(extra, "selection")
			}
			idx.attachBatch(extra)
		}
	}
	if same {
		idx.setup = approvedSetup(doc, setupApproval)
		idx.login = approvedLogin(doc, loginGroups)
		idx.desktop = approvedDesktop(doc, desktopApproval)
		idx.debianGroups = debianVisualGroups(doc)
		idx.attachFullGroups()
	}
	return idx, nil
}

// Copies in the Debian project have new IDs, codes and definition hashes.
// Advertise the verified groups without extending K3's cross-project pins.
func debianVisualGroups(doc object) map[string]bool {
	supported := map[string]bool{
		"setup": len(approvedSetup(doc, "646c0b27a348c8dba8bf78d29742137589725c02279941ad6c019d8c160c8bc4")) == 4,
	}
	// Pinyin has no release-plan rows. It uses the unchanged sign-in
	// profile and the separate ten-step check in IsPinyin.
	approvals := map[string]string{
		"login":   "ddd619a572930b4f53315f28b755e26595d94b1afca621ce71d4fbf6ffee7f4b",
		"desktop": "7b40eae7f29965d0ff9e4e3a6d5d73799f8cdd2b78cc56975b1ec16883400df9",
	}
	for _, g := range loginGroups {
		if approval, ok := approvals[g.suite]; ok {
			g.approval = approval
			supported[g.suite] = len(approvedLogin(doc, []loginGroup{g})) == len(g.order)
		}
	}
	return supported
}

func (idx *ReleaseIndex) SupportsK1Visual(suite string) bool {
	if idx == nil {
		return false
	}
	return idx.debianGroups[suite] || suite == "setup" && idx.HasK1Setup() || idx.HasK1Group(suite)
}

func approvedSetup(doc object, approval string) []visualPin {
	raw, _ := doc["release_plan"].(object)
	checks, e := objects(raw["checks"])
	profiles, pe := objects(doc["gui_checks"])
	if e != nil || pe != nil {
		return nil
	}
	checks = slices.DeleteFunc(checks, func(c object) bool { return c["mode"] != "setup" })
	profiles = slices.DeleteFunc(profiles, func(c object) bool { return c["session"] != "setup" })
	content, err := json.Marshal([][]object{checks, profiles})
	if err != nil || len(checks) != 4 || len(profiles) != 4 || fmt.Sprintf("%x", sha256.Sum256(content)) != approval {
		return nil
	}
	pins := make([]visualPin, len(checks))
	for i, c := range checks {
		ref, _ := c["both"].(object)
		p := profiles[i]
		if ref["target"] != "desktop" || c["id"] != p["id"] {
			return nil
		}
		pins[i] = visualPin{profile: str(c["id"]), ref: ReleaseReference{ID: str(ref["id"]), Code: str(ref["code"]), SHA: str(ref["sha256"]), Target: "desktop"}, command: str(p["steps"]), expected: str(p["assertion"])}
	}
	return pins
}

func (idx *ReleaseIndex) HasK1Setup() bool { return idx != nil && len(idx.setup) == 4 }

func (idx *ReleaseIndex) SetupSelection(ids []string) bool {
	if !idx.HasK1Setup() || len(ids) != 1 && len(ids) != len(idx.setup) {
		return false
	}
	for i, id := range ids {
		if idx.setup[i].profile != id {
			return false
		}
	}
	return true
}

func visualObjects(v any) ([]object, error) {
	if rows, ok := v.([]object); ok {
		return rows, nil
	}
	return objects(v)
}

// VisualNeedsBinding keeps target selection separate from project ownership.
// Preserve normal same-chip and dedicated-project eligibility.
func VisualNeedsBinding(chip string, item object) bool {
	if !RequiresDebian(item, str(item["project"])) {
		return false
	}
	options, err := visualObjects(item["projects"])
	if err != nil || chip == "" || item["projects_explicit"] != true {
		return true
	}
	for _, p := range options {
		if p["code"] == "Debian" && (chip == "K1" || chip == "K3") || p["code"] == chip || p["code"] == "Debian-"+chip {
			return false
		}
	}
	return true
}

// Check the same live, effective definition at template generation, at
// admission and on the executor's final load. No default project or draft.
func checkedVisualSteps(step PlanStep, item object) []object {
	switch item["review_status"] {
	case json.Number("2"), int64(2), 2, float64(2):
	default:
		return nil
	}
	if step.Kind != "visual" || step.DesktopTransport != "usb" ||
		!releaseHash.MatchString(step.Catalog) || item["personal"] != true || item["projects_explicit"] != true || item["project"] != "K3" ||
		item["runnable"] != true || item["reviewed"] != true ||
		item["target"] != "desktop" || item["execution_mode"] != "ai_visual" || item["desktop_access"] != "allowed" || item["desktop_usb_available"] != true ||
		item["required_system"] != "debian" || item["required_desktop"] != "gnome" || !planLabel(str(item["device_code"]), 256) ||
		item["device_state"] != "idle" {
		return nil
	}
	projects, err := visualObjects(item["projects"])
	steps, e := visualObjects(item["steps"])
	if err != nil || len(projects) != 1 || projects[0]["code"] != "K3" || e != nil || len(steps) == 0 {
		return nil
	}
	return steps
}

func (pin visualPin) matches(step PlanStep, item object, steps []object) bool {
	ref := pin.ref
	pre := str(item["prerequisite"])
	if len(steps) == 0 || step.CaseID != "TX-"+ref.ID || step.CaseCode != ref.Code || step.VisualSHA != ref.SHA ||
		fmt.Sprint(item["id"]) != ref.ID || item["code"] != ref.Code || item["visual_sha256"] != ref.SHA ||
		VisualDigest(ref.Code, str(item["name"]), pre, steps) != ref.SHA {
		return false
	}
	if pin.profile == PinyinCheck {
		return len(steps) == 10 && VisualProfile(pre) == ""
	}
	return len(steps) == 1 && VisualProfile(pre) == pin.profile && steps[0]["command"] == pin.command && steps[0]["expected"] == pin.expected
}

func (idx *ReleaseIndex) K1SetupMember(step PlanStep, item object) (string, error) {
	if !idx.HasK1Setup() || step.Stage != "team-setup" {
		return "", errSetup
	}
	steps := checkedVisualSteps(step, item)
	for _, pin := range idx.setup {
		if pin.matches(step, item, steps) {
			return pin.profile, nil
		}
	}
	return "", errSetup
}

// Only the reviewed plan can supply this context. The Web process also
// forwards it over the authenticated private desktop worker connection.
type SetupBinding struct {
	Plan                                           string
	Step                                           int
	Serial, Connection, Key, Device, Profile, Boot string
}

var setupPlanID = regexp.MustCompile(`^[0-9a-f]{24}$`)

func (link SetupBinding) Valid() bool {
	if !setupPlanID.MatchString(link.Plan) || link.Step < 2 || link.Step > MaxPlanSteps ||
		link.Key == "" || link.Serial == "" || link.Connection == "" || !planLabel(link.Device, 256) {
		return false
	}
	switch link.Profile {
	case "GUI-01":
		return link.Boot == ""
	case "GUI-02", "GUI-03", "GUI-17":
		return link.Boot != ""
	}
	return false
}

type setupKey struct{}

func WithSetupBinding(ctx context.Context, link SetupBinding) context.Context {
	return context.WithValue(ctx, setupKey{}, link)
}
func PlanSetup(ctx context.Context) (SetupBinding, bool) {
	link, ok := ctx.Value(setupKey{}).(SetupBinding)
	return link, ok
}
