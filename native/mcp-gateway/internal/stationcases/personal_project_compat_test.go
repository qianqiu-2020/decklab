package stationcases

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestAuthoringPublishedProjectAndDraftAreIndependent(t *testing.T) {
	for _, tc := range []struct {
		labels object
		want   []string
		reject bool
	}{
		{object{"project": "K3"}, []string{"Chip Three"}, false},
		{object{"project": "Chip Three", "projects": []string{"Chip Three"}}, []string{"Chip Three"}, false},
		{object{}, nil, false},
		{object{"project": "K3", "projects": []string{"K1"}}, nil, true},
		{object{"project": "Unavailable"}, nil, true},
	} {
		p := personalFixture(t, func(name string, _ object) any {
			switch name {
			case "getCase":
				raw := definitionDetail(2, true)
				raw["caseLabels"] = tc.labels
				raw["pendingDraftLabels"] = object{"project": "K1"}
				return raw
			case "listProjects":
				return []object{{"name": "K1", "code": "K1"}, {"name": "Chip Three", "code": "K3"}}
			}
			t.Errorf("unexpected tool %s", name)
			return nil
		})
		detail, err := p.authorDefinition(t.Context(), "case", object{"case_code": definitionCode})
		if (err != nil) != tc.reject {
			t.Fatal(tc, err)
		}
		if err == nil && (!slices.Equal(detail["case"].(object)["projects"].([]string), tc.want) ||
			!slices.Equal(detail["draft"].(object)["projects"].([]string), []string{"K1"})) {
			t.Error("wrong project in editor", detail)
		}
	}
}

// Exercise the personal MCP decoder with the complete getCase envelope.
// Only published caseLabels can contribute an explicit binding.
func TestPersonalPublishedProjectFormats(t *testing.T) {
	for _, tc := range []struct {
		name             string
		labels           any
		want             string
		explicit, reject bool
	}{
		{"published name", object{"project": "Chip Three"}, "K3", true, false},
		{"published code", object{"project": "K3"}, "K3", true, false},
		{"same name and code", object{"project": "K1"}, "K1", true, false},
		{"old names", object{"projects": []string{"Chip Three", "K1"}}, "K1,K3", true, false},
		{"old field is a name", object{"projects": []string{"K3"}}, "", false, false},
		{"old unrestricted", object{"projects": []string{}}, "K1,K3,P,Q", false, false},
		{"both agree", object{"project": "K3", "projects": []string{"Chip Three"}}, "K3", true, false},
		{"different projects", object{"project": "K3", "projects": []string{"K1"}}, "", false, true},
		{"one versus both", object{"project": "K3", "projects": []string{"Chip Three", "K1"}}, "", false, true},
		{"unrestricted versus one", object{"project": "K3", "projects": []string{}}, "", false, true},
		{"alias collision", object{"project": "P"}, "", false, true},
		{"disabled", object{"project": "Disabled"}, "", false, false},
		{"not enabled", object{"project": "Inactive"}, "", false, false},
		{"partial old list", object{"projects": []string{"Chip Three", "Inactive"}}, "K3", false, false},
		{"repeated", object{"projects": []string{"K1", "K1"}}, "K1", false, false},
		{"unknown", object{"project": "k3"}, "", false, false},
		{"empty", object{"project": " "}, "", false, true},
		{"array on new key", object{"project": []string{"K3"}}, "", false, true},
		{"null project", object{"project": nil}, "", false, true},
		{"draft only", nil, "", false, false},
		{"absent", object{}, "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := personalFixture(t, func(name string, args object) any {
				switch name {
				case "listProjects":
					return []object{
						{"name": "K1", "code": "K1", "enabled": true},
						{"name": "Chip Three", "code": "K3", "remark": "private", "isEnabled": true},
						{"name": "Disabled", "code": "OFF", "enabled": false},
						{"name": "Inactive", "code": "OFF2", "isEnabled": false},
						{"name": "A", "code": "P"}, {"name": "P", "code": "Q"},
					}
				case "getCase":
					return object{"caseInfo": object{"caseId": 18, "caseCode": "TC-1", "caseName": "Script", "executionMode": "script", "reviewStatus": 2, "isAutomated": true, "isAutomationCompleted": true, "project": "K1"},
						"pendingDraft": object{"caseLabels": object{"project": "K1", "projects": []string{"K1"}}}, "caseLabels": tc.labels}
				case "getCaseScript":
					return scriptFixture("test")
				}
				t.Errorf("unexpected operation %s", name)
				return nil
			})
			item, err := p.DetailWithCode(t.Context(), 18, "TC-1")
			if (err != nil) != tc.reject {
				t.Fatalf("unexpected result %v %v", item, err)
			}
			if err != nil {
				return
			}
			var codes []string
			projects, _ := item["projects"].([]object)
			for _, v := range projects {
				codes = append(codes, str(v["code"]))
			}
			if item["projects_explicit"] != tc.explicit || strings.Join(codes, ",") != tc.want || strings.Contains(fmt.Sprint(item), "private") {
				t.Fatalf("bad mapping %v", item)
			}
			if len(codes) == 1 && tc.explicit && item["project"] != codes[0] {
				t.Fatalf("missing default project %v", item)
			}
			if !tc.explicit && tc.name != "old unrestricted" && tc.name != "absent" && tc.name != "draft only" && item["runnable"] != false {
				t.Fatalf("a partially resolved case could run %v", item)
			}
		})
	}
}
