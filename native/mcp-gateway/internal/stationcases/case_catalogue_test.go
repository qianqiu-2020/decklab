package stationcases

import (
	"encoding/json"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

func catalogueTools(cursor string) object {
	if cursor == "" {
		return object{"tools": []object{}, "nextCursor": "second"}
	}
	return object{"tools": []object{{"name": "listCases", "inputSchema": object{"type": "object", "required": []string{"project"}, "properties": object{"project": object{"type": "string"}}}}}}
}

func TestCatalogueProjects(t *testing.T) {
	for _, test := range []struct {
		scope, model, selected, want string
	}{
		{"workstation", "", "", "K1"},
		{"unknown board", "example", "", "K1"},
		{"board K1", "SpacemiT K1-X MUSE-Pi-Pro", "", "K1"},
		{"board K3", "SpacemiT K3 CoM260 IFX", "", "K3"},
		{"explicit", "SpacemiT K1-X MUSE-Pi-Pro", "K3", "K3"},
		{"arbitrary code", "", "demo_1-3", "demo_1-3"},
	} {
		t.Run(test.scope, func(t *testing.T) {
			var pages, projects atomic.Int32
			p := personalFixtureCatalog(t, func(name string, args object) any {
				switch name {
				case "listProjects":
					projects.Add(1)
					return []object{{"code": "K3", "name": "Third", "remark": "private note"}, {"code": "A", "name": "First", "isEnabled": false}, {"code": "K1", "name": "First"}, {"code": "demo_1-3", "name": "Example"}}
				case "listCases":
					pages.Add(1)
					if args["project"] != test.want || args["caseName"] != "Example" || number(args["pageNo"]) != 2 || number(args["pageSize"]) != 20 || len(args) != 4 {
						t.Errorf("wrong parameters %v", args)
					}
					return object{"pageNo": 2, "total": 21, "list": []object{{"caseId": 21, "caseCode": "case_0001", "caseName": "Example", "remark": "private note"}}}
				default:
					t.Error("unexpected operation", name)
					return nil
				}
			}, catalogueTools)
			q := url.Values{"page": {"2"}, "name": {" Example "}}
			if test.selected != "" {
				q.Set("project", test.selected)
			}
			got, err := p.BrowseForBoard(t.Context(), q, test.model)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := json.Marshal(got)
			if got["project"] != test.want || len(got["projects"].([]object)) != 3 || strings.Contains(string(body), "private note") || got["cases"].([]object)[0]["code"] != "case_0001" || projects.Load() != 1 || pages.Load() != 1 {
				t.Fatalf("wrong scoped response %s", body)
			}
		})
	}
}

func TestCatalogueNoSilentFallback(t *testing.T) {
	for _, test := range []struct {
		label     string
		query     string
		projects  any
		wantCalls int32
	}{
		{"invalid", "project=bad%20id", nil, 0},
		{"blank", "project=", nil, 0},
		{"repeated", "project=K1&project=K3", nil, 0},
		{"other view", "view=detail&id=12&project=K1", nil, 0},
		{"view confusion", "view=cases&view=plans&project=K1", nil, 0},
		{"none enabled", "", []object{{"code": "K3", "name": "Three", "enabled": false}}, 1},
		{"removed", "project=K1", []object{{"code": "K3", "name": "K1"}}, 1},
		{"duplicate", "project=K3", []object{{"code": "K3", "name": "Three"}, {"code": "K3", "name": "Copy"}}, 1},
		{"permission", "", "denied", 1},
		{"invalid result", "", "hidden", 1},
		{"lost response", "", "drop", 1},
		{"list denied", "", []object{{"code": "K3", "name": "Three"}}, 2},
	} {
		t.Run(test.label, func(t *testing.T) {
			var calls atomic.Int32
			p := personalFixtureCatalog(t, func(name string, args object) any {
				calls.Add(1)
				if name == "listProjects" {
					return test.projects
				}
				if name != "listCases" || args["project"] != "K3" {
					t.Error("unexpected call", name, args)
				}
				return "hidden"
			}, catalogueTools)
			q, err := url.ParseQuery(test.query)
			if err != nil {
				t.Fatal(err)
			}
			if data, err := p.Browse(t.Context(), q); err == nil || data != nil || strings.Contains(err.Error(), "hidden") || strings.Contains(err.Error(), "按编号") || calls.Load() != test.wantCalls {
				t.Fatalf("got %v err=%v calls=%d", data, err, calls.Load())
			}
		})
	}
}

func TestCatalogueLegacy(t *testing.T) {
	var calls atomic.Int32
	p := personalFixtureCatalog(t, func(name string, args object) any {
		calls.Add(1)
		if name != "listCases" || len(args) != 3 || args["project"] != nil {
			t.Error("unexpected legacy operation", name, args)
		}
		return object{"pageNo": 1, "total": 0, "list": []object{}}
	}, func(string) object {
		return object{"tools": []object{{"name": "listCases", "inputSchema": object{"type": "object", "properties": object{"projectLabelList": object{"type": "array"}}}}}}
	})
	if got, err := p.BrowseForBoard(t.Context(), nil, "SpacemiT K3"); err != nil || got["project"] != nil || got["projects"] != nil {
		t.Fatal(got, err)
	}
	if _, err := p.Browse(t.Context(), url.Values{"project": {"K1"}}); err == nil || calls.Load() != 1 {
		t.Fatalf("silently widened project scope or retried (%d)", calls.Load())
	}
}

func TestCatalogueMissingDiscovery(t *testing.T) {
	p := personalFixtureCatalog(t, func(name string, args object) any {
		if name != "listCases" || len(args) != 3 {
			t.Error("unexpected legacy operation", name, args)
		}
		return object{"pageNo": 1, "total": 0, "list": []object{}}
	}, func(string) object { return nil })
	if got, err := p.Browse(t.Context(), nil); err != nil || got["project"] != nil {
		t.Fatal(got, err)
	}
}

func TestCatalogueMultibyteCode(t *testing.T) {
	// 100 UTF-16 code units, more than 256 bytes in UTF-8.
	code := strings.Repeat("测", 98) + "𠀀"
	const query = "中文 测试 + &"
	row := object{"caseId": 18, "caseCode": code, "caseName": query}
	p := personalFixtureCatalog(t, func(name string, args object) any {
		switch name {
		case "listProjects":
			return []object{{"code": "K3", "name": "测试项目"}}
		case "listCases":
			if args["caseName"] != query || args["project"] != "K3" {
				t.Error("wrong search arguments", args)
			}
			return object{"pageNo": 1, "total": 1, "list": []object{row}}
		case "getCase":
			if args["caseCode"] != code {
				t.Error("wrong case code", args)
			}
			return object{"caseInfo": row}
		default:
			t.Error("unexpected operation", name)
			return nil
		}
	}, catalogueTools)
	data, err := p.Browse(t.Context(), url.Values{"name": {query}})
	if err != nil || data["cases"].([]object)[0]["code"] != code {
		t.Fatal(data, err)
	}
	for _, ref := range []string{"", code} {
		item, err := p.DetailWithCode(t.Context(), 18, ref)
		if err != nil || item["code"] != code || item["name"] != query {
			t.Fatal(item, err)
		}
	}
	page := object{"pageNo": json.Number("1"), "total": json.Number("1"), "list": []any{
		object{"caseId": json.Number("19"), "caseName": query, "caseCode": code + "X"},
	}}
	if _, err := p.casePage(page, 1); err == nil {
		t.Fatal("accepted a code over both limits")
	}
}
