//go:build decklab_registry_slice

package stationagent

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"

	"decklab/mcp-gateway/internal/stationapi"
	"decklab/mcp-gateway/internal/stationcases"
	"decklab/mcp-gateway/internal/strictjson"
)

// CaseWorkspace exists for one browser turn. Session holds the original
// authenticated Web request, never the model. The model cannot supply a
// board, request ID, grant, approval, actor, or station URL.
type CaseWorkspace struct {
	Session *stationapi.Session
	Board   stationapi.Attachment

	plan, preview     Object
	waiting, approved Object
	request           string
	uncertain         bool
	denied            string
	bound             [32]byte
}

func (c *CaseWorkspace) current(ctx context.Context) error {
	if c.Session == nil || c.Board.Key == "" || c.Board.Serial == "" || c.Board.Connection == "" {
		return fail(403, "请从已识别板卡打开用例助手")
	}
	a, err := c.Session.Select(ctx, c.Board.Key)
	if err != nil || a.Key != c.Board.Key || a.Serial != c.Board.Serial || a.Connection != c.Board.Connection || a.Row["alive"] != true || a.Row["management_mode"] == "port" || a.RegistryDegraded() {
		return fail(409, "板卡、连接或授权无法确认，本轮不再下发操作")
	}
	return nil
}

func caseWrite(name string, m Object) bool {
	switch name {
	case "run_test_plan":
		return m["action"] == "start"
	case "save_visual_case", "save_local_test_case", "create_team_test_case", "submit_team_test_case_script", "submit_team_test_case_review":
		return true
	}
	return false
}

// The approval is returned only to the browser. Its bytes are bound to the
// pending tool call, original board, step and turn by BrowserTurns. Resending
// the previous step can only read its cached response.
func (c *CaseWorkspace) prepare(ctx context.Context, call Object, schemas map[string]Object) {
	c.waiting, c.approved, c.request, c.denied = nil, nil, "", ""
	f := obj(call["function"])
	name := str(f["name"])
	raw, err := strictjson.Decode([]byte(str(f["arguments"])))
	args := obj(raw)
	if err != nil || !valid(schemas[name], args) || !caseWrite(name, args) || c.uncertain {
		return
	}
	body := maps.Clone(args)
	delete(body, "reason")
	c.bound = sha256.Sum256([]byte(jsonText(body)))
	switch name {
	case "run_test_plan":
		if c.plan == nil || c.preview["review"] != args["review"] || len(body) != 2 {
			return
		}
		details, err := c.planDetails(ctx)
		if err != nil {
			c.denied = "无法核对当前用例内容和原版本，请重新预检"
			return
		}
		body = Object{"plan": c.plan, "steps": c.preview["steps"], "action": "start", "definitions": details}
		if expanded := c.preview["expanded_steps"]; expanded != nil {
			body["expanded_steps"] = expanded
		}
		c.request = NewID()
	case "submit_team_test_case_script":
		script, err := c.submission(ctx, body)
		if err != nil {
			c.denied = "无法核对原脚本、个人板卡或验证权限，请刷新核对"
			return
		}
		maps.Copy(body, script)
		c.request = NewID()
	case "create_team_test_case", "submit_team_test_case_review":
		c.request = NewID()
	}
	c.waiting = Object{"approval_id": NewID(), "tool": name, "key": c.Board.Key, "serial": c.Board.Serial, "connection_id": c.Board.Connection, "arguments": body}
	if c.request != "" {
		c.waiting["request_id"] = c.request
	}
}

func (c *CaseWorkspace) confirm(approval string) bool {
	if c.waiting == nil {
		return approval == ""
	}
	if approval == "" || subtle.ConstantTimeCompare([]byte(approval), []byte(str(c.waiting["approval_id"]))) != 1 {
		return false
	}
	c.approved, c.waiting = c.waiting, nil
	return true
}

func (c *CaseWorkspace) call(ctx context.Context, name string, args Object) (Object, error) {
	write := caseWrite(name, args)
	if write && c.denied != "" {
		return Object{"error": c.denied, "outcome": "not-issued"}, nil
	}
	if write && (c.uncertain || c.approved == nil || c.approved["tool"] != name || c.bound != sha256.Sum256([]byte(jsonText(args)))) {
		return Object{"outcome": "not-issued", "error": "缺少当前操作的网页确认，或上一操作的结果尚未确认。请核对原回执。"}, nil
	}
	if err := c.current(ctx); err != nil {
		return nil, err
	}
	if write {
		approval := c.approved
		c.approved = nil
		if name == "submit_team_test_case_script" {
			details, err := c.submission(ctx, args)
			original := obj(approval["arguments"])
			if err != nil || details["script_sha256"] != original["script_sha256"] || details["target"] != original["target"] {
				return Object{"error": "原板卡或待提交的脚本不再匹配", "outcome": "not-issued"}, nil
			}
			args = picked(args, "case_code", "device_code", "guide_commit")
			args["script"], args["target"], args["board_sn"] = details["script"], details["target"], c.Board.Serial
		}
		if c.request != "" {
			args["request_id"] = c.request
		}
	}
	out, err := c.dispatch(ctx, name, args)
	if err != nil {
		var f *stationapi.Failure
		if write && !(errors.As(err, &f) && (f.Rejected || !f.Attempted)) {
			c.uncertain = true
			return Object{"error": "操作结果待核实，停止写入。请查原编号或用例库。", "request_id": c.request, "outcome": "unknown"}, nil
		}
		return Object{"error": limit(err.Error(), 240), "outcome": "not-issued"}, nil
	}
	if write && (out["state"] == "unknown" || out["state"] == "pending" || out["outcome"] == "unknown") {
		c.uncertain = true
	}
	return out, nil
}

func caseList(rows []Object) []Object {
	result := []Object{}
	for _, r := range rows {
		result = append(result, picked(r, "id", "kind", "target", "name", "revision", "title", "session", "desktop", "version", "custom", "timeout"))
	}
	return result
}

func (c *CaseWorkspace) dispatch(ctx context.Context, name string, m Object) (Object, error) {
	api, a := c.Session, c.Board
	var none stationapi.Attachment
	switch name {
	case "list_local_test_cases", "save_local_test_case":
		data, err := api.Case(ctx, none, name, m)
		if err != nil {
			return nil, err
		}
		if name == "list_local_test_cases" {
			return Object{"cases": caseList(objects(data["cases"]))}, nil
		}
		item := obj(data["case"])
		if str(item["id"]) == "" || number(item["revision"]) != number(m["revision"])+1 || m["case_id"] != nil && m["case_id"] != item["id"] || m["target"] != item["target"] || item["name"] != strings.TrimSpace(str(m["name"])) {
			return nil, errors.New("未确认本机用例编号和版本")
		}
		return picked(item, "id", "name", "kind", "target", "revision"), nil
	case "list_visual_cases", "save_visual_case":
		data, err := api.Visual(ctx, name, m)
		if err != nil {
			return nil, err
		}
		if name == "list_visual_cases" {
			return Object{"revision": data["revision"], "cases": caseList(objects(data["cases"]))}, nil
		}
		if str(data["id"]) == "" || number(data["version"]) != number(m["version"])+1 || m["case_id"] != nil && m["case_id"] != data["id"] || data["title"] != strings.TrimSpace(str(m["title"])) {
			return nil, errors.New("未确认图形用例编号和版本")
		}
		return picked(data, "id", "title", "version", "desktop"), nil
	case "run_test_plan":
		m["device"], m["connection_id"] = a.Key, a.Connection
		if m["action"] == "start" {
			if c.plan == nil || m["review"] != c.preview["review"] {
				return nil, errors.New("请先预检原计划")
			}
			m["plan"] = c.plan
			c.plan, c.preview = nil, nil
			return api.Case(ctx, a, name, m)
		}
		c.plan, c.preview = nil, nil
		p, err := stationapi.ParseCasePlan(m["plan"])
		if err != nil || p.WritesDisk() || m["action"] != "preview" {
			return nil, errors.New("请先提供只引用已保存脚本和图形步骤的计划")
		}
		for _, step := range p.Steps {
			if !slices.Contains([]string{"shell", "pc", "visual", "mixed", "check"}, step.Kind) || strings.HasPrefix(step.Stage, "team-") {
				return nil, errors.New("仅支持本机用例调试")
			}
		}
		out, err := api.Case(ctx, a, name, m)
		if err != nil {
			return nil, err
		}
		c.plan, c.preview = obj(m["plan"]), out
		return picked(out, "review", "steps", "writes_disk"), nil
	case "get_task":
		// Never send terminal contents, evidence images or private inputs
		// from the task archive back to the model.
		q := picked(m, "task_id", "request_id")
		q["until"], q["wait_seconds"] = "terminal", json.Number("12")
		data, err := api.GetTask(ctx, a, q)
		if err != nil {
			return nil, err
		}
		task := obj(data["task"])
		targets := objects(task["targets"])
		if task["kind"] != "case-plan" || str(task["id"]) == "" || m["task_id"] != nil && task["id"] != m["task_id"] || m["request_id"] != nil && task["request_id"] != m["request_id"] || len(targets) != 1 || targets[0]["serial"] != a.Serial || targets[0]["connection_id"] != a.Connection {
			return nil, errors.New("仅可核对当前板卡和原连接的测试计划")
		}
		out := picked(task, "state", "outcome", "cleanup_confirmed", "request_id", "kind")
		out["task_id"] = task["id"]
		steps := []Object{}
		for _, row := range objects(obj(task["result"])["report"]) {
			item := picked(row, "step", "kind", "state", "outcome", "case_id", "case_code", "task_id", "run_id", "mixed_id", "mixed_step", "stage", "dispatch_check", "completed_rounds", "total_rounds", "lease_released", "desktop_cleanup_confirmed", "session_handoff_confirmed", "exit_code")
			// Keep individual transport identities and outcomes, never their input or stdout.
			attempts := []Object{}
			for _, attempt := range objects(row["attempts"]) {
				attempts = append(attempts, picked(attempt, "channel", "status", "request_id", "task_id", "run_id", "outcome", "http_status", "exit_code", "matched", "switched_from"))
			}
			if len(attempts) > 0 {
				item["attempts"] = attempts
			}
			steps = append(steps, item)
		}
		out["report"] = steps
		return out, nil
	case "get_team_test_case_authoring":
		if m["view"] == "verification" && (str(m["verify_id"]) == "" || str(m["request_id"]) == "") {
			return nil, errors.New("请使用原脚本送验请求号和验证编号")
		}
		if m["view"] == "devices" {
			m["source"], m["query"] = "personal", a.Serial
		}
		data, err := api.Case(ctx, none, name, m)
		if err != nil {
			return nil, err
		}
		switch m["view"] {
		case "devices":
			for _, row := range objects(data["devices"]) {
				if row["board_sn"] == a.Serial {
					return Object{"device_code": row["code"], "state": row["state"], "pc_shell": row["pc_shell"], "available": row["available"]}, nil
				}
			}
			return nil, errors.New("请先将当前板卡接入 TitanX 个人设备")
		case "case":
			out := picked(data, "revision")
			out["has_draft"] = obj(data["draft"]) != nil
			out["case"] = picked(obj(data["case"]), "case_code", "case_id", "name", "execution_mode", "projects", "review_status", "is_automated", "automation_completed")
			return out, nil
		case "options":
			return picked(data, "levels", "domains", "modules", "case_types", "priorities", "projects"), nil
		case "verification":
			if data["verify_id"] != m["verify_id"] || data["case_code"] != m["case_code"] {
				return nil, errors.New("请按原用例和验证编号核对")
			}
			receipt := teamActionReceipt(data)
			receipt["request_id"] = m["request_id"]
			if receipt["status"] == "passed" && receipt["merge_status"] == "merged" && receipt["script_sync"] == "ready" {
				digest := str(receipt["submitted_sha256"])
				if len(digest) != 64 || receipt["published_sha256"] != digest {
					receipt["script_sync"] = "unknown"
				}
			}
			return receipt, nil
		case "guide":
			return Object{"commit": data["commit"], "guide": limit(str(data["guide"]), 4000)}, nil
		default:
			return teamActionReceipt(data), nil
		}
	case "create_team_test_case", "submit_team_test_case_review", "submit_team_test_case_script":
		out, err := api.Case(ctx, none, name, m)
		if err != nil {
			return nil, err
		}
		receipt := teamActionReceipt(out)
		if name == "submit_team_test_case_script" {
			if receipt["state"] == "accepted" && out["content_sha"] != caseScriptDigest(str(m["script"])) {
				return nil, errors.New("TitanX 脚本摘要未确认")
			}
			receipt["script_sha256"] = out["content_sha"]
		}
		return receipt, nil
	}
	return nil, fail(403, "本轮没有此用例权限")
}

func teamActionReceipt(data Object) Object {
	return picked(data, "action", "request_id", "state", "outcome", "case_code", "case_id", "revision", "review_id", "review_status", "verify_id", "status", "stage", "terminal", "merge_status", "merge_commit", "script_sync", "submitted_sha256", "published_sha256", "content_sha", "effective", "accepted", "ok")
}

func caseScriptDigest(script string) string {
	sum := sha256.Sum256([]byte(stationcases.NormalizeShellScript(script)))
	return hex.EncodeToString(sum[:])
}

func (c *CaseWorkspace) submission(ctx context.Context, m Object) (Object, error) {
	invalid := errors.New("待提交的脚本版本或个人设备不符")
	if c.current(ctx) != nil || !strings.HasPrefix(str(m["device_code"]), "pc-") {
		return nil, invalid
	}
	row, err := c.dispatch(ctx, "get_team_test_case_authoring", Object{"view": "devices"})
	if err != nil || row["device_code"] != m["device_code"] || row["available"] != true {
		return nil, invalid
	}
	lib, err := c.Session.Case(ctx, stationapi.Attachment{}, "list_local_test_cases", Object{})
	if err != nil {
		return nil, err
	}
	for _, item := range objects(lib["cases"]) {
		if item["id"] != m["case_id"] || number(item["revision"]) != number(m["revision"]) {
			continue
		}
		if item["kind"] != "shell" || !slices.Contains([]string{"pc", "board"}, str(item["target"])) ||
			item["target"] == "pc" && row["pc_shell"] != true || str(item["script"]) == "" {
			return nil, invalid
		}
		out := picked(item, "name", "script", "target")
		out["script_sha256"] = caseScriptDigest(str(item["script"]))
		return out, nil
	}
	return nil, invalid
}

// The owner sees exactly which saved scripts and definitions the plan will
// use. These bodies must never be added to model messages or the chat log.
func (c *CaseWorkspace) planDetails(ctx context.Context) ([]Object, error) {
	if err := c.current(ctx); err != nil {
		return nil, err
	}
	steps := objects(c.plan["steps"])
	if expanded := objects(c.preview["expanded_steps"]); len(expanded) > 0 {
		steps = expanded
	}
	invalid := errors.New("预检与已保存的用例不符")
	if len(steps) == 0 || len(steps) != len(objects(c.preview["steps"])) {
		return nil, invalid
	}
	var local, visual Object
	var err error
	details := []Object{}
	for i, s := range steps {
		if s["kind"] == "check" {
			continue
		}
		var row Object
		switch s["kind"] {
		case "visual":
			if visual == nil {
				visual, err = c.Session.Visual(ctx, "list_visual_cases", Object{})
				if err != nil {
					return nil, err
				}
			}
			if visual["revision"] != s["catalogue_revision"] || strings.HasPrefix(str(s["stage"]), "team-") {
				return nil, invalid
			}
			for _, item := range objects(visual["cases"]) {
				if item["id"] == s["case_id"] {
					row = picked(item, "id", "title", "steps", "step_pairs", "assertion", "desktop", "input_limits")
					break
				}
			}
		case "shell", "local", "pc":
			if local == nil {
				local, err = c.Session.Case(ctx, stationapi.Attachment{}, "list_local_test_cases", Object{})
				if err != nil {
					return nil, err
				}
			}
			for _, item := range objects(local["cases"]) {
				if item["kind"] == "shell" && item["id"] == s["case_id"] && number(item["revision"]) == number(s["case_revision"]) && (item["target"] == "pc") == (s["kind"] == "pc") {
					row = picked(item, "id", "target", "name", "revision", "timeout", "commands", "script", "prerequisite", "step_pairs")
					break
				}
			}
		}
		if row == nil {
			return nil, invalid
		}
		row["step"] = i + 1
		details = append(details, row)
	}
	return details, nil
}
