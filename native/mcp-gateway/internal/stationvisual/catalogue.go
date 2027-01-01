//go:build decklab_registry_slice

package stationvisual

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"

	"slices"
	"strings"

	"decklab/mcp-gateway/internal/stationagent"
	"decklab/mcp-gateway/internal/stationcases"
	"decklab/mcp-gateway/internal/stationconfig"
)

var loginActions = []string{"reject-password", "sign-in", "lock-unlock", "logout-login"}
var samples = []string{"release-image.png", "release-document.pdf", "release-video.mp4", "release-tone.ogg"}

func knownSample(name string) bool { return name == "release-av.mp4" || slices.Contains(samples, name) }

var inputTools = []string{"click_desktop", "press_desktop_key", "drag_desktop", "scroll_desktop", "type_desktop_text"}
var fields = []string{"title", "steps", "assertion"}

const customCatalogueBytes = 4 << 20

func definition(payload Object) (Object, error) {
	d := Object{}
	for _, k := range fields {
		limit := 2000
		if k == "title" {
			limit = 120
		}
		v := strings.TrimSpace(str(payload, k))
		if v == "" || strings.ContainsRune(v, 0) || !fits(v, limit) {
			return nil, problem(400, "请填写用例名称、执行步骤和判据，并核对长度")
		}
		d[k] = v
	}
	return d, nil
}

// Custom steps are paired for editing, but the runner still receives one
// case with one input budget and one verdict. Never infer pairs from text.
func customDefinition(payload Object) (Object, error) {
	raw, paired := payload["step_pairs"]
	if !paired {
		return definition(payload)
	}
	items := rows(raw)
	if a, ok := raw.([]any); len(items) < 2 || len(items) > 16 || ok && len(a) != len(items) {
		return nil, problem(400, "多步图形用例需要 2 至 16 组操作和预期结果")
	}
	pairs := make([]Object, len(items))
	steps, assertions := make([]string, len(items)), make([]string, len(items))
	for i, item := range items {
		command := strings.TrimSpace(str(item, "command"))
		expected := strings.TrimSpace(str(item, "expected"))
		if len(item) != 2 || command == "" || expected == "" {
			return nil, problem(400, fmt.Sprintf("第 %d 步须填写操作和预期结果", i+1))
		}
		pairs[i] = Object{"command": command, "expected": expected}
		steps[i] = fmt.Sprintf("%d. %s", i+1, command)
		assertions[i] = fmt.Sprintf("%d. %s", i+1, expected)
	}
	d, err := definition(Object{"title": payload["title"], "steps": strings.Join(steps, "\n"), "assertion": strings.Join(assertions, "\n")})
	if err != nil {
		return nil, err
	}
	if has(payload, "steps") && payload["steps"] != d["steps"] || has(payload, "assertion") && payload["assertion"] != d["assertion"] {
		return nil, problem(400, "分步操作和预期结果与编号文本不一致")
	}
	d["step_pairs"] = pairs
	return d, nil
}

func inputs(value any, mode string) (Object, error) {
	limits, e := stationagent.CheckLimits(mode, value)
	if e != nil {
		return nil, problem(400, "图形输入类型或次数无效")
	}
	return limits, nil
}

func (s *Service) loadCatalogue() (Object, error) {
	invalid := problem(503, "图形用例目录格式无效")
	doc, e := stationcases.InstalledCatalogue(s.base, s.root)
	if e != nil {
		if errors.Is(e, os.ErrNotExist) {
			return nil, e
		}
		return nil, invalid
	}
	user := str(doc, "media_test_user")
	if has(doc, "media_test_user") && doc["media_test_user"] != user || user != "" && !accountPattern.MatchString(user) {
		return nil, invalid
	}
	items, _ := doc["gui_checks"].([]any)
	if len(items) < 1 || len(items) > 100 {
		return nil, invalid
	}
	cases := []Object{}
	for _, item := range items {
		row, _ := item.(Object)
		key, stage, mode := str(row, "id"), str(row, "session"), str(row, "desktop")
		if !casePattern.MatchString(key) || find(cases, key) != nil || stage != "login" && stage != "desktop" && stage != "setup" || mode != "interact" && mode != "observe" {
			return nil, invalid
		}
		if _, e := definition(row); e != nil {
			return nil, invalid
		}
		c := Object{}
		for _, k := range []string{"id", "title", "session", "desktop", "steps", "assertion"} {
			c[k] = row[k]
		}
		if stage == "login" {
			action := str(row, "login_action")
			if !slices.Contains(loginActions, action) {
				return nil, problem(503, "登录用例需要有效的 login_action")
			}
			c["login_action"] = action
		} else if has(row, "login_action") {
			return nil, problem(503, "login_action 仅适用于登录用例")
		}
		required, ok := row["required_inputs"].([]any)
		if !ok {
			if has(row, "required_inputs") {
				return nil, invalid
			}
			required = []any{}
		}
		limits, e := inputs(row["input_limits"], mode)
		if e != nil || limits != nil && stage == "login" {
			return nil, invalid
		}
		if limits != nil {
			c["input_limits"] = limits
		}
		counts := map[string]int{}
		for _, entry := range required {
			tool, _ := entry.(string)
			counts[tool]++
			if !slices.Contains(inputTools, tool) || limits != nil && counts[tool] > integer(limits[tool]) {
				return nil, invalid
			}
		}
		fixture := str(row, "fixture")
		camera, _ := row["camera_test_card"].(bool)
		if has(row, "fixture") && row["fixture"] != fixture || fixture != "" && (!knownSample(fixture) || !strings.Contains(str(row, "steps"), "{sample}")) || has(row, "camera_test_card") && row["camera_test_card"] != camera {
			return nil, invalid
		}
		requirement := ""
		switch {
		case stage == "login":
			requirement = "需要已保存的专用 GNOME 登录账号"
		case fixture != "":
			requirement = "使用专用测试账号和固定媒体样例"
		case camera:
			requirement = "需要相机和测试卡"
		}
		c["fixture"], c["camera_test_card"], c["required_inputs"], c["requirement"], c["pixel_check"] = fixture, camera, required, requirement, str(row, "pixel_check")
		if has(row, "pixel_check") {
			c["pixel_check"] = row["pixel_check"]
		}
		cases = append(cases, c)
	}
	result := Object{"media_test_user": user, "cases": cases, "revision": digest(stationconfig.Canonical([]any{user, cases}))}
	if _, ok := doc["release_plan"]; ok {
		if index, e := stationcases.CatalogueIndex(doc, cases, s.root); e == nil {
			result["_release_index"] = index
			for _, row := range index.Checks {
				if strings.HasPrefix(row.ID, "GUI-") {
					if c := find(cases, row.ID); c != nil {
						c["required_system"] = "debian"
						if row.DesktopSuite() != "" {
							c["team_only"] = true
						}
						if row.DesktopProbe != "" {
							c["desktop_probe"] = row.DesktopProbe
						}
						if row.InputProof != "" {
							c["input_proof"] = row.InputProof
						}
					}
				}
			}
			result["revision"] = digest(stationconfig.Canonical([]any{user, cases, index}))
			if site := s.videoURL(); index.SupportsDesktopChecks() && site != "" {
				result["video_site_available"] = true
				result["video_url_sha256"] = digest([]byte(site))
				result["revision"] = digest(stationconfig.Canonical([]any{result["revision"], site}))
			}
		} else {
			// An installation with a malformed index must not be treated as
			// an old unrestricted suite. Never run it without its guards.
			return nil, invalid
		}
	}
	return result, nil
}

func (s *Service) custom() ([]Object, error) {
	var cases []Object
	err := readJSON(filepath.Join(s.base, "visual-custom-cases.json"), customCatalogueBytes, &cases)
	if errors.Is(err, os.ErrNotExist) {
		return []Object{}, nil
	}
	if err != nil || cases == nil || len(cases) > 100 {
		return nil, problem(503, "自定义图形用例目录格式无效")
	}
	for _, c := range cases {
		d, err := customDefinition(c)
		if err != nil || !casePattern.MatchString(str(c, "id")) || c["custom"] != true || c["session"] != "desktop" || c["desktop"] != "observe" && c["desktop"] != "interact" {
			return nil, problem(503, "自定义图形用例目录格式无效")
		}
		if has(d, "step_pairs") {
			maps.Copy(c, d)
		}
		if _, err := inputs(c["input_limits"], str(c, "desktop")); err != nil {
			return nil, err
		}
	}
	return cases, nil
}

func (s *Service) catalogue() (Object, error) {
	result, err := s.loadCatalogue()
	if errors.Is(err, os.ErrNotExist) {
		result = Object{"revision": "", "cases": []Object{}, "media_test_user": ""}
	} else if err != nil {
		return nil, err
	}
	custom, e := s.custom()
	if e != nil {
		return nil, e
	}
	if len(custom) > 0 {
		result["cases"] = append(rows(result["cases"]), custom...)
		result["revision"] = digest(stationconfig.Canonical([]any{result["revision"], custom}))
	}
	return result, nil
}

func (s *Service) ReleaseIndex() (*stationcases.ReleaseIndex, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.catalogue()
	if err != nil {
		return nil, "", err
	}
	index, _ := c["_release_index"].(*stationcases.ReleaseIndex)
	if index == nil {
		return nil, "", stationcases.ErrReleaseIndex
	}
	return index, str(c, "revision"), nil
}

func (s *Service) Catalogue() (Object, error) {
	return s.PlanCatalogue(false)
}

// The editor can request human-readable coverage without exposing scripts,
// project bindings or an entire release index in every catalogue response.
func (s *Service) PlanCatalogue(withRelease bool) (Object, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, e := s.catalogue()
	if e != nil {
		return nil, e
	}
	index, _ := c["_release_index"].(*stationcases.ReleaseIndex)
	// The installed manifest (including its historical media user) has
	// already been verified. Only the runtime destination follows the login.
	if str(c, "media_test_user") != "" {
		c["media_test_user"] = TestUser
	}
	c["debian_release_template"] = index != nil
	c["pinyin_input_supported"] = true
	c["desktop_checks_supported"] = index.SupportsDesktopChecks()
	if index.SupportsDesktopChecks() {
		workflows := Object{}
		for _, suite := range []string{"desktop-basics", "applications", "appearance", "sound", "video-site", "upgrade-desktop"} {
			if ids := index.DesktopSelection(suite); len(ids) > 0 {
				workflows[suite] = ids
			}
		}
		c["desktop_workflows"] = workflows
	}
	for _, suite := range []string{"setup", "login", "desktop", "pinyin"} {
		c["debian_release_k1_"+suite] = index.SupportsK1Visual(suite)
	}
	if view := index.Selection(); view != nil {
		c["release_selection"] = view
		c["debian_release_layers"] = true
		c["debian_release_full"] = len(view.Full) > 0
	}
	if withRelease && index != nil {
		checks := make([]Object, 0, len(index.Checks))
		for _, row := range index.Checks {
			mode := row.Mode
			if suite := row.DesktopSuite(); suite != "" {
				mode = suite
			}
			if mode == "desktop" && row.Both == nil && row.K1 == nil && row.K3 == nil {
				mode = "local-desktop"
			}
			checks = append(checks, Object{"id": row.ID, "title": row.Title, "mode": mode})
		}
		c["release_checks"] = checks
	}
	delete(c, "_release_index")
	// Availability is a property of this installation, outside the versioned
	// definition. Only inspect names validated by loadCatalogue.
	if s.DesktopAvailable != nil {
		c["desktop_available"] = s.DesktopAvailable()
	}
	for _, item := range rows(c["cases"]) {
		if name := str(item, "fixture"); name != "" && item["custom"] != true {
			if item["desktop_probe"] != nil {
				item["fixture_available"] = s.desktopSample(name)
				continue
			}
			st, err := os.Stat(filepath.Join(s.mediaRoot(), name))
			item["fixture_available"] = err == nil && st.Mode().IsRegular() && st.Size() > 0 && st.Size() <= mediaByteLimit
		}
	}
	return c, nil
}

func (s *Service) SaveCase(payload Object) (Object, error) {
	d, e := customDefinition(payload)
	if e != nil {
		return nil, e
	}
	if has(payload, "desktop") {
		if payload["desktop"] != "observe" && payload["desktop"] != "interact" {
			return nil, problem(400, "图形用例的桌面权限无效")
		}
		d["desktop"] = payload["desktop"]
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cases, e := s.custom()
	if e != nil {
		return nil, e
	}
	var c Object
	if payload["case_id"] == nil {
		if len(cases) >= 100 {
			return nil, problem(409, "自定义图形用例已达 100 项上限")
		}
		mode := "observe"
		if payload["input_limits"] != nil {
			mode = "interact"
		}
		c = Object{"id": "CASE-" + strings.ToUpper(uid()), "version": 0, "session": "desktop", "desktop": mode, "input_limits": nil, "required_inputs": []any{}, "requirement": "", "custom": true, "pixel_check": "", "fixture": "", "camera_test_card": false}
		cases = append(cases, c)
	} else {
		c = find(cases, str(payload, "case_id"))
		if c == nil {
			return nil, problem(404, "找不到可修改的自定义图形用例")
		}
		if integer(c["version"]) != integer(payload["version"]) {
			return nil, problem(409, "用例已修改，请刷新目录后重新编辑")
		}
	}
	delete(c, "step_pairs")
	maps.Copy(c, d)
	if has(payload, "input_limits") || has(d, "desktop") {
		limits, err := inputs(payload["input_limits"], str(c, "desktop"))
		if err != nil {
			return nil, err
		}
		c["input_limits"] = limits
	}
	c["version"] = integer(c["version"]) + 1
	// Pairs and numbered text both occupy space. Keep the previous catalogue
	// readable if JSON escaping would exceed the on-disk limit.
	encoded, e := json.Marshal(cases)
	if e != nil {
		return nil, e
	}
	if len(encoded)+1 > customCatalogueBytes {
		return nil, problem(409, "自定义图形用例目录超过 4 MiB，请缩短用例内容")
	}
	if e = saveJSON(filepath.Join(s.base, "visual-custom-cases.json"), json.RawMessage(encoded)); e != nil {
		return nil, e
	}
	return c, nil
}

const draftInstruction = "为已登录桌面的图形测试生成可复现的中文用例。用 record_case_definition 返回名称、步骤和判据。写清起始条件、可操作步骤、画面证据和通过、失败、环境阻塞判据。可操作对象只限截图、鼠标、滚轮和键盘。网页用例写清站点、搜索词、找不到指定内容时的结果、用两次观察确认播放进度。遇到可关闭的验证码弹窗可点关闭，验证挡住且无法关闭时记录并判无结论。缺失的专用账号、内容链接、样例或依赖写为前置条件，不编造。不要加入密码，不执行任何操作。"

func Draft(ctx context.Context, payload Object, model string, request func(context.Context, Object) (Object, error)) (Object, error) {
	description := str(payload, "description")
	if has(payload, "description") && payload["description"] != description || !fits(description, 3000) {
		return nil, problem(400, "测试描述无效")
	}
	current := obj(payload, "current")
	if current == nil {
		if has(payload, "current") {
			return nil, problem(400, "当前草稿格式无效")
		}
		current = Object{}
	}
	empty := strings.TrimSpace(description) == ""
	for k, v := range current {
		text, ok := v.(string)
		if !ok || !fits(text, 2000) || !slices.Contains(fields, k) {
			return nil, problem(400, "当前草稿格式无效")
		}
		if strings.TrimSpace(text) != "" {
			empty = false
		}
	}
	if empty {
		return nil, problem(400, "请先填写测试描述或用例草稿")
	}
	params := Object{}
	for _, k := range fields {
		params[k] = Object{"type": "string"}
	}
	user, _ := json.Marshal(Object{"description": description, "current": current})
	fn := Object{"name": "record_case_definition", "description": "Return one editable graphical test case draft", "parameters": Object{"type": "object", "properties": params, "required": fields}}
	body := Object{"model": model, "messages": []Object{{"role": "system", "content": draftInstruction}, {"role": "user", "content": string(user)}}, "tools": []Object{{"type": "function", "function": fn}}, "max_tokens": 4096}
	if strings.HasPrefix(strings.ToLower(model), "deepseek-") {
		body["thinking"] = Object{"type": "disabled"}
	}
	answer, e := request(ctx, body)
	if e != nil {
		return nil, e
	}
	if obj(answer, "body") != nil {
		answer = obj(answer, "body")
	}
	invalid := problem(502, "模型未返回完整的用例草稿，请重试或手动填写")
	choices := rows(answer["choices"])
	if len(choices) == 0 {
		return nil, invalid
	}
	message := obj(choices[0], "message")
	content := str(message, "content")
	if calls := rows(message["tool_calls"]); len(calls) > 0 {
		f := obj(calls[0], "function")
		if len(calls) != 1 || f["name"] != "record_case_definition" {
			return nil, invalid
		}
		content = str(f, "arguments")
	}
	var d Object
	if json.Unmarshal([]byte(content), &d) != nil {
		return nil, invalid
	}
	return definition(d)
}
