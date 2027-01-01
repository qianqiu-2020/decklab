package stationapi

import (
	"encoding/json"
	"reflect"
	"strings"

	"decklab/mcp-gateway/internal/stationcases"
)

func fullProject(id string) string {
	if id == "PWR-02" {
		return "K3"
	}
	return "Debian"
}

func fullDesktop(cat Object) bool {
	return cat["desktop_usb_supported"] == true && cat["session_handoff_supported"] == true &&
		cat["desktop_checks_supported"] == true && cat["pinyin_input_supported"] == true && str(cat, "test_user") != "" &&
		cat["desktop_available"] != false
}

// Compare the reply with a separate read of the installed inventory. The
// template is never authority to schedule more rounds, tasks or checkpoints.
func (o releaseOptions) validFullPlan(plan CasePlan, coverage, cat Object) bool {
	var view stationcases.StationSelection
	raw, err := json.Marshal(cat["release_selection"])
	if err != nil || cat["debian_release_full"] != true || json.Unmarshal(raw, &view) != nil ||
		o.suite == "version" && (!fullDesktop(cat) || view.Rounds["aging"] != 500) {
		return false
	}
	groups, err := view.FullGroups(o.suite, o.chip, cat["video_site_available"] == true)
	if err != nil || !sameFullGroups(groups, coverage["groups"]) || coverage["verify_case"] != (o.verify != nil) ||
		len(plan.Steps) == 0 || !reflect.DeepEqual(plan.Steps[0], debianGate()) {
		return false
	}
	rows := list(coverage, "selected")
	next, casePos := 1, 0
	var batches [][]int
	verify := func() bool {
		if o.verify == nil || plan.Steps[next-1].Kind == "shell" {
			return true
		}
		if next >= len(plan.Steps) || !reflect.DeepEqual(plan.Steps[next], *o.verify) {
			return false
		}
		next++
		return true
	}
	if !verify() {
		return false
	}
	seen := map[string]bool{}
	for _, g := range groups {
		var batch []int
		for j, id := range g.Checks {
			host := g.Suite == "aging" || g.Suite == "system" && j == 1
			if host && !verify() || casePos >= len(rows) || next >= len(plan.Steps) || id == "" || seen[id] {
				return false
			}
			seen[id] = true
			row, _ := rows[casePos].(Object)
			n, ok := number64(row, "step")
			step := plan.Steps[next]
			if !ok || n != int64(next+1) || row["id"] != id || row["project"] != fullProject(id) || step.CaseCode == "" ||
				(g.Suite == "board" && g.Layer == "desktop") != (row["required_desktop"] == "gnome") {
				return false
			}
			if g.Visual() {
				stage := "team-login-desktop"
				if g.Suite == "login" {
					stage = "team-login"
				}
				if step.Kind != "visual" || step.Stage != stage || step.Catalog != cat["revision"] || step.DesktopTransport != "usb" ||
					!strings.HasPrefix(step.CaseID, "TX-") || !revisionHash.MatchString(step.VisualSHA) ||
					g.Suite == "pinyin" && (id != step.CaseID || !stationcases.IsPinyin(id, step.CaseCode, step.VisualSHA)) {
					return false
				}
			} else {
				rounds := 1
				if g.Suite == "aging" {
					rounds = 500
				}
				if step.Kind != "titanx" || step.Rounds != rounds || step.Project != fullProject(id) || host != (step.ScriptSHA != "") ||
					host == (step.BoardSHA != "") || strings.HasPrefix(id, "TX-") && id != "TX-"+step.CaseID {
					return false
				}
			}
			if g.Batched() {
				batch = append(batch, next+1)
			}
			next++
			casePos++
			if host && !verify() {
				return false
			}
		}
		if len(batch) > 0 {
			batches = append(batches, batch)
		}
	}
	return casePos == len(rows) && verify() && next == len(plan.Steps) && reflect.DeepEqual(batches, plan.TeamBatches)
}

func sameFullGroups(groups []stationcases.ReleaseGroup, wire any) bool {
	var response []stationcases.ReleaseGroup
	raw, err := json.Marshal(wire)
	return err == nil && json.Unmarshal(raw, &response) == nil && reflect.DeepEqual(response, groups)
}
