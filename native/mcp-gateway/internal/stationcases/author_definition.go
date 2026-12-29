package stationcases

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var (
	definitionPrefix   = regexp.MustCompile("^[A-Za-z0-9_-]{1,95}$")
	definitionSeq      = regexp.MustCompile("^[0-9]{4,}$")
	definitionRevision = regexp.MustCompile("^[a-f0-9]{64}$")
	changedDefinition  = &Error{409, "用例或草稿已变化，或无法核对当前版本。请重新读取用例再提交评审"}
)

// The platform can spend the usual ten-second read timeout on code
// allocation alone. Keep the longer deadline local to each single write.
func (p *Platform) authorWriter() *Platform {
	writer := *p
	writer.client.Timeout = 45 * time.Second
	return &writer
}

// authorDefinition uses only the personal MCP endpoint. The caller authorizes
// the owner and records the request before a write. Never replay a write here.
func (p *Platform) authorDefinition(ctx context.Context, action string, d object) (object, error) {
	if p == nil || p.token == "" {
		return nil, &Error{409, "请先配置 TitanX 个人 MCP 接入"}
	}
	switch action {
	case "options":
		out, err := p.definitionLabels(ctx)
		if err != nil {
			return nil, err
		}
		projects, err := p.personalPlanProjects(ctx)
		if err != nil {
			return nil, err
		}
		if err := p.withMCPSession(ctx, func(session *mcp.ClientSession) error {
			single, err := projectParameter(ctx, session, "createCase")
			if single {
				out["single_project"] = true
			}
			return err
		}); err != nil {
			return nil, err
		}
		out["projects"] = projects
		out["library_url"] = p.origin + "/case/caseinfo"
		out["verification_url"] = p.origin + "/case/aiscriptverify"
		return out, nil
	case "reviewers":
		users, err := p.definitionReviewers(ctx)
		if err != nil {
			return nil, err
		}
		return object{"reviewers": users}, nil
	case "case":
		snapshot, _, err := p.definitionByCode(ctx, str(d["case_code"]))
		return snapshot, err
	case "create":
		return p.createDefinition(ctx, d)
	case "update":
		return p.updateDefinition(ctx, d)
	case "submit_review":
		return p.sendDefinitionReview(ctx, d)
	case "self_review":
		return p.sendSelfReview(ctx, d)
	}
	return nil, &Error{400, "未知的团队用例操作"}
}

// The upstream Java DTOs and the browser count UTF-16 code units.
func definitionText(value string, max int) bool {
	if !utf8.ValidString(value) || strings.ContainsRune(value, 0) || strings.TrimSpace(value) == "" {
		return false
	}
	for _, r := range value {
		max -= utf16.RuneLen(r)
		if max < 0 {
			return false
		}
	}
	return true
}

func validDefinitionCode(code string) bool {
	return definitionText(code, 100) && code == strings.TrimSpace(code) && !strings.ContainsAny(code, "\r\n")
}

func definitionStrings(raw any) ([]string, error) {
	values, ok := raw.([]any)
	if !ok {
		return nil, invalid
	}
	out := make([]string, 0, len(values))
	for _, value := range values {
		s := str(value)
		if strings.TrimSpace(s) == "" || strings.ContainsRune(s, 0) {
			return nil, invalid
		}
		out = append(out, s)
	}
	return out, nil
}

func (p *Platform) definitionLabels(ctx context.Context) (object, error) {
	data, err := p.tool(ctx, "listCaseLabelDictionary", object{})
	if err != nil {
		return nil, err
	}
	out := object{}
	for field, key := range map[string]string{
		"levels": "levels", "domains": "functionalDomains", "case_types": "caseTypes", "priorities": "priorities",
	} {
		labels, err := definitionStrings(data[key])
		if err != nil {
			return nil, err
		}
		out[field] = labels
	}
	tree, ok := data["modules"].(object)
	if !ok {
		return nil, invalid
	}
	modules := make(map[string][]string, len(tree))
	for name, raw := range tree {
		values, err := definitionStrings(raw)
		if err != nil || strings.TrimSpace(name) == "" {
			return nil, invalid
		}
		modules[name] = values
	}
	out["modules"] = modules
	return out, nil
}

func (p *Platform) definitionReviewers(ctx context.Context) ([]object, error) {
	raw, err := p.call(ctx, "listReviewers", object{})
	if err != nil {
		return nil, err
	}
	users, err := objects(raw)
	if err != nil {
		return nil, err
	}
	for i, user := range users {
		name, email := str(user["username"]), str(user["email"])
		if name == "" && email == "" {
			return nil, invalid
		}
		users[i] = object{"username": name, "email": email}
	}
	return users, nil
}

func definitionID(id any) any {
	if number(id) > 1<<53-1 {
		return strconv.FormatInt(number(id), 10)
	}
	return id
}

func definitionFields(code string, data object, rawLabels any) (object, error) {
	labels, ok := rawLabels.(object)
	if !ok && rawLabels != nil || data["caseCode"] != code || number(data["caseId"]) < 1 || strings.TrimSpace(str(data["caseName"])) == "" {
		return nil, invalid
	}
	steps := []object{}
	if data["steps"] != nil {
		rows, err := objects(data["steps"])
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			steps = append(steps, object{"command": str(row["stepInfo"]), "expected": str(row["expectedResult"])})
		}
	}
	projects := []string{}
	if labels["projects"] != nil {
		var err error
		if projects, err = definitionStrings(labels["projects"]); err != nil {
			return nil, err
		}
	}
	deviceLabels := []string{}
	if labels["deviceLabels"] != nil {
		var err error
		if deviceLabels, err = definitionStrings(labels["deviceLabels"]); err != nil {
			return nil, invalid
		}
	}
	status := number(data["reviewStatus"])
	if status < 0 || status > 3 {
		return nil, invalid
	}
	return object{
		"case_id": definitionID(data["caseId"]), "case_code": code, "name": data["caseName"], "owner": str(data["ownerName"]),
		"execution_mode": str(data["executionMode"]), "prerequisite": str(data["testPreCondition"]), "steps": steps,
		"test_environment": str(data["testEnvDesc"]), "remark": str(data["remark"]),
		"special_firmware": data["dependsOnSpecialFirmware"] == true, "device_labels": deviceLabels,
		"level": str(labels["level"]), "domain": str(labels["functionalDomain"]), "case_type": str(labels["caseType"]),
		"module": str(labels["systemModule1"]), "submodule": str(labels["systemModule2"]), "priority": str(labels["priorityLevel"]),
		"projects": projects, "review_status": status, "review_comment": str(data["reviewComment"]),
		"is_automated": data["isAutomated"] == true, "automation_completed": data["isAutomationCompleted"] == true,
	}, nil
}

func (p *Platform) definitionByCode(ctx context.Context, code string) (object, selfReviewGate, error) {
	if !validDefinitionCode(code) {
		return nil, selfReviewGate{}, &Error{400, "请填写完整用例编号"}
	}
	raw, err := p.tool(ctx, "getCase", object{"caseCode": code})
	if err != nil {
		return nil, selfReviewGate{}, err
	}
	return p.definitionSnapshot(ctx, code, raw)
}

// The editor displays project names, while personal plans consume codes.
// Resolve each snapshot separately, without changing the raw revision or
// using the draft as a fallback for a missing active project.
func (p *Platform) snapshotFields(ctx context.Context, code string, data object, rawLabels any) (object, error) {
	item, err := definitionFields(code, data, rawLabels)
	labels, _ := rawLabels.(object)
	if _, single := labels["project"]; !single || err != nil {
		return item, err
	}
	resolved := object{}
	if err := p.personalPlanLabels(ctx, object{"caseLabels": labels}, resolved); err != nil {
		return nil, err
	}
	projects, _ := resolved["projects"].([]object)
	if resolved["projects_explicit"] != true || len(projects) != 1 {
		return nil, &Error{409, "无法核对该用例的启用项目，请检查项目目录"}
	}
	item["projects"] = []string{str(projects[0]["name"])}
	item["project"] = projects[0]["code"]
	return item, nil
}

func (p *Platform) definitionSnapshot(ctx context.Context, code string, raw object) (object, selfReviewGate, error) {
	main, _ := raw["caseInfo"].(object)
	item, err := p.snapshotFields(ctx, code, main, raw["caseLabels"])
	if err != nil {
		return nil, selfReviewGate{}, err
	}
	out := object{"case": item}
	// TitanX snapshots an outstanding draft before considering the main row.
	// Never submit a review of a different draft than the one displayed.
	if raw["pendingDraft"] != nil || main["hasDraft"] == true || raw["pendingDraftLabels"] != nil {
		draft, _ := raw["pendingDraft"].(object)
		entry, err := p.snapshotFields(ctx, code, draft, raw["pendingDraftLabels"])
		if err != nil || entry["case_id"] != item["case_id"] {
			return nil, selfReviewGate{}, invalid
		}
		out["draft"] = entry
	}
	gate := selfReviewAccess(raw["selfReview"], item["review_status"].(int64), out["draft"] != nil)
	access := object{"available": gate.denied == nil}
	if gate.denied != nil {
		access["reason"] = gate.denied.Message
	}
	out["self_review"] = access
	// Preserve earlier revisions when self-review is unavailable. Bind the
	// station revision to both snapshots and the server's private version
	// without accepting that version from a browser or an agent.
	parts := []any{main, raw["caseLabels"], raw["pendingDraft"], raw["pendingDraftLabels"]}
	if gate.denied == nil {
		parts = append(parts, gate.revision)
	}
	payload, err := json.Marshal(parts)
	if err != nil {
		return nil, selfReviewGate{}, invalid
	}
	out["revision"] = fmt.Sprintf("%x", sha256.Sum256(payload))
	return out, gate, nil
}

func definitionSteps(raw any) ([]object, error) {
	rows, ok := raw.([]object)
	if !ok {
		rows, _ = objects(raw)
	}
	if len(rows) == 0 {
		return nil, &Error{400, "请至少填写一步操作和预期结果"}
	}
	out := make([]object, len(rows))
	for i, row := range rows {
		cmd, expected := str(row["command"]), str(row["expected"])
		if len(row) != 2 || strings.TrimSpace(cmd) == "" || strings.TrimSpace(expected) == "" ||
			strings.ContainsRune(cmd, 0) || strings.ContainsRune(expected, 0) {
			return nil, &Error{400, fmt.Sprintf("请填写第 %d 步的操作和预期结果", i+1)}
		}
		out[i] = object{"stepInfo": cmd, "expectedResult": expected}
	}
	return out, nil
}

func (p *Platform) definitionProjectCodes(ctx context.Context, raw any) ([]string, error) {
	keys, err := definitionStrings(raw)
	if err != nil {
		return nil, &Error{400, "请提供项目标识或项目名称列表"}
	}
	if len(keys) == 0 {
		return keys, nil
	}
	projects, err := p.personalPlanProjects(ctx)
	if err != nil {
		return nil, &Error{409, "无法核对项目，尚未创建用例。请重新读取项目列表"}
	}
	for i, key := range keys {
		code, err := uniqueProjectCode(projects, key)
		if err != nil {
			return nil, err
		}
		if code == "" || slices.Contains(keys[:i], code) {
			return nil, &Error{409, "项目不可用或重复，请重新选择"}
		}
		keys[i] = code
	}
	return keys, nil
}

func (p *Platform) createDefinition(ctx context.Context, d object) (object, error) {
	prefix := str(d["code_prefix"])
	name := strings.TrimSpace(str(d["name"]))
	mode := str(d["execution_mode"])
	if !definitionPrefix.MatchString(prefix) || strings.TrimRight(prefix, "_") == "" || !definitionText(name, 200) || mode != "script" && mode != "ai_visual" {
		return nil, &Error{400, "请核对编号前缀、用例名称和执行方式"}
	}
	prefix = strings.ToUpper(strings.TrimRight(prefix, "_"))
	pre, ok := d["prerequisite"].(string)
	if !ok && d["prerequisite"] != nil || (mode == "ai_visual" || pre != "") && !definitionText(pre, 500) {
		return nil, &Error{400, "前置条件最多 500 字，图形用例须写明前置条件"}
	}
	steps, err := definitionSteps(d["steps"])
	if err != nil {
		return nil, err
	}
	args := object{
		"codePrefix": prefix, "caseName": name, "executionMode": mode, "steps": steps,
		"isAutomated": true, "isAutomationCompleted": mode == "ai_visual",
	}
	if pre != "" {
		args["testPreCondition"] = pre
	}
	dict, err := p.definitionLabels(ctx)
	if err != nil {
		return nil, &Error{409, "无法核对标签，尚未创建用例。请重新读取 TitanX 标签"}
	}
	for _, field := range []struct{ key, dest, options string }{
		{"level", "level", "levels"}, {"domain", "domain", "domains"},
		{"case_type", "caseType", "case_types"}, {"priority", "priority", "priorities"},
	} {
		value := str(d[field.key])
		if (field.key == "case_type" || field.key == "priority") && (d[field.key] == nil || d[field.key] == "") {
			continue
		}
		if !slices.Contains(dict[field.options].([]string), value) {
			return nil, &Error{400, "请从当前 TitanX 字典选择层级、功能域、用例类型和优先级"}
		}
		args[field.dest] = value
	}
	module, sub := str(d["module"]), str(d["submodule"])
	if !slices.Contains(dict["modules"].(map[string][]string)[module], sub) {
		return nil, &Error{400, "请从所选一级模块中选择二级模块"}
	}
	args["systemModule1"], args["systemModule2"] = module, sub
	if d["projects"] != nil {
		codes, err := p.definitionProjectCodes(ctx, d["projects"])
		if err != nil {
			return nil, err
		}
		args["projects"] = codes
	}
	projects, _ := args["projects"].([]string)
	if err := p.checkDefinitionScope(prefix, pre, projects, mode == "ai_visual"); err != nil {
		return nil, err
	}
	result, err := p.writeDefinition(ctx, "createCase", args, false)
	if err != nil {
		return nil, err
	}
	if result["success"] == false && result["caseId"] == nil && result["caseCode"] == nil {
		return nil, &Error{409, "TitanX 未接受用例，请核对创建权限、标签和用例内容"}
	}
	code := str(result["caseCode"])
	if result["success"] != true || number(result["caseId"]) < 1 || len(code) > 100 || !allocatedCode(code, prefix, str(args["project"])) {
		return nil, invalid
	}
	// A committed definition can be effective immediately. Older servers
	// don't report this policy. Preserve the case number in either case.
	out := object{"case_id": definitionID(result["caseId"]), "case_code": code, "message": "用例已创建，请按用例编号查询评审状态"}
	if effective, known := result["effective"].(bool); known {
		out["effective"] = effective
		out["message"] = "用例已创建，等待提交评审"
		if effective {
			out["message"] = "用例已生效，无需送审"
			if mode == "script" {
				out["message"] = "用例已生效，无需送审。脚本仍需单独验证"
			}
		}
	}
	return out, nil
}

func (p *Platform) sendDefinitionReview(ctx context.Context, d object) (object, error) {
	code, title, revision := str(d["case_code"]), strings.TrimSpace(str(d["review_name"])), str(d["revision"])
	remark, ok := d["remark"].(string)
	if !validDefinitionCode(code) || !definitionText(title, 100) || !definitionRevision.MatchString(revision) ||
		!ok && d["remark"] != nil || remark != "" && !definitionText(remark, 1024) {
		return nil, &Error{400, "请核对用例编号、版本、评审名称和备注"}
	}
	names, err := definitionStrings(d["reviewers"])
	if err != nil || len(names) == 0 {
		return nil, &Error{400, "请指定至少一位评审人"}
	}
	users, err := p.definitionReviewers(ctx)
	if err != nil {
		return nil, &Error{409, "无法核对评审人，尚未提交评审"}
	}
	for _, key := range names {
		field := "username"
		if strings.Contains(key, "@") {
			field = "email"
		}
		count := 0
		for _, user := range users {
			if strings.EqualFold(str(user[field]), key) {
				count++
			}
		}
		if count != 1 {
			return nil, &Error{409, "评审人不存在或重名，请从当前列表选择，重名请填写邮箱"}
		}
	}
	snapshot, _, err := p.definitionByCode(ctx, code)
	if err != nil || snapshot["revision"] != revision {
		return nil, changedDefinition
	}
	status := snapshot["case"].(object)["review_status"]
	if status == int64(1) || status == int64(2) && snapshot["draft"] == nil {
		return nil, &Error{409, "用例正在评审，或已通过且没有新草稿，无需再次送审"}
	}
	args := object{"reviewName": title, "caseCodes": []string{code}, "reviewerNames": names}
	if remark != "" {
		args["remark"] = remark
	}
	id, err := p.authorWriter().call(ctx, "submitCaseReview", args)
	if err != nil {
		return nil, err
	}
	if number(id) < 1 {
		return nil, invalid
	}
	reviewID := strconv.FormatInt(number(id), 10)
	return object{"case_code": code, "review_id": reviewID, "review_url": p.reviewURL(code, reviewID)}, nil
}

func (p *Platform) reviewURL(code, id string) string {
	return p.origin + "/case/casereview/review/" + id + "?caseCode=" + url.QueryEscape(code)
}
