package stationcases

import (
	"fmt"
	"strings"
	"testing"
)

func TestPersonalPlanProjectOptions(t *testing.T) {
	p := personalFixture(t, func(name string, args object) any {
		switch name {
		case "listProjects":
			return []object{
				{"code": "FIRST", "name": "Display", "remark": "private"},
				{"code": "SECOND", "name": "Storage"},
				{"code": "THIRD", "name": "Storage"},
			}
		case "listBoardModels":
			return []object{
				{"name": "display-board", "model": "Demo model", "projectCode": "SECOND", "projectName": "Storage"},
				{"model": "Unclear", "projectCode": "FIRST", "projectName": "Display"},
				{"model": "Unclear", "projectCode": "SECOND", "projectName": "Storage"},
			}
		}
		t.Error("unexpected call", name)
		return nil
	})
	for _, tc := range []struct {
		name        string
		projects    []any
		count       int
		model, want string
	}{
		{"one applicable project", []any{"Display"}, 1, "", "FIRST"},
		{"archived only", []any{"Disabled"}, 0, "", ""},
		{"duplicate names", []any{"Storage"}, 2, "", ""},
		{"exact model", []any{"Storage"}, 2, "Demo model", "SECOND"},
		{"no project restriction", []any{}, 3, "Demo model", "SECOND"},
		{"display labels are not device models", []any{}, 3, "display-board", ""},
		{"no substring matching", []any{}, 3, "Demo", ""},
		{"ambiguous device model", []any{}, 3, "Unclear", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			item := object{}
			data := object{"caseLabels": object{"projects": tc.projects}}
			if err := p.personalPlanLabels(t.Context(), data, item); err != nil {
				t.Fatal(err)
			}
			if len(item["projects"].([]object)) != tc.count || strings.Contains(fmt.Sprint(item), "private") {
				t.Fatal("wrong public project choices", item)
			}
			code := p.DefaultProject(t.Context(), &Mapping{model: tc.model}, item)
			if code != tc.want {
				t.Fatal("incorrect inferred project", code)
			}
			if ((Plan{Project: code}).CheckProject(item) == nil) != (code != "") || (Plan{Project: "UNKNOWN"}).CheckProject(item) == nil {
				t.Fatal("accepted an unavailable project or missed a valid one")
			}
		})
	}
	for _, invalid := range []any{nil, "Display", []any{""}, []any{false}} {
		if err := p.personalPlanLabels(t.Context(), object{"caseLabels": object{"projects": invalid}}, object{}); err == nil {
			t.Fatal("treated malformed project data as unrestricted")
		}
	}
}

func TestPersonalPlanProjectConfirmation(t *testing.T) {
	// A project can be edited after we read the case, and a plan can
	// change before start or recovery. The task stays bound to its code.
	digest := str(scriptFixture("test")["contentSha"])
	p := personalFixture(t, func(name string, args object) any {
		switch name {
		case "getTaskOverview":
			row := exampleOverview(0)
			row["config"].(object)["projectCode"] = "FIRST"
			return row
		case "getCase":
			return object{
				"caseInfo":   object{"caseId": 18, "caseCode": "TC-1", "caseName": "Script", "executionMode": "script", "reviewStatus": 2, "isAutomated": true, "isAutomationCompleted": true},
				"caseLabels": object{"projects": []string{"Second"}},
			}
		case "getCaseScript":
			return scriptFixture("test")
		case "listProjects":
			return []object{{"code": "FIRST", "name": "First"}, {"code": "SECOND", "name": "Second"}}
		}
		t.Error("unexpected write", name)
		return nil
	})
	plan := Plan{ID: 91, Name: "DeckLab-sample", Code: personalCode, CaseID: 18, CaseCode: "TC-1", Rounds: 2, Project: "FIRST", ScriptSHA256: digest}
	if _, _, e := p.Verify(t.Context(), plan, false); e == nil || !strings.Contains(e.Error(), "项目") {
		t.Fatalf("lost updated applicability check: %v", e)
	}
	for _, project := range []any{nil, "SECOND", ""} {
		overview := exampleOverview(2)
		overview["config"].(object)["projectCode"] = project
		if _, err := plan.checkOverview(overview); err == nil {
			t.Fatal("accepted a plan for a changed or missing project", project)
		}
	}
	if err := (Plan{}).CheckProject(object{}); err != nil {
		t.Fatal("legacy case", err)
	}
}
