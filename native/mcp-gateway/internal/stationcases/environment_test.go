package stationcases

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func environmentFixture() (ReleaseIndex, []object) {
	ref := func(id, target string) *ReleaseReference {
		return &ReleaseReference{ID: id, Code: "DEMO_" + id, SHA: strings.Repeat("e", 64), Target: target}
	}
	index := ReleaseIndex{ID: "debian-release", Version: 1, Checks: []ReleaseCheck{
		{ID: "SYS-08", Title: "CPU", Mode: "titanx", Both: ref("1", "board")},
		{ID: "SYS-09", Title: "Memory", Mode: "titanx", Both: ref("2", "board")},
		{ID: "SYS-11", Title: "Startup", Mode: "titanx", Both: ref("3", "board")},
		{ID: "RBT-01", Title: "Reboot", Mode: "reboot", K1: ref("4", "pc"), K3: ref("5", "pc")},
		{ID: "PWR-02", Title: "Suspend", Mode: "reboot", Both: ref("6", "pc")},
		{ID: "GUI-01", Title: "Open editor", Mode: "desktop", InputProof: "open-window"},
	}}
	gui := []object{{"id": "GUI-01", "title": "Open editor", "session": "desktop", "desktop": "interact"}}
	return index, gui
}

func TestReleaseIndexAndBoardEvidence(t *testing.T) {
	index, gui := environmentFixture()
	dir := t.TempDir()
	load := func(body object) (*ReleaseIndex, error) {
		b, err := json.Marshal(body)
		if err != nil || os.WriteFile(filepath.Join(dir, "visual-cases.json"), b, 0600) != nil {
			t.Fatal("write fixture")
		}
		return InstalledReleaseIndex(dir, "")
	}
	if idx, err := load(object{"gui_checks": gui}); idx != nil || err != nil {
		t.Fatal("legacy catalogue unsupported")
	}
	doc := object{"release_plan": index, "gui_checks": gui}
	idx, err := load(doc)
	if err != nil || idx == nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		code, project, system, desktop, model, dependency string
		visual, ok                                        bool
	}{
		{"DEMO_4", "K1", "debian", "other", "spacemit k1-x MUSE-Pi-Pro board", "absent", false, true},
		{"DEMO_4", "Debian-K1", "debian", "gnome", "SpacemiT K3 CoM260 IFX", "absent", false, false},
		{"DEMO_4", "Debian-K3", "debian", "gnome", "SpacemiT K3 Pico-ITX", "present", false, false},
		{"DEMO_5", "Debian-K3", "debian", "other", "SpacemiT K3 CoM260 IFX", "absent", false, true},
		{"DEMO_6", "K3", "bianbu", "gnome", "SpacemiT K3 Pico-ITX", "present", false, false},
		{"DEMO_6", "Debian-K3", "debian", "other", "SpacemiT K3 Pico-ITX", "absent", false, true},
		{"DEMO_2", "K1", "debian", "other", "model", "absent", false, false},
		{"DEMO_2", "K3", "debian", "other", "model", "present", false, true},
		{"DEMO_2", "K3", "bianbu", "other", "model", "absent", false, true},
		{"OS_DEBIAN_TEST", "K3", "debian", "gnome", "SpacemiT K3 Pico-ITX", "present", true, true},
		{"OS_DEBIAN_TEST", "K3", "debian", "other", "SpacemiT K3 Pico-ITX", "present", true, false},
		{"DEMO_UNRELATED_PREFIX", "K1", "bianbu", "gnome", "spacemit k1-x", "absent", true, false},
		{"DEMO_UNRELATED_PREFIX", "Debian-K1", "debian", "gnome", "spacemit k1-x", "absent", true, true},
		{"OS_DESKTOP_VISUAL_TEST", "K1", "bianbu", "gnome", "spacemit k1-x", "absent", true, false},
		{"OS_DEBIAN_TEST", "K1", "debian", "gnome", "Unknown K1", "absent", true, false},
	} {
		req, e := idx.Environment(tc.code, "DeckLab GUI-01 · demo", tc.project, tc.visual)
		if e == nil {
			if !req.Required() {
				t.Errorf("unprotected %v", tc)
				continue
			}
			data, err := req.Check(fmt.Sprintf("%s\r\n%s\r\n%s\r\n%s\r\n", tc.system, tc.desktop, tc.model, tc.dependency))
			e = err
			if data != nil && strings.Contains(fmt.Sprint(data), tc.model) {
				t.Error("kept raw model")
			}
		}
		if (e == nil) != tc.ok {
			t.Errorf("%v err %v", tc, e)
		}
	}
	if req, e := idx.Environment("DEMO_1", "", "K1", false); e != nil || req.Required() {
		t.Fatal("shared CPU case constrained")
	}
	if _, e := (CaseEnvironment{Debian: true}).Check("debian\n"); e == nil {
		t.Fatal("partial evidence")
	}
	// Source and installed profiles must agree. No arbitrary commands or
	// unknown actions can be imported via the optional reference index.
	for _, corrupt := range []func(){
		func() { index.Checks[0].Both.Code = index.Checks[1].Both.Code },
		func() { index.Checks[3].K1 = nil },
		func() { index.Checks[5].InputProof = "unreviewed" },
		func() { index.Checks[5].ID, gui[0]["id"] = "GUI-14", "GUI-14" },
		func() { index.Checks[5].Title = "https://example.test" },
		func() { index.Checks[2].Both.Code = "has spaces" },
		func() { doc["gui_checks"] = append(gui, object{"id": "GUI-02"}) },
		func() { doc["gui_checks"] = append(gui, gui[0]) },
		func() { gui[0]["camera_test_card"] = true },
		func() { gui[0]["title"] = "changed" },
	} {
		old, _ := json.Marshal(doc)
		corrupt()
		if _, e := load(doc); e == nil {
			t.Error("invalid index accepted")
		}
		var prior struct {
			Index ReleaseIndex `json:"release_plan"`
			GUI   []object     `json:"gui_checks"`
		}
		if json.Unmarshal(old, &prior) != nil {
			t.Fatal("decode")
		}
		index, gui = prior.Index, prior.GUI
		doc["release_plan"], doc["gui_checks"] = index, gui
	}
}

func TestDebianVisualDetailRejectsInheritedProject(t *testing.T) {
	p := personalFixture(t, func(name string, _ object) any {
		switch name {
		case "listProjects":
			return []object{{"code": "K1", "name": "K1"}}
		case "getCase":
			return object{"caseInfo": object{
				"caseId": 18, "caseCode": "CUSTOM_0001", "caseName": "demo", "reviewStatus": 2,
				"executionMode": "ai_visual", "testPreCondition": "DeckLab GUI-01 · demo",
				"steps": []object{{"stepInfo": "Open", "expectedResult": "Ready"}},
			}, "caseLabels": object{"projects": []string{}}}
		}
		t.Error("unexpected operation", name)
		return nil
	})
	p.LocalReleaseIndex = func() (*ReleaseIndex, error) {
		return &ReleaseIndex{Checks: []ReleaseCheck{{ID: "GUI-01", Mode: "desktop"}}}, nil
	}
	item, err := p.personalDetail(t.Context(), 18, "CUSTOM_0001")
	if err != nil || item["runnable"] != false || item["projects_explicit"] != false ||
		item["required_system"] != "debian" || item["required_desktop"] != "gnome" || len(str(item["visual_sha256"])) != 64 {
		t.Fatalf("unapproved project must preserve the definition and block execution: %v %v", item, err)
	}
}

func TestDebianScopeNeverUsesUnrestrictedProjects(t *testing.T) {
	p := personalFixture(t, func(name string, args object) any {
		switch name {
		case "listProjects":
			return []object{{"code": "K1", "name": "K1"}, {"code": "Debian-K1", "name": "Debian-K1"}, {"code": "Debian-K3", "name": "Debian-K3"}}
		case "listBoardModels":
			return []object{{"model": "demo", "projectCode": "K1", "projectName": "K1"}}
		case "listCaseLabelDictionary":
			return definitionDictionary()
		}
		t.Error("unexpected write", name)
		return nil
	})
	for _, labels := range [][]any{{}, {"Debian-K1", "Debian-K3"}} {
		row := object{"code": "OS_DEBIAN_DEMO"}
		if err := p.personalPlanLabels(t.Context(), object{"caseLabels": object{"projects": labels}}, row); err != nil {
			t.Fatal(err)
		}
		explicit := len(labels) > 0
		if row["projects_explicit"] != explicit || (row["required_system"] == "debian") != explicit {
			t.Fatal(row)
		}
		if (p.DefaultProject(t.Context(), &Mapping{model: "demo"}, row) == "Debian-K1") != explicit {
			t.Fatal("ambiguous default", row)
		}
		if ((Plan{Project: "Debian-K1"}).CheckProject(row) == nil) != explicit {
			t.Fatal(row)
		}
	}
	alias := object{"code": "CUSTOM_01", "projects": []object{{"code": "K1"}}, "required_system": "debian", "projects_explicit": false}
	if err := (Plan{Project: "K1"}).CheckProject(alias); err == nil {
		t.Fatal("an inherited project was accepted for a Debian profile under a different code")
	}
	alias["projects_explicit"] = true
	if err := (Plan{Project: "K1"}).CheckProject(alias); err != nil {
		t.Fatal("explicit legacy binding lost during migration", err)
	}
	for _, prefix := range []string{"os_debian_demo", "os_desktop_visual"} {
		form := definitionForm()
		form["code_prefix"] = prefix
		form["prerequisite"] = "DeckLab GUI-01 · demo"
		form["projects"] = []any{"K1"}
		_, e := p.authorDefinition(t.Context(), "create", form)
		assertDefinitionFailure(t, e, 409)
		if p.checkDefinitionScope(prefix, str(form["prerequisite"]), []string{"Debian-K1", "Debian-K3"}, true) != nil {
			t.Error("dedicated scope rejected")
		}
	}
	p.LocalReleaseIndex = func() (*ReleaseIndex, error) {
		return &ReleaseIndex{Checks: []ReleaseCheck{{ID: "GUI-01", Mode: "desktop"}}}, nil
	}
	form := definitionForm()
	form["projects"], form["execution_mode"], form["prerequisite"] = []any{"K1"}, "ai_visual", "DeckLab GUI-01 · demo"
	_, err := p.authorDefinition(t.Context(), "create", form)
	assertDefinitionFailure(t, err, 409)
	if p.checkDefinitionScope("EXAMPLE", "DeckLab GUI-02 · demo", []string{"K1"}, true) != nil {
		t.Fatal("unrelated visual profile constrained")
	}
	if p.checkDefinitionScope("EXAMPLE", "Debian", []string{"K1"}, false) != nil {
		t.Fatal("unrelated case constrained by description")
	}
}

func TestInstalledCatalogueUpgrade(t *testing.T) {
	base, root := t.TempDir(), t.TempDir()
	index, gui := environmentFixture()
	index.Checks = append(index.Checks, ReleaseCheck{ID: "GUI-02", Title: "Log in", Mode: "login"})
	legacyLogin := object{"session": "login", "id": "GUI-02", "title": "Log in"}
	currentLogin := object{"session": "login", "id": "GUI-02", "title": "Log in", "login_action": "sign-in"}
	write := func(dir, name string, value any) string {
		t.Helper()
		b, e := json.MarshalIndent(value, "", "  ")
		if e != nil || os.WriteFile(filepath.Join(dir, name), b, 0600) != nil {
			t.Fatal("write catalogue fixture")
		}
		return string(b)
	}
	const name = "visual-cases.json"
	write(root, "legacy-components.json", object{"login_actions": object{"GUI-02": "sign-in"}})
	write(root, name, object{"gui_checks": append(gui, currentLogin), "release_plan": index})
	previous := object{"gui_checks": append(gui, legacyLogin)}
	before := write(base, name, previous)
	got, err := InstalledReleaseIndex(base, root)
	if err != nil || got == nil || len(got.Checks) != len(index.Checks) {
		t.Fatal("unmodified suite did not pick up installed index", err)
	}
	if b, err := os.ReadFile(filepath.Join(base, name)); err != nil || string(b) != before {
		t.Fatal("rewrote the local catalogue")
	}
	for _, custom := range []object{
		{"gui_checks": append(gui, object{"session": "login", "id": "GUI-02", "title": "Log in", "login_action": "reject-password"})},
		{"gui_checks": []object{legacyLogin, gui[0]}},
		{"gui_checks": gui},
		{"gui_checks": append(gui, legacyLogin), "media_test_user": "example"},
		{"gui_checks": append(gui, legacyLogin), "additional": "local"},
	} {
		write(base, name, custom)
		if got, err := InstalledReleaseIndex(base, root); got != nil || err != nil {
			t.Fatal("custom catalogue acquired release bindings", err)
		}
	}
	write(base, name, previous)
	write(root, "legacy-components.json", object{"login_actions": object{"GUI-02": "reject-password"}})
	if got, err := InstalledReleaseIndex(base, root); got != nil || err != nil {
		t.Fatal("legacy action mismatch ignored", err)
	}
	previous["gui_checks"] = append(gui, currentLogin)
	previous["release_plan"] = nil
	write(base, name, previous)
	if _, err := InstalledReleaseIndex(base, root); err == nil {
		t.Fatal("explicit malformed index replaced")
	}
	index.Checks[0].Title = "Local CPU"
	previous["release_plan"] = index
	write(base, name, previous)
	if got, err := InstalledReleaseIndex(base, root); err != nil || got == nil || got.Checks[0].Title != "Local CPU" {
		t.Fatal("explicit index replaced", err)
	}
}
