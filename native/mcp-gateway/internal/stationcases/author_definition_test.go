package stationcases

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

func definitionDictionary() object {
	return object{
		"levels": []string{"系统级"}, "functionalDomains": []string{"基础功能"},
		"caseTypes": []string{"功能测试"}, "priorities": []string{"A"},
		"modules": object{"模块": []string{"功能"}, "其他": []string{"不同"}},
	}
}

func definitionForm() object {
	return object{
		"code_prefix": "demo_case_", "name": "检查设置", "execution_mode": "script",
		"level": "系统级", "domain": "基础功能", "module": "模块", "submodule": "功能",
		"case_type": "功能测试", "priority": "A", "prerequisite": "桌面已登录",
		"steps":    []any{object{"command": "展开菜单", "expected": "菜单已打开"}, object{"command": "关闭菜单", "expected": "菜单已关闭"}},
		"projects": []any{"演示项目"},
	}
}

const definitionCode = "DEMO_CASE_0001"

func definitionDetail(state int, draft bool) object {
	main := object{
		"caseId": 42, "caseCode": definitionCode, "caseName": "检查设置", "reviewStatus": state, "hasDraft": draft,
		"executionMode": "script", "isAutomated": true, "isAutomationCompleted": false, "scriptUrl": "private-field",
		"steps": []object{{"stepInfo": "展开菜单", "expectedResult": "菜单已打开"}}, "testPreCondition": "已登录", "ownerName": "author",
	}
	labels := object{"functionalDomain": "基础功能", "priorityLevel": "A", "systemModule1": "模块", "systemModule2": "功能", "projects": []string{"演示项目"}}
	out := object{"caseInfo": main, "caseLabels": labels}
	if draft {
		next := maps.Clone(main)
		next["caseName"] = "检查窗口"
		next["testEnvDesc"], next["remark"], next["dependsOnSpecialFirmware"] = "桌面会话", "检查弹窗", true
		next["steps"] = []object{{"stepInfo": "打开窗口", "expectedResult": "窗口可见"}}
		out["pendingDraft"], out["pendingDraftLabels"] = next, object{"functionalDomain": "显示", "priorityLevel": "B", "deviceLabels": []string{"显示器"}}
	}
	return out
}

func authorReviewers() []object {
	return []object{{"username": "Dan", "email": "first@example.test", "extra": "private-field"}, {"username": "Dan", "email": "second@example.test"}}
}

func assertDefinitionFailure(t *testing.T, err error, status int) {
	t.Helper()
	var e *Error
	if !errors.As(err, &e) || e.Status != status || strings.Contains(err.Error(), "private-field") {
		t.Fatalf("expected a safe %d error, got %v", status, err)
	}
}

func TestAuthorDefinitionOptionsAndCreation(t *testing.T) {
	for _, mode := range []string{"script", "ai_visual"} {
		t.Run(mode, func(t *testing.T) {
			var writes atomic.Int32
			p := personalFixture(t, func(name string, args object) any {
				switch name {
				case "listCaseLabelDictionary":
					return definitionDictionary()
				case "listProjects":
					return []object{{"code": "D", "name": "演示项目", "remark": "private-field"}}
				case "createCase":
					writes.Add(1)
					want := object{
						"codePrefix": "DEMO_CASE", "caseName": "检查设置", "executionMode": mode,
						"level": "系统级", "domain": "基础功能", "systemModule1": "模块", "systemModule2": "功能",
						"caseType": "功能测试", "priority": "A", "testPreCondition": "桌面已登录",
						"steps":       []any{object{"stepInfo": "展开菜单", "expectedResult": "菜单已打开"}, object{"stepInfo": "关闭菜单", "expectedResult": "菜单已关闭"}},
						"isAutomated": true, "isAutomationCompleted": mode == "ai_visual", "projects": []any{"D"},
					}
					if !reflect.DeepEqual(args, want) {
						t.Errorf("create payload mismatch %v", args)
					}
					return object{"success": true, "caseId": 42, "caseCode": definitionCode, "message": "private-field"}
				default:
					t.Error("unexpected tool", name)
					return nil
				}
			})
			opts, err := p.authorDefinition(t.Context(), "options", nil)
			if err != nil || opts["library_url"] != p.origin+"/case/caseinfo" || opts["verification_url"] != p.origin+"/case/aiscriptverify" ||
				opts["modules"].(map[string][]string)["模块"][0] != "功能" || opts["domains"].([]string)[0] != "基础功能" ||
				opts["projects"].([]object)[0]["code"] != "D" || strings.Contains(fmt.Sprint(opts), "private-field") {
				t.Fatal("incorrect authoring options", err)
			}
			form := definitionForm()
			form["execution_mode"] = mode
			created, err := p.authorDefinition(t.Context(), "create", form)
			if err != nil || number(created["case_id"]) != 42 || created["case_code"] != definitionCode ||
				strings.Contains(fmt.Sprint(created), "private-field") || writes.Load() != 1 {
				t.Fatal("incorrect creation receipt", err)
			}
		})
	}
}

func TestAuthorDefinitionValidation(t *testing.T) {
	p := personalFixture(t, func(name string, _ object) any {
		switch name {
		case "listCaseLabelDictionary":
			return definitionDictionary()
		case "listProjects":
			return []object{{"code": "D", "name": "演示项目"}}
		}
		t.Error("validation attempted a write", name)
		return nil
	})
	for _, changes := range []object{
		{"code_prefix": "中文"}, {"code_prefix": "__"}, {"name": strings.Repeat("a", 201)}, {"name": "  "},
		{"execution_mode": "other"}, {"execution_mode": "ai_visual", "prerequisite": ""}, {"prerequisite": strings.Repeat("a", 501)},
		{"steps": []any{}}, {"steps": []any{object{"command": "操作"}}}, {"steps": []any{object{"command": "操作", "expected": " "}}},
		{"steps": []any{object{"command": "操作", "expected": "ok", "extra": true}}},
		{"domain": "不存在"}, {"level": nil}, {"case_type": 5}, {"priority": "D"}, {"module": "其他"}, {"submodule": "不同"},
		{"projects": []any{"unknown"}}, {"projects": []any{"D", "演示项目"}},
	} {
		d := definitionForm()
		maps.Copy(d, changes)
		if _, err := p.authorDefinition(t.Context(), "create", d); err == nil {
			t.Error("accepted invalid fields", changes)
		}
	}
	unconfigured := &Platform{}
	_, err := unconfigured.authorDefinition(t.Context(), "create", definitionForm())
	assertDefinitionFailure(t, err, 409)
}

func TestAuthorDefinitionCreateReceipts(t *testing.T) {
	for _, tc := range []struct {
		reply  any
		status int
	}{
		{object{"success": false, "message": "private-field"}, 409},
		{object{"success": true, "caseId": 42, "caseCode": "OTHER_0001"}, 502},
		{object{"success": true, "caseId": 42, "caseCode": "DEMO_CASE_0001_other"}, 502},
		{"drop", 502}, {"hidden", 502},
	} {
		var writes atomic.Int32
		p := personalFixture(t, func(name string, args object) any {
			switch name {
			case "listCaseLabelDictionary":
				return definitionDictionary()
			case "createCase":
				writes.Add(1)
				return tc.reply
			}
			t.Error("unexpected tool", name)
			return nil
		})
		form := definitionForm()
		delete(form, "projects")
		delete(form, "prerequisite")
		_, err := p.authorDefinition(t.Context(), "create", form)
		assertDefinitionFailure(t, err, tc.status)
		if writes.Load() != 1 {
			t.Error("lost creation response must not replay")
		}
	}
}

func TestAuthorDefinitionReview(t *testing.T) {
	var writes atomic.Int32
	p := personalFixture(t, func(name string, args object) any {
		switch name {
		case "listReviewers":
			return authorReviewers()
		case "getCase":
			if args["caseCode"] != definitionCode {
				t.Error("wrong lookup")
			}
			return definitionDetail(2, true)
		case "submitCaseReview":
			writes.Add(1)
			want := object{"reviewName": "窗口评审", "reviewerNames": []any{"second@example.test"}, "caseCodes": []any{definitionCode}, "remark": "检查预期"}
			if !reflect.DeepEqual(want, args) {
				t.Error("incorrect review request", args)
			}
			return json.Number("9007199254740993")
		}
		t.Error("unexpected tool", name)
		return nil
	})
	users, err := p.authorDefinition(t.Context(), "reviewers", nil)
	if err != nil || len(users["reviewers"].([]object)) != 2 || strings.Contains(fmt.Sprint(users), "private-field") {
		t.Fatal("unexpected reviewer list", err)
	}
	snapshot, err := p.authorDefinition(t.Context(), "case", object{"case_code": definitionCode})
	if err != nil || len(str(snapshot["revision"])) != 64 || strings.Contains(fmt.Sprint(snapshot), "private-field") {
		t.Fatal("missing case snapshot", err)
	}
	main, draft := snapshot["case"].(object), snapshot["draft"].(object)
	if draft["test_environment"] != "桌面会话" || draft["remark"] != "检查弹窗" || draft["special_firmware"] != true ||
		!reflect.DeepEqual(draft["device_labels"], []string{"显示器"}) || main["special_firmware"] != false || main["remark"] != "" {
		t.Fatal("the review must include draft environment and hardware changes")
	}
	if main["name"] != "检查设置" || main["priority"] != "A" || main["projects"].([]string)[0] != "演示项目" ||
		draft["name"] != "检查窗口" || draft["priority"] != "B" || draft["domain"] != "显示" || draft["steps"].([]object)[0]["expected"] != "窗口可见" {
		t.Fatal("draft and main were mixed")
	}
	request := object{"case_code": definitionCode, "revision": snapshot["revision"], "review_name": "窗口评审", "remark": "检查预期"}
	for _, names := range [][]any{{}, {"dan"}, {"unknown"}, {"second@example.test", "unknown"}} {
		request["reviewers"] = names
		if _, err := p.authorDefinition(t.Context(), "submit_review", request); err == nil {
			t.Error("invalid reviewer accepted")
		}
	}
	request["reviewers"] = []any{"second@example.test"}
	receipt, err := p.authorDefinition(t.Context(), "submit_review", request)
	if err != nil || writes.Load() != 1 || receipt["review_id"] != "9007199254740993" ||
		receipt["review_url"] != p.origin+"/case/casereview/review/9007199254740993?caseCode=DEMO_CASE_0001" {
		t.Fatal("review receipt mismatch", err)
	}
}

func TestAuthorDefinitionReviewConflicts(t *testing.T) {
	for _, scenario := range []string{"main", "draft", "labels", "in-review", "approved", "wrong-id", "missing-draft", "invalid-labels", "lost-response"} {
		t.Run(scenario, func(t *testing.T) {
			var reads, writes atomic.Int32
			p := personalFixture(t, func(name string, args object) any {
				switch name {
				case "listReviewers":
					return authorReviewers()
				case "getCase":
					n := reads.Add(1)
					if scenario == "in-review" {
						return definitionDetail(1, true)
					}
					if scenario == "approved" {
						return definitionDetail(2, false)
					}
					raw := definitionDetail(0, scenario != "lost-response")
					if n > 1 {
						switch scenario {
						case "main":
							raw["caseInfo"].(object)["caseName"] = "修改过"
						case "draft":
							raw["pendingDraft"].(object)["caseName"] = "修改过"
						case "labels":
							raw["pendingDraftLabels"].(object)["priorityLevel"] = "A"
						case "wrong-id":
							raw["pendingDraft"].(object)["caseId"] = 43
						case "missing-draft":
							delete(raw, "pendingDraft")
						case "invalid-labels":
							raw["caseLabels"] = "invalid"
						}
					}
					return raw
				case "submitCaseReview":
					writes.Add(1)
					return "drop"
				}
				t.Error("unexpected tool", name)
				return nil
			})
			form := object{"case_code": definitionCode, "review_name": "评审", "reviewers": []any{"first@example.test"}}
			snapshot, err := p.authorDefinition(t.Context(), "case", form)
			if err != nil {
				t.Fatal(err)
			}
			form["revision"] = snapshot["revision"]
			_, err = p.authorDefinition(t.Context(), "submit_review", form)
			if scenario == "lost-response" {
				assertDefinitionFailure(t, err, 502)
				if writes.Load() != 1 {
					t.Fatal("review was resubmitted")
				}
			} else {
				assertDefinitionFailure(t, err, 409)
				if writes.Load() != 0 {
					t.Fatal("changed or ineligible review submitted")
				}
			}
		})
	}
}
