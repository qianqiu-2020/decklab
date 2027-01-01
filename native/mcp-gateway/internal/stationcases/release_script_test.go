package stationcases

import (
	"fmt"
	"maps"
	"strconv"
	"strings"
	"testing"
)

func releaseItem(ref *ReleaseReference, projects ...string) object {
	options := []object{}
	for _, code := range projects {
		options = append(options, object{"code": code})
	}
	item := object{"id": ref.ID, "code": ref.Code, "script_sha256": ref.SHA, "target": ref.Target, "personal": true,
		"execution_mode": "script", "runnable": true, "reviewed": true, "projects": options, "projects_explicit": true}
	if len(projects) == 1 {
		item["project"] = projects[0]
	}
	return item
}

func TestCopiedReleaseRequiresResolvedDebianOwner(t *testing.T) {
	idx, _ := environmentFixture()
	for _, row := range idx.Checks {
		for _, chip := range []string{"K1", "K3"} {
			ref := row.Reference(chip)
			if ref == nil || row.ID == "PWR-02" {
				continue
			}
			ref.Code = "DEBIAN_DEMO_" + ref.ID
			item := releaseItem(ref, "Debian")
			if project, err := row.Project(chip, item); err != nil || project != "Debian" {
				t.Fatal(row.ID, chip, err)
			}
			unresolved := maps.Clone(item)
			delete(unresolved, "project")
			item["project"] = chip
			for _, bad := range []object{releaseItem(ref, chip), releaseItem(ref, "Debian", chip), unresolved, item} {
				if _, err := row.Project(chip, bad); err == nil {
					t.Fatal("accepted stale project", row.ID, chip, bad)
				}
			}
		}
	}
}

func TestSharedProjectBoundToReleaseScript(t *testing.T) {
	index, _ := environmentFixture()
	for _, c := range index.Checks[:5] {
		for _, chip := range []string{"K1", "K3"} {
			t.Run(c.ID+"-"+chip, func(t *testing.T) {
				ref := c.Reference(chip)
				project := "K3"
				if ref.Target == "board" {
					project = "Debian"
				}
				if c.ID == "RBT-01" {
					project = chip
				}
				s := PlanStep{Kind: "titanx", CaseID: ref.ID, CaseCode: ref.Code, Project: project}
				if ref.Target == "board" {
					s.BoardSHA, s.Rounds = ref.SHA, 1
				} else {
					s.ScriptSHA, s.Rounds = ref.SHA, 500
				}
				item := releaseItem(ref, project)
				item["project"] = project
				id, _ := strconv.ParseInt(ref.ID, 10, 64)
				p := Plan{Project: project, CaseID: id, CaseCode: s.CaseCode, ScriptSHA256: ref.SHA, Rounds: s.Rounds}
				platform := &Platform{LocalReleaseIndex: func() (*ReleaseIndex, error) { return &index, nil }}
				env, err := p.BindRelease(platform, s, chip, c.ID, item)
				if err != nil || p.CheckProject(item) != nil || !env.Release || !env.Debian || env.Chip != chip || env.MemoryTool != (c.ID == "SYS-09") {
					t.Fatal(env, err)
				}
				want := ""
				if c.ID == "RBT-01" {
					want = map[string]string{"K1": "emmc", "K3": "ufs"}[chip]
				}
				if env.Medium != want {
					t.Fatal("wrong root requirement", env)
				}
				newItem := releaseItem(ref, "K3", "K1")
				if (p.CheckProject(newItem) == nil) != (chip == project) {
					t.Fatal("did not re-evaluate project preference")
				}
				for _, change := range []object{{"id": "91"}, {"code": "DEMO_OTHER"}, {"personal": false}, {"execution_mode": "ai_visual"}, {"target": "desktop"}, {"script_sha256": strings.Repeat("f", 64)}, {"runnable": false}} {
					v := maps.Clone(item)
					maps.Copy(v, change)
					if p.CheckProject(v) == nil {
						t.Error("accepted changed case before start", change)
					}
				}
				for _, change := range []func(*PlanStep){
					func(s *PlanStep) { s.CaseID = "98" }, func(s *PlanStep) { s.CaseCode = "STALE" },
					func(s *PlanStep) { s.Rounds++ }, func(s *PlanStep) { s.Project = "Other" },
					func(s *PlanStep) { s.ScriptSHA, s.BoardSHA = "", "" },
				} {
					bad := s
					change(&bad)
					if _, e := index.ScriptCheck(bad, chip, item); e == nil {
						t.Error("accepted edited plan", bad)
					}
				}
				if _, err := p.BindRelease(&Platform{}, s, chip, c.ID, item); err == nil {
					t.Fatal("accepted absent catalogue")
				}
			})
		}
	}
}

func TestDebianCheckRequiresCurrentSystem(t *testing.T) {
	gate := PlanStep{Kind: "check", Systems: []string{"debian"}}
	for _, barrier := range []PlanStep{{Kind: "flash"}, {Kind: "check"}, {Kind: "check", Systems: []string{"bianbu"}}, {Kind: "check", Systems: []string{"debian", "bianbu"}}} {
		steps := []PlanStep{gate, {Kind: "shell"}, barrier, {Kind: "titanx"}, gate}
		if DebianCheck(steps, 0) != -1 || DebianCheck(steps, 2) != 0 || DebianCheck(steps, 3) != -1 || DebianCheck(steps, len(steps)) != 4 {
			t.Error("accepted stale or future system gate", barrier)
		}
	}
}

func TestReleaseProjectPreference(t *testing.T) {
	idx, _ := environmentFixture()
	for _, row := range idx.Checks[:5] {
		for _, chip := range []string{"K1", "K3"} {
			ref := row.Reference(chip)
			if ref.Target == "board" {
				for _, codes := range [][]string{{"K1"}, {"K3"}, {"Debian", chip}, {"Debian", "Debian"}, {"Debian"}} {
					for _, explicit := range []bool{false, true} {
						item := releaseItem(ref, codes...)
						item["projects_explicit"] = explicit
						got, e := row.Project(chip, item)
						if (e == nil) != (explicit && len(codes) == 1 && codes[0] == "Debian") || e == nil && got != "Debian" {
							t.Fatal(row.ID, chip, codes, explicit, got, e)
						}
					}
				}
				continue
			}
			for _, order := range [][]string{{"K1", "K3"}, {"K3", "K1"}, {"Debian-K1", "K3", "Debian-K3", "K1"}} {
				want := chip
				if len(order) == 4 && ref.Target == "pc" {
					want = "Debian-" + chip
				}
				if got, err := row.Project(chip, releaseItem(ref, order...)); err != nil || got != want {
					t.Error(row.ID, chip, order, got, err)
				}
			}
			for _, codes := range [][]string{{"K3", "OTHER"}, {"K3", "Debian-K3"}, {"K3", "K3"}, {"Debian-K3"}, {"K3"}, {"K1"}} {
				for _, explicit := range []bool{true, false} {
					item := releaseItem(ref, codes...)
					item["projects_explicit"] = explicit
					got, err := row.Project(chip, item)
					if err == nil && got != chip && got != "Debian-"+chip && !(chip == "K1" && got == "K3" && row.ID != "RBT-01" && len(codes) == 1 && explicit) {
						t.Errorf("unexpected borrowing %s %s %v %v %s", chip, row.ID, codes, explicit, got)
					}
				}
			}
		}
	}
	for _, row := range []ReleaseCheck{{ID: "GUI-01", Mode: "desktop", Both: &ReleaseReference{Target: "desktop"}}, {ID: "SYS-99", Mode: "titanx", Both: idx.Checks[0].Both}} {
		if _, err := row.Project("K1", releaseItem(row.Both, "K3")); err == nil {
			t.Error("unrelated case borrowed a project", row.ID)
		}
	}
	for _, pair := range [][2]string{{"K1", "K3"}, {"K3", "K1"}} {
		ref := idx.Checks[3].Reference(pair[0])
		bad := PlanStep{Kind: "titanx", CaseID: ref.ID, CaseCode: ref.Code, ScriptSHA: ref.SHA, Rounds: 500, Project: pair[1]}
		if _, err := idx.ScriptCheck(bad, pair[1], releaseItem(ref, pair[1])); err == nil {
			t.Fatal("accepted other medium", fmt.Sprint(pair))
		}
	}
}
