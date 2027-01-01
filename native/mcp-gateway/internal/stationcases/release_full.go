package stationcases

import (
	"errors"
	"slices"
)

// A full plan reuses existing groups. Only the board script groups form
// platform batches. A group id is never sufficient to admit a step.
type ReleaseGroup struct {
	Suite  string   `json:"suite"`
	Layer  string   `json:"layer"`
	Group  int      `json:"group_id,omitempty"`
	Checks []string `json:"checks"`
}

// Pinyin is a separate ten-step team definition, not a new GUI alias.
func PinyinSupplement() ReleaseCheck {
	pin := debianPinyin
	return ReleaseCheck{ID: "TX-" + pin.ID, Title: "拼音输入", Mode: "desktop", Both: &pin}
}

var boardLayerSizes = [...]int{7, 8, 10, 4, 9}

func (idx *ReleaseIndex) attachFullGroups() {
	v := idx.Selection()
	if v == nil || len(v.Layers) != 7 || !idx.HasBatch() {
		return
	}
	// Never advertise a shorter or partially installed inventory as a full run.
	groups := []ReleaseGroup{{"daily-batch", "kernel", v.Groups["smoke"], v.Batch}}
	for i, n := range boardLayerSizes {
		l := v.Layers[i+1]
		if len(l.Checks) != n {
			return
		}
		groups = append(groups, ReleaseGroup{"board", l.Key, l.Group, l.Checks})
	}
	v.Full = groups
	if !idx.SupportsDesktopChecks() || !idx.debianGroups["login"] || !idx.debianGroups["desktop"] {
		return
	}
	groups = append(groups, ReleaseGroup{"system", "system", v.Groups["system"], v.System})
	for _, suite := range v.Layers[5].Station {
		// Setup needs a fresh image. Camera needs an operator and a test card.
		if suite == "setup" || suite == "camera" {
			continue
		}
		ids := idx.DesktopSelection(suite)
		if suite == "pinyin" {
			ids = []string{PinyinSupplement().ID}
		} else if suite == "login" || suite == "desktop" {
			for _, g := range loginGroups {
				if g.suite == suite {
					ids = slices.Clone(g.order)
				}
			}
		}
		if len(ids) == 0 {
			return
		}
		groups = append(groups, ReleaseGroup{suite, "desktop", v.Groups[suite], ids})
	}
	v.Full = append(groups, ReleaseGroup{"aging", "power", v.Groups["aging"], []string{"RBT-01", "PWR-02"}})
}

func (v *StationSelection) FullGroups(suite, chip string, video bool) ([]ReleaseGroup, error) {
	if v == nil || len(v.Full) < 6 || suite != "daily" && suite != "version" || chip != "K1" && chip != "K3" {
		return nil, ErrReleaseIndex
	}
	// This method also runs on the client with a remote catalogue. Check
	// the advertised groups against the same station's selection inventory.
	if len(v.Layers) != 7 || len(v.Batch) != 8 || v.Full[0].Suite != "daily-batch" || v.Full[0].Group != v.Groups["smoke"] || v.Full[0].Group <= 0 || !slices.Equal(v.Batch, v.Full[0].Checks) {
		return nil, ErrReleaseIndex
	}
	for i, n := range boardLayerSizes {
		l, g := v.Layers[i+1], v.Full[i+1]
		if g.Suite != "board" || g.Layer != l.Key || g.Group <= 0 || g.Group != l.Group || len(l.Checks) != n || !slices.Equal(g.Checks, l.Checks) {
			return nil, ErrReleaseIndex
		}
	}
	if suite == "daily" {
		return slices.Clone(v.Full[:6]), nil
	}
	if len(v.Full) != 16 || v.Full[6].Suite != "system" || len(v.System) != 2 || !slices.Equal(v.Full[6].Checks, v.System) || v.Full[15].Suite != "aging" || !slices.Equal(v.Full[15].Checks, []string{"RBT-01", "PWR-02"}) {
		return nil, errors.New("完整发版需要已核对的 Debian 桌面专项和老化用例")
	}
	var groups []ReleaseGroup
	for i, g := range v.Full {
		if i >= 6 && (g.Batched() || len(g.Checks) == 0 || g.Group != v.Groups[g.Suite] || g.Suite != "video-site" && g.Group <= 0) {
			return nil, ErrReleaseIndex
		}
		if g.Suite == "system" && chip != "K3" || g.Suite == "video-site" && !video {
			continue
		}
		groups = append(groups, g)
	}
	return groups, nil
}

func (g ReleaseGroup) Batched() bool { return g.Suite == "board" || g.Suite == "daily-batch" }
func (g ReleaseGroup) Visual() bool  { return g.Layer == "desktop" && !g.Batched() }

// The version plan checks the same reviewed definition as the standalone
// Pinyin entry. A case id alone cannot stand in for its ten input steps.
func MatchesReleaseProfile(check string, step PlanStep, item object) bool {
	if check != "TX-"+debianPinyin.ID {
		return VisualProfile(str(item["prerequisite"])) == check
	}
	// The collector has already computed visual_sha256 from the live detail.
	// Match the pin, not just the presence of a profile or a GUI label.
	rows, err := visualObjects(item["steps"])
	return err == nil && item["project"] == "Debian" && item["device_state"] == "idle" &&
		item["required_system"] == "debian" && item["required_desktop"] == "gnome" &&
		len(rows) == 10 && VisualProfile(str(item["prerequisite"])) == "" &&
		IsPinyin(step.CaseID, step.CaseCode, step.VisualSHA) && step.CaseID == check &&
		item["code"] == step.CaseCode && item["visual_sha256"] == step.VisualSHA
}
