package stationcases

import (
	"fmt"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

func TestPCEffectiveCatalogue(t *testing.T) {
	for _, tc := range []struct {
		name              string
		review, effective any
		run, reject       bool
	}{
		{"historical", 0, true, true, false},
		{"historical review in progress", 1, true, true, false},
		{"review passed", 2, true, true, false},
		{"previous version with rejected draft", 3, true, true, false},
		{"unpublished", 0, false, false, false},
		{"unpublished draft", 1, false, false, false},
		{"false overrides passed review", 2, false, false, false},
		{"absent", 0, nil, false, false},
		{"legacy review", 2, nil, true, false},
		{"missing status", nil, true, false, false},
		{"unknown status", 4, true, false, false},
		{"wrong status type", "0", true, false, false},
		{"string flag", 0, "true", false, true},
		{"numeric flag", 2, 1, false, true},
		{"null flag", 2, nil, false, true},
		{"similar code only", 2, true, false, true},
		{"wrong ID", 0, true, false, true},
		{"renamed", 0, true, false, true},
		{"duplicate", 2, true, false, true},
		{"changed mode", 0, true, false, true},
		{"changed automation", 0, true, false, true},
		{"wrong page", 2, true, false, true},
		{"total changed", 2, true, false, true},
		{"catalogue error", 2, true, false, true},
		{"missing project", 0, true, false, false},
		{"disabled project", 0, true, false, false},
		{"not automated", 0, true, false, false},
		{"damaged digest", 0, true, false, false},
		{"old board rejection", 3, true, false, false},
		{"visual still needs review", 0, true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			digest := scriptFixture(pcContent)["contentSha"]
			p := personalFixture(t, func(name string, args object) any {
				switch name {
				case "getCase":
					active := object{"caseId": 18, "caseName": "Main", "caseCode": "TC-1", "executionMode": "script", "reviewStatus": tc.review, "isAutomated": true, "isAutomationCompleted": tc.name != "not automated", "steps": []object{{"stepInfo": "main"}}}
					if tc.review == nil {
						delete(active, "reviewStatus")
					}
					if tc.name == "visual still needs review" {
						active["executionMode"] = "ai_visual"
					}
					data := object{"caseInfo": active, "caseLabels": object{"project": "Example"}}
					if tc.name != "historical" {
						active["hasDraft"] = true
						data["pendingDraft"] = object{"caseId": 18, "caseCode": "TC-1", "caseName": "draft only", "reviewStatus": 2, "effective": true}
						data["pendingDraftLabels"] = object{"project": "Alternate"}
					}
					if tc.name == "missing project" {
						delete(data, "caseLabels")
					}
					return data
				case "listProjects":
					return []object{{"code": "P", "name": "Example", "enabled": tc.name != "disabled project"}, {"code": "OTHER", "name": "Alternate"}}
				case "getCaseScript":
					if len(args) != 1 || args["caseCode"] != "TC-1" {
						t.Error("not the main script", args)
					}
					if tc.name == "old board rejection" {
						return scriptFixture(boardContent)
					}
					doc := scriptFixture(pcContent)
					if tc.name == "damaged digest" {
						doc["content"] = pcContent + "# changed"
					}
					return doc
				case "listCases":
					page := number(args["pageNo"])
					if len(args) != 4 || args["caseCode"] != "TC-1" || args["project"] != "P" || number(args["pageSize"]) < 1 || page < 1 || page > 2 {
						t.Error("unscoped or unexpected catalogue read", args)
					}
					if tc.name == "catalogue error" {
						return "hidden"
					}
					row := object{"caseId": 18, "caseCode": "TC-1", "caseName": "Main", "executionMode": "script", "isAutomated": true, "isAutomationCompleted": true}
					if tc.effective != nil || tc.name == "null flag" {
						row["effective"] = tc.effective
					}
					response := object{"pageNo": page, "total": 2}
					if page == 1 && tc.name != "duplicate" {
						row = object{"caseId": 19, "caseCode": "TC-10", "caseName": "Other", "effective": true}
					} else {
						switch tc.name {
						case "similar code only":
							row["caseId"], row["caseCode"] = 20, "TC-11"
						case "wrong ID":
							row["caseId"] = 20
						case "renamed":
							row["caseCode"] = "TC-2"
						case "changed mode":
							row["executionMode"] = "ai_visual"
						case "changed automation":
							row["isAutomationCompleted"] = false
						case "wrong page":
							response["pageNo"] = 1
						case "total changed":
							response["total"] = 3
						}
					}
					response["list"] = []object{row}
					return response
				}
				t.Error("unexpected MCP operation", name)
				return nil
			})
			item, err := p.DetailWithCode(t.Context(), 18, "TC-1")
			if tc.reject {
				if err == nil || item != nil {
					t.Fatal("ambiguous catalogue", item, err)
				}
				return
			}
			if err != nil || item["runnable"] != tc.run || item["reviewed"] != (tc.review == 2) || item["name"] != "Main" || strings.Contains(fmt.Sprint(item), "draft only") {
				t.Fatal("wrong availability or content", item, err)
			}
			if tc.run && (item["effective"] != tc.effective || item["project"] != "P" || item["target"] != "pc" || item["script_sha256"] != digest || fmt.Sprint(item["review_status"]) != fmt.Sprint(tc.review)) {
				t.Fatal("lost published version or review metadata", item)
			}
		})
	}
}

func TestPCCatalogueHintNeverAuthorizesExecution(t *testing.T) {
	var lookups atomic.Int32
	p := personalFixtureCatalog(t, func(name string, args object) any {
		row := object{"caseId": 18, "caseCode": "TC-1", "caseName": "Example", "isAutomated": true, "isAutomationCompleted": true, "executionMode": "script"}
		switch name {
		case "listProjects":
			return []object{{"name": "Example", "code": "P"}}
		case "getCase":
			row["reviewStatus"] = 0
			return object{"caseInfo": row, "caseLabels": object{"project": "P"}}
		case "getCaseScript":
			return scriptFixture(pcContent)
		case "listCases":
			row["effective"] = lookups.Add(1) != 2
			return object{"pageNo": 1, "total": 1, "list": []object{row}}
		}
		t.Error(name)
		return nil
	}, catalogueTools)
	list, err := p.Browse(t.Context(), url.Values{"project": {"P"}})
	if err != nil || list["cases"].([]object)[0]["effective"] != true || list["cases"].([]object)[0]["review_status"] != nil {
		t.Fatal(list, err)
	}
	for _, available := range []bool{false, true} {
		item, err := p.Detail(t.Context(), 18)
		if err != nil || item["effective"] != available || item["runnable"] != available || item["reviewed"] != false {
			t.Fatal("stale or fabricated status", item, err)
		}
	}
}
