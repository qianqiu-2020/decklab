//go:build decklab_registry_slice

package stationvisual

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationagent"
)

func TestVisualNativeCustomStepPairs(t *testing.T) {
	s := fixture(t)
	steps, assertion := "1. 单击按钮\n2. 观察提示", "1. 弹出提示\n2. 提示可读"
	legacy := Object{"title": "按钮", "steps": steps, "assertion": assertion, "input_limits": Object{"click_desktop": 1}}
	item, err := s.SaveCase(legacy)
	if err != nil || has(item, "step_pairs") {
		t.Fatal("legacy numbered prose must remain unchanged", err)
	}
	old, err := s.Catalogue()
	if err != nil || has(find(old["cases"], str(item, "id")), "step_pairs") {
		t.Fatal("reloading inferred steps from prose", err)
	}
	update := Object{"case_id": item["id"], "version": 1, "title": item["title"], "step_pairs": []any{
		Object{"command": " 单击按钮 ", "expected": "弹出提示"},
		Object{"command": "观察提示", "expected": "提示可读\n"},
	}}
	saved, err := s.SaveCase(update)
	if err != nil || saved["steps"] != steps || saved["assertion"] != assertion || integer(saved["version"]) != 2 ||
		saved["desktop"] != "interact" || integer(obj(saved, "input_limits")["click_desktop"]) != 1 {
		t.Fatal("pair conversion or original policy lost", err, saved)
	}
	_, err = s.SaveCase(update)
	wantStatus(t, err, 409)
	reloaded := &Service{}
	reloaded.Init(s.base, s.root, false)
	catalogue, err := reloaded.Catalogue()
	c := find(catalogue["cases"], str(item, "id"))
	pairs := rows(c["step_pairs"])
	if err != nil || old["revision"] == catalogue["revision"] || len(pairs) != 2 || pairs[0]["command"] != "单击按钮" ||
		pairs[1]["expected"] != "提示可读" || c["steps"] != steps || c["assertion"] != assertion {
		t.Fatal("paired definition lost on restart", err, c)
	}
	req := Object{"run_id": uid(), "stage": "desktop", "case_id": item["id"], "revision": old["revision"]}
	_, _, err = reloaded.begin(req, "web", testBoard(), false)
	wantStatus(t, err, 409)
	req["revision"] = catalogue["revision"]
	req["preferred_app"] = "示例应用 2.0"
	_, _, err = reloaded.begin(req, "shared-agent/demo", testBoard(), false)
	wantStatus(t, err, 403)
	_, _, err = reloaded.begin(req, "web", testBoard(), true)
	wantStatus(t, err, 403)
	for _, bad := range []any{"", " 任务", "a\nb", "app;foo", "bin/app", strings.Repeat("长", 81), nil, []any{"app"}} {
		invalid := maps.Clone(req)
		invalid["preferred_app"] = bad
		_, _, err = reloaded.begin(invalid, "web", testBoard(), false)
		wantStatus(t, err, 400)
	}
	group := maps.Clone(req)
	delete(group, "case_id")
	_, _, err = reloaded.begin(group, "web", testBoard(), false)
	wantStatus(t, err, 400)
	f := simulate(t)
	calls := 0
	model := &Model{Name: "test", Run: func(ctx context.Context, message, expected string, d *stationagent.DesktopTurn, _ *stationagent.Chats, _ string) (Object, error) {
		calls++
		if !strings.Contains(message, "示例应用 2.0") || !strings.HasSuffix(message, steps) || expected != assertion || d.Mode != "interact" || integer(d.InputLimits["click_desktop"]) != 1 {
			return nil, errors.New("wrong runner payload")
		}
		for i := 0; i < 2; i++ {
			pic, err := d.Capture(ctx)
			if err != nil {
				return nil, err
			}
			_, err = d.Input(ctx, "click_desktop", Object{"frame_id": obj(pic, "frame")["id"], "x": 1, "y": 1})
			if (err == nil) != (i == 0) {
				return nil, errors.New("click budget changed")
			}
		}
		return Object{"verdict": "PASS", "answer": "已看到提示"}, nil
	}}
	_, err = reloaded.Start(req, "web", testBoard(), false, f.bind, func(context.Context) (*Model, error) { return model, nil })
	if err != nil {
		t.Fatal(err)
	}
	run := completion(t, reloaded, str(req, "run_id"))
	if run["preferred_app"] != req["preferred_app"] || rows(run["cases"])[0]["steps"] != steps {
		t.Fatal("app name must be separate from the saved steps")
	}
	other := maps.Clone(req)
	other["preferred_app"] = "Another application"
	_, _, err = reloaded.begin(other, "web", testBoard(), false)
	wantStatus(t, err, 409)
	if calls != 1 || f.inputs != 1 || !f.released || len(rows(run["results"])) != 1 || rows(run["results"])[0]["verdict"] != "PASS" ||
		len(rows(run["cases"])) != 1 || len(rows(rows(run["cases"])[0]["step_pairs"])) != 2 {
		t.Fatal("expected one case, one budget and one final verdict", run["error"])
	}
	legacy["case_id"], legacy["version"], legacy["steps"] = item["id"], 2, "查看按钮"
	single, err := reloaded.SaveCase(legacy)
	if err != nil || integer(single["version"]) != 3 || has(single, "step_pairs") {
		t.Fatal("single-step replacement retained stale pairs", err)
	}
	if _, err = reloaded.Catalogue(); err != nil {
		t.Fatal(err)
	}
}

func TestVisualNativeCustomPairValidation(t *testing.T) {
	a := Object{"command": "甲", "expected": "乙"}
	pair := Object{"command": "丙", "expected": "丁"}
	payload := Object{"title": "样例", "step_pairs": []Object{a, pair}, "steps": "1. 甲\n2. 丙", "assertion": "1. 乙\n2. 丁"}
	if _, err := customDefinition(payload); err != nil {
		t.Fatal("matching texts rejected", err)
	}
	for name, fields := range map[string]Object{
		"null":            {"step_pairs": nil},
		"string":          {"step_pairs": "甲"},
		"single":          {"step_pairs": []Object{a}},
		"mixed":           {"step_pairs": []any{a, nil, pair}},
		"missing":         {"step_pairs": []Object{a, {"command": "丙"}}},
		"empty":           {"step_pairs": []Object{a, {"command": "　", "expected": "丁"}}},
		"nontext":         {"step_pairs": []Object{a, {"command": "丙", "expected": true}}},
		"nul":             {"step_pairs": []Object{a, {"command": "丙\x00", "expected": "丁"}}},
		"extra":           {"step_pairs": []Object{a, {"command": "丙", "expected": "丁", "desktop": "interact"}}},
		"wrong-steps":     {"steps": "1. 甲\n2. 乙"},
		"wrong-assertion": {"assertion": "1. 丁\n2. 乙"},
	} {
		t.Run(name, func(t *testing.T) {
			bad := maps.Clone(payload)
			if has(fields, "step_pairs") {
				delete(bad, "steps")
				delete(bad, "assertion")
			}
			maps.Copy(bad, fields)
			_, err := customDefinition(bad)
			wantStatus(t, err, 400)
		})
	}
	items := make([]Object, 16)
	for i := range items {
		items[i] = a
	}
	d, err := customDefinition(Object{"title": "样例", "step_pairs": items})
	if err != nil || !strings.HasSuffix(str(d, "steps"), "\n16. 甲") {
		t.Fatal("wrong numbering", err)
	}
	_, err = customDefinition(Object{"title": "样例", "step_pairs": append(items, a)})
	wantStatus(t, err, 400)
	for _, key := range []string{"command", "expected"} {
		long := maps.Clone(a)
		long[key] = strings.Repeat("界", 1992) // 7 runes for numbering and line break, 1 for the second row.
		limit := Object{"title": "样例", "step_pairs": []Object{long, pair}}
		if _, err = customDefinition(limit); err != nil {
			t.Fatal(key, err)
		}
		long[key] = str(long, key) + "界"
		_, err = customDefinition(limit)
		wantStatus(t, err, 400)
	}
}

func TestVisualNativeCustomPairCatalogueIntegrity(t *testing.T) {
	s := fixture(t)
	path := filepath.Join(s.base, "visual-custom-cases.json")
	large := strings.Repeat("<", 1992)
	payload := Object{"title": "转义字符", "step_pairs": []Object{{"command": large, "expected": large}, {"command": "甲", "expected": "乙"}}}
	c, e := s.SaveCase(payload)
	if e != nil {
		t.Fatal(e)
	}
	body, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	// A retained item plus its comma uses the size of the first file minus
	// the array delimiters and trailing newline, plus one comma.
	count := (customCatalogueBytes - 2) / (len(body) - 2)
	if count >= 100 {
		t.Fatal("test not exercising the byte budget")
	}
	items := make([]Object, count)
	for i := range items {
		items[i] = maps.Clone(c)
		items[i]["id"] = "CASE-" + strings.ToUpper(uid())
	}
	if e = saveJSON(path, items); e != nil {
		t.Fatal(e)
	}
	before, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	_, e = s.SaveCase(payload)
	wantStatus(t, e, 409)
	after, e := os.ReadFile(path)
	if e != nil || !bytes.Equal(before, after) {
		t.Fatal("rejected save replaced catalogue", e)
	}
	delete(c, "steps")
	delete(c, "assertion")
	if e = saveJSON(path, []Object{c}); e != nil {
		t.Fatal(e)
	}
	loaded, e := s.custom()
	if e != nil || !strings.HasPrefix(str(loaded[0], "steps"), "1. <") {
		t.Fatal("missing generated text", e)
	}
	c["steps"] = "conflicting text"
	if e = saveJSON(path, []Object{c}); e != nil {
		t.Fatal(e)
	}
	_, e = s.Catalogue()
	wantStatus(t, e, 503)
}
