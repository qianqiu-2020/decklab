package stationcases

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func editableDefinition() object {
	raw := definitionDetail(2, false)
	labels := raw["caseLabels"].(object)
	labels["caseType"], labels["level"], labels["deviceLabels"] = "功能测试", "系统级", []string{}
	return raw
}

func definitionPatch(t *testing.T, p *Platform, edits object) object {
	t.Helper()
	form := object{"case_code": definitionCode}
	current, err := p.authorDefinition(t.Context(), "case", form)
	if err != nil {
		t.Fatal(err)
	}
	form["revision"] = current["revision"]
	maps.Copy(form, edits)
	return form
}

func TestAuthorDefinitionUpdate(t *testing.T) {
	for _, mode := range []string{"script", "ai_visual"} {
		t.Run(mode, func(t *testing.T) {
			var reads, writes atomic.Int32
			effective := mode == "script"
			p := personalFixture(t, func(name string, args object) any {
				switch name {
				case "getCase":
					reads.Add(1)
					if !reflect.DeepEqual(args, object{"caseCode": definitionCode}) {
						t.Error("wrong case", args)
					}
					raw := editableDefinition()
					main := raw["caseInfo"].(object)
					main["caseId"], main["executionMode"], main["isAutomationCompleted"] = remoteCase, mode, true
					if !effective {
						labels := raw["caseLabels"].(object)
						labels["caseType"], labels["priorityLevel"], labels["projects"] = nil, nil, []string{}
					}
					return raw
				case "updateCase":
					writes.Add(1)
					want := object{
						"caseCode": definitionCode, "executionMode": mode, "caseName": "检查设置", "testPreCondition": "已登录",
						"level": "系统级", "domain": "基础功能", "systemModule1": "模块", "systemModule2": "功能",
						"steps":    []any{object{"stepInfo": "展开菜单", "expectedResult": "菜单已打开"}},
						"projects": []any{},
					}
					if effective {
						want["caseType"], want["priority"], want["projects"] = "功能测试", "A", []any{"演示项目"}
						want["caseName"] = "检查系统设置"
					} else {
						want["testPreCondition"] = "已登录图形桌面"
						want["steps"] = []any{object{"stepInfo": "打开设置", "expectedResult": "窗口可见"}, object{"stepInfo": "关闭设置", "expectedResult": "窗口消失"}}
					}
					if !reflect.DeepEqual(want, args) {
						t.Error("incorrect replacement payload", args)
					}
					return object{"success": true, "caseCode": definitionCode, "caseId": remoteCase, "effective": effective, "message": "private-field"}
				}
				t.Error("unexpected call", name)
				return nil
			})
			patch := object{"name": " 检查系统设置 "}
			if !effective {
				patch = object{
					"prerequisite": "已登录图形桌面",
					"steps":        []any{object{"command": "打开设置", "expected": "窗口可见"}, object{"command": "关闭设置", "expected": "窗口消失"}},
				}
			}
			out, err := p.authorDefinition(t.Context(), "update", definitionPatch(t, p, patch))
			if err != nil || reads.Load() != 2 || writes.Load() != 1 || out["case_code"] != definitionCode ||
				out["case_id"] != "9007199254740993" || out["effective"] != effective ||
				strings.Contains(fmt.Sprint(out), "private-field") || strings.Contains(str(out["message"]), "草稿") == effective {
				t.Fatal("incorrect update receipt", out, err)
			}
		})
	}
}

func TestAuthorDefinitionUpdateRejectsUnsafeReplacement(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(object)
	}{
		{"stale", nil},
		{"reviewing", func(m object) { m["caseInfo"].(object)["reviewStatus"] = 1 }},
		{"draft", func(m object) { maps.Copy(m, definitionDetail(2, true)) }},
		{"unknown draft state", func(m object) { delete(m["caseInfo"].(object), "hasDraft") }},
		{"mode", func(m object) { m["caseInfo"].(object)["executionMode"] = "" }},
		{"firmware", func(m object) { m["caseInfo"].(object)["dependsOnSpecialFirmware"] = true }},
		{"remark", func(m object) { m["caseInfo"].(object)["remark"] = "备注" }},
		{"environment", func(m object) { m["caseInfo"].(object)["testEnvDesc"] = "环境" }},
		{"device labels", func(m object) { m["caseLabels"].(object)["deviceLabels"] = []string{"显示器"} }},
		{"missing projects", func(m object) { delete(m["caseLabels"].(object), "projects") }},
		{"missing labels", func(m object) { delete(m["caseLabels"].(object), "level") }},
		{"missing steps", func(m object) { delete(m["caseInfo"].(object), "steps") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			p := personalFixture(t, func(name string, args object) any {
				if name != "getCase" {
					t.Error("unsafe write", name)
				}
				raw := editableDefinition()
				if tc.change != nil {
					tc.change(raw)
				} else if calls.Add(1) > 1 {
					raw["caseLabels"].(object)["priorityLevel"] = "B"
				}
				return raw
			})
			form := definitionPatch(t, p, object{"name": "新名称"})
			_, err := p.authorDefinition(t.Context(), "update", form)
			assertDefinitionFailure(t, err, 409)
		})
	}
}

func TestAuthorDefinitionUpdateValidation(t *testing.T) {
	p := personalFixture(t, func(name string, args object) any {
		if name != "getCase" {
			t.Error("unexpected write", name)
		}
		return editableDefinition()
	})
	for _, patch := range []object{
		{}, {"name": nil}, {"name": " "}, {"name": strings.Repeat("𝄞", 101)},
		{"prerequisite": false}, {"prerequisite": ""}, {"prerequisite": strings.Repeat("中", 501)},
		{"steps": []any{}}, {"steps": []any{object{"command": "操作"}}},
		{"name": "改名", "revision": "bad"}, {"name": "改名", "execution_mode": "ai_visual"},
		{"name": "改名", "projects": []any{}},
	} {
		_, err := p.authorDefinition(t.Context(), "update", definitionPatch(t, p, patch))
		assertDefinitionFailure(t, err, 400)
	}
	unchanged := object{"name": " 检查设置 ", "steps": []any{object{"command": "展开菜单", "expected": "菜单已打开"}}}
	_, err := p.authorDefinition(t.Context(), "update", definitionPatch(t, p, unchanged))
	assertDefinitionFailure(t, err, 409)
}

func TestAuthorDefinitionUpdateReceipts(t *testing.T) {
	for _, tc := range []struct {
		reply  any
		status int
	}{
		{object{"success": false, "message": "private-field"}, 409},
		{object{"success": true, "caseCode": "OTHER_0001", "caseId": 42}, 502},
		{object{"success": true, "caseCode": definitionCode, "caseId": 43}, 502},
		{object{"success": false, "caseCode": definitionCode, "caseId": 42}, 502},
		{"drop", 502}, {"hidden", 502},
		{object{"success": true, "caseCode": definitionCode, "caseId": 42}, 0},
		{object{"success": true, "caseCode": definitionCode, "caseId": 42, "effective": "false"}, 0},
	} {
		var writes atomic.Int32
		p := personalFixture(t, func(name string, args object) any {
			if name == "getCase" {
				return editableDefinition()
			}
			if name != "updateCase" {
				t.Error(name)
			}
			writes.Add(1)
			return tc.reply
		})
		form := definitionPatch(t, p, object{"name": "新名称"})
		form["action"], form["request_id"] = "update", strings.Repeat("b", 32)
		var a Authoring
		w := LocalPaths(t.TempDir())
		out, err := a.Submit(t.Context(), p, w, form, nil)
		want := map[int]string{0: "accepted", 409: "rejected", 502: "unknown"}[tc.status]
		if tc.status != 0 {
			assertDefinitionFailure(t, err, tc.status)
		} else if err != nil || out["effective"] != nil || out["case_id"] != json.Number("42") || !strings.Contains(str(out["message"]), "确认") {
			t.Fatal("unexpected review status", out, err)
		}
		q := url.Values{"view": {"authoring"}, "action": {"receipt"}, "request_id": {str(form["request_id"])}}
		saved, err := a.Read(t.Context(), p, w, q)
		replay, _ := a.Submit(t.Context(), p, w, form, nil)
		if err != nil || saved["state"] != want || saved["action"] != "update" || out["state"] != want || replay["state"] != want || writes.Load() != 1 {
			t.Fatal("update receipt was lost or replayed", saved, err)
		}
	}
}

func TestAuthorDefinitionUpdateExcludesConcurrentWrite(t *testing.T) {
	started, finish := make(chan struct{}), make(chan struct{})
	var writes atomic.Int32
	var edited atomic.Bool
	p := personalFixture(t, func(name string, args object) any {
		switch name {
		case "getCase":
			raw := editableDefinition()
			if edited.Load() {
				raw["caseInfo"].(object)["caseName"] = "第一次修改"
			}
			return raw
		case "updateCase":
			if writes.Add(1) == 1 {
				close(started)
				select {
				case <-finish:
				case <-time.After(10 * time.Second):
					t.Error("competing update blocked instead of rejecting")
				}
				edited.Store(true)
			}
			return object{"success": true, "caseCode": definitionCode, "caseId": 42, "effective": true}
		}
		t.Error("unexpected call", name)
		return nil
	})
	var a Authoring
	ctx, w := t.Context(), LocalPaths(t.TempDir())
	first := definitionPatch(t, p, object{"action": "update", "request_id": strings.Repeat("a", 32), "name": "第一次修改"})
	second := maps.Clone(first)
	second["request_id"], second["name"] = strings.Repeat("b", 32), "冲突修改"
	done := make(chan error, 1)
	go func() {
		_, err := a.Submit(ctx, p, w, first, nil)
		done <- err
	}()
	select {
	case <-started:
	case err := <-done:
		t.Fatal("first request stopped before updateCase", err)
	}
	duplicate, _ := a.Submit(ctx, p, w, first, nil)
	conflict, err := a.Submit(ctx, p, w, second, nil)
	close(finish)
	if e := <-done; e != nil {
		t.Fatal(e)
	}
	assertDefinitionFailure(t, err, 409)
	replay, err := a.Submit(ctx, p, w, second, nil)
	assertDefinitionFailure(t, err, 409)
	if duplicate["state"] != "pending" || conflict["state"] != "rejected" || replay["state"] != "rejected" || writes.Load() != 1 {
		t.Fatal("concurrent update changed original or replayed", duplicate, conflict, replay)
	}
	next := definitionPatch(t, p, object{"action": "update", "request_id": strings.Repeat("c", 32), "name": "后续修改"})
	if got, err := a.Submit(ctx, p, w, next, nil); err != nil || got["state"] != "accepted" || writes.Load() != 2 {
		t.Fatal("fresh update stayed blocked", got, err)
	}
}
