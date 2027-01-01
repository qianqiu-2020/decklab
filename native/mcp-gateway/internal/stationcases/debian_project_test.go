package stationcases

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestDebianPhysicalProject(t *testing.T) {
	index, _ := environmentFixture()
	projects, err := enabledProjects([]any{object{"code": "Debian", "name": "Debian", "chip": "SPACEMIT-K1,SPACEMIT-K3", "boardModels": []any{"K1-MUSE-Pi-Pro", "K3-CoM260", "K3-Pico-ITX", "K3-Deb1"}}})
	if err != nil {
		t.Fatal(err)
	}
	item := object{"project": "Debian", "projects": projects, "projects_explicit": true}
	for _, row := range []struct{ model, chip string }{
		{"SpacemiT K1-X MUSE-Pi-Pro board", "K1"}, {"SpacemiT K3 CoM260 IFX", "K3"}, {"SpacemiT K3 Pico-ITX", "K3"}, {"SpacemiT K3 Deb1", "K3"},
		{"SpacemiT K1-X MUSE-Pi", ""}, {"SpacemiT K3 unknown", ""}, {"K3-CoM260", ""}, {"", ""},
	} {
		t.Run(row.model, func(t *testing.T) {
			plan := Plan{Project: "Debian"}
			env, err := index.Environment("Debian_OS_DESKTOP_VISUAL_0001", "DeckLab GUI-01 · sample", "Debian", true)
			if err != nil {
				t.Fatal(err)
			}
			err = plan.BindProjectBoard(item, row.model, &env)
			if row.chip == "" {
				if err == nil {
					t.Fatal("unsupported board")
				}
				return
			}
			if err != nil || env.Chip != row.chip || !env.Debian || !env.GNOME || VisualNeedsBinding(row.chip, item) {
				t.Fatal(err, env)
			}
			for _, raw := range []string{"debian\ngnome\n" + row.model + "\nabsent", "debian\ngnome\nSpacemiT K3 unknown\nabsent", "bianbu\ngnome\n" + row.model + "\nabsent", "debian\nother\n" + row.model + "\nabsent"} {
				_, err := env.Check(raw)
				if (err == nil) != (raw == "debian\ngnome\n"+row.model+"\nabsent") {
					t.Errorf("environment %s: %v", raw, err)
				}
			}
			data, _ := json.Marshal(item)
			var refreshed object
			if json.Unmarshal(data, &refreshed) != nil || plan.CheckProject(refreshed) != nil {
				t.Fatal("failed admission after refresh")
			}
			refreshed["projects"].([]any)[0].(object)["board_models"] = []any{}
			if plan.CheckProject(refreshed) == nil {
				t.Fatal("stale model")
			}
			for _, chip := range []string{"K1", "K3"} {
				check := index.Checks[3]
				ref := check.Reference(chip)
				selected, err := check.Project(chip, releaseItem(ref, "Debian"))
				if err != nil || selected != "Debian" {
					t.Fatal("dedicated script", err)
				}
				e, err := index.Environment(ref.Code, "", selected, false)
				if err != nil || e.Chip != chip {
					t.Fatal("reboot chip", err)
				}
				if (plan.BindProjectBoard(item, row.model, &e) == nil) != (chip == row.chip) {
					t.Error("reboot medium", chip)
				}
			}
		})
	}
	if !DebianDefinition("Debian_OS_DEBIAN_FCITX_0001", "") || DebianDefinition("OTHER_OS_DEBIAN_0001", "") {
		t.Fatal("prefix")
	}
	generic := index.Checks[0]
	generic.ID = "SYS-99"
	if _, err := generic.Project("K3", releaseItem(generic.Both, "Debian")); err == nil {
		t.Error("general check rebound")
	}
	for _, bad := range []object{
		{"project": "Debian", "projects_explicit": false, "projects": projects},
		{"project": "Debian", "projects_explicit": true, "projects": []any{object{"code": "Debian"}}},
		{"project": "Debian", "projects_explicit": true, "projects": append(projects, object{"code": "K1"})},
	} {
		if CheckProjectBoard(bad, "SpacemiT K3 CoM260 IFX") == nil {
			t.Error("accepted ambiguous project", bad)
		}
	}
}

func TestDebianVisualGroupsDoNotEnableCrossProjectSharing(t *testing.T) {
	idx := &ReleaseIndex{debianGroups: map[string]bool{"setup": true, "login": true, "desktop": true}}
	for _, suite := range []string{"setup", "login", "desktop"} {
		if !idx.SupportsK1Visual(suite) || idx.HasK1Setup() || idx.HasK1Group(suite) || (*ReleaseIndex)(nil).SupportsK1Visual(suite) {
			t.Fatal("confused dedicated groups and cross-project exceptions", suite)
		}
	}
	if idx.SupportsK1Visual("pinyin") || idx.SupportsK1Visual("unknown") {
		t.Fatal("unverified group")
	}
	env := CaseEnvironment{Debian: true, GNOME: true}
	if env.BindDebianModel("unknown") == nil || env.BindDebianModel("SpacemiT K3 CoM260 IFX") != nil {
		t.Fatal("model eligibility")
	}
	if _, err := env.Check("debian\ngnome\nSpacemiT K3 Pico-ITX\nabsent"); err == nil {
		t.Fatal("accepted different model of same chip")
	}
}

func TestBoardModelsWithSharedChips(t *testing.T) {
	p := personalFixture(t, func(name string, args object) any {
		switch name {
		case "listBoardModels":
			return []object{{"name": "K3-CoM260", "chip": "SPACEMIT-K3"}, {"name": "K1-MUSE-Pi-Pro", "chip": "SPACEMIT-K1"}}
		case "listProjects":
			return []object{{"name": "Debian", "code": "Debian"}, {"name": "K3", "code": "K3"}}
		}
		t.Error("unexpected tool", name)
		return nil
	})
	item := object{}
	if err := p.personalPlanLabels(t.Context(), object{"caseLabels": object{"project": "通用"}}, item); err != nil || item["projects_explicit"] != false {
		t.Fatal(item, err)
	}
	for model, want := range map[string]string{"K3-CoM260": "K3", "K1-MUSE-Pi-Pro": "", "unknown": ""} {
		if got := p.DefaultProject(t.Context(), &Mapping{model: model}, item); got != want {
			t.Error(model, got, want)
		}
	}
}

func TestDebianBatchRefresh(t *testing.T) {
	item := object{"project": "Debian", "projects_explicit": true, "projects": []object{{"code": "Debian", "board_models": []string{"K3-CoM260", "K3-Pico-ITX"}}}}
	members := []Plan{{CaseID: 1, CaseCode: "Debian_EX_0001"}, {CaseID: 2, CaseCode: "Debian_EX_0002"}}
	const model = "SpacemiT K3 CoM260 IFX"
	env := CaseEnvironment{Debian: true}
	for i := range members {
		s := &members[i]
		s.Code, s.Project, s.Rounds, s.ScriptSHA256 = "sample:1", "Debian", 1, strings.Repeat("a", 64)
		if s.MatchesProjectBoard(model) || s.BindProjectBoard(item, model, &env) != nil {
			t.Fatal("binding")
		}
	}
	b, err := NewBatch(members)
	if err != nil || !b.MatchesProjectBoard(model) || b.MatchesProjectBoard("SpacemiT K3 Pico-ITX") || env.projectModel != "K3-CoM260" {
		t.Fatal("binding not preserved", err)
	}
	item["projects"].([]object)[0]["board_models"] = []string{"K3-Pico-ITX"}
	for _, s := range b.Batch.Members {
		if s.CheckProject(item) == nil {
			t.Fatal("removed board model allowed")
		}
	}
	members[1].boardModel = "SpacemiT K3 Pico-ITX"
	if _, err := NewBatch(members); err == nil {
		t.Fatal("mixed boards")
	}
}

func TestDedicatedCaseRejectsPreviousOwner(t *testing.T) {
	const model = "SpacemiT K3 CoM260 IFX"
	for _, code := range []string{debianPinyin.Code, "DEBIAN_OS_DESKTOP_VISUAL_EXAMPLE", "DEBIAN_OS_DEBIAN_DPKG_EXAMPLE", "DEBIAN_OS_DEBIAN_BOOT_EXAMPLE"} {
		for _, owner := range []string{"Debian", "K3", ""} {
			item := object{"code": code, "prerequisite": "DeckLab GUI-01 · sample", "project": owner, "projects_explicit": true,
				"projects": []object{{"code": owner, "board_models": []string{"K3-CoM260"}}}}
			plan := Plan{Project: owner}
			if (CheckProjectBoard(item, model) == nil) != (owner == "Debian") || (plan.CheckProject(item) == nil) != (owner == "Debian") {
				t.Fatalf("wrong ownership check %s %q", code, owner)
			}
		}
	}
}
