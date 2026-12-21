package stationcases

import (
	"context"
	"crypto/sha256"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

var (
	scriptVerificationID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	scriptRevision       = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)
)

func (p *Platform) verifyDevices(ctx context.Context, w Workbench, d object, serial string) (object, error) {
	if serial != "" && d["source"] != nil && d["source"] != "personal" {
		return nil, &Error{403, "单板维护者只能选择授权的个人板"}
	}
	page := int64(1)
	if v, ok := d["page"]; ok {
		page = positive(fmt.Sprint(v), 6)
	}
	query, ok := d["query"].(string)
	if page == 0 || !ok && d["query"] != nil || utf8.RuneCountInString(query) > 200 {
		return nil, &Error{400, "验证设备查询参数无效"}
	}
	if serial != "" || d["source"] == "personal" {
		return p.personalVerifyDevices(ctx, w, strings.TrimSpace(query), page, 20, serial)
	}
	if _, supplied := d["source"]; supplied && d["source"] != "room" {
		return nil, invalidAuthorInput
	}
	return p.roomDevices(ctx, strings.TrimSpace(query), page, 20)
}

// Use the platform MCP tools for all operations, including validation.
// Delegated submissions pass the per-board checks in ByDebugger first.
// Submission starts a real verification and can cause an automatic merge.
func (p *Platform) authorScript(ctx context.Context, w Workbench, action string, d object) (object, error) {
	if p == nil || p.token == "" {
		return nil, &Error{409, "请先配置 TitanX 个人 MCP 接入"}
	}
	switch action {
	case "guide":
		return p.shellGuide(ctx)
	case "devices":
		return p.verifyDevices(ctx, w, d, "")
	}
	code := str(d["case_code"])
	if !validDefinitionCode(code) {
		return nil, &Error{400, "请提供 TitanX 用例编号"}
	}
	switch action {
	case "script":
		return p.currentScript(ctx, code)
	case "submit_script":
		return p.submitScript(ctx, w, code, d)
	case "verification":
		id := str(d["verify_id"])
		if _, supplied := d["verify_id"]; supplied && !scriptVerificationID.MatchString(id) {
			return nil, &Error{400, "请提供原验证编号，或省略此字段查看该用例最近一次验证"}
		}
		return p.scriptVerification(ctx, code, id)
	}
	return nil, &Error{400, "不支持的脚本操作"}
}

func (p *Platform) shellGuide(ctx context.Context) (object, error) {
	row, err := p.tool(ctx, "readCaseShellGuide", object{})
	if err != nil {
		return nil, err
	}
	guide := str(row["guide"])
	if row["available"] != true || strings.TrimSpace(guide) == "" || !scriptRevision.MatchString(str(row["commit"])) {
		return nil, &Error{502, "暂时无法读取 TitanX 脚本规范或版本"}
	}
	return object{"guide": guide, "commit": row["commit"]}, nil
}

func (p *Platform) currentScript(ctx context.Context, code string) (object, error) {
	row, err := p.tool(ctx, "getCaseScript", object{"caseCode": code})
	if err != nil {
		return nil, err
	}
	found, ok := row["found"].(bool)
	if !ok || row["caseCode"] != code {
		return nil, invalid
	}
	if !found {
		return object{"case_code": code, "found": false, "message": str(row["message"])}, nil
	}
	content := str(row["content"])
	if content == "" || row["engine"] != "shell" && row["engine"] != "titan" ||
		row["contentSha"] != fmt.Sprintf("%x", sha256.Sum256([]byte(content))) {
		return nil, invalid
	}
	target := "unverified"
	if row["engine"] == "shell" {
		target = shellTarget(content)
	}
	return object{"case_code": code, "found": true, "engine": row["engine"], "content": content,
		"content_sha": row["contentSha"], "commit": str(row["commit"]), "target": target}, nil
}

// PCScript re-reads the published script and requires the approved host
// revision. A changed script, a board target or a legacy engine cannot run.
func (p *Platform) PCScript(ctx context.Context, code, digest string) (string, error) {
	if p == nil || p.token == "" || !validDefinitionCode(code) || len(digest) != 64 {
		return "", invalidAuthorInput
	}
	script, err := p.authorResponse(p.currentScript(ctx, code))
	if err != nil {
		return "", err
	}
	if script["target"] != "pc" || script["content_sha"] != digest {
		return "", &Error{409, "上位机脚本已更改或不可用，请重新核对主分支内容"}
	}
	return str(script["content"]), nil
}

func (p *Platform) roomDevices(ctx context.Context, query string, page, size int64) (object, error) {
	args := object{"pageNo": page, "pageSize": size}
	if query != "" {
		args["deviceCode"] = query
	}
	data, err := p.tool(ctx, "listRoomDevices", args)
	if err != nil {
		return nil, err
	}
	rows, err := objects(data["list"])
	if err != nil || int64(len(rows)) > size || number(data["pageNo"]) != page || number(data["total"]) < int64(len(rows)) {
		return nil, invalid
	}
	devices := []object{}
	seen := map[string]bool{}
	for _, row := range rows {
		code := str(row["code"])
		if code == "" || seen[code] || code != strings.TrimSpace(code) {
			return nil, invalid
		}
		seen[code] = true
		mine := row["claimedByMe"] == true
		available := code != "auto" && row["state"] == "idle" && (row["claimedBy"] == nil || mine)
		devices = append(devices, object{"code": code, "name": str(row["name"]), "chip": str(row["chip"]),
			"board_model": str(row["boardModel"]), "state": str(row["state"]), "claimed_by_me": mine, "available": available})
	}
	return object{"source": "room", "devices": devices, "page": page, "page_size": size, "total": data["total"]}, nil
}

func (p *Platform) verifyRoomDevice(ctx context.Context, code string) error {
	// deviceCode is a fuzzy filter. Never select the first match or fall
	// back to the scheduler if the requested board is missing or busy.
	for page := int64(1); ; page++ {
		reply, err := p.roomDevices(ctx, code, page, 100)
		if err != nil {
			return &Error{409, "无法核对机房设备，未提交脚本。请刷新设备列表"}
		}
		for _, device := range reply["devices"].([]object) {
			if device["code"] == code {
				if device["available"] != true {
					return &Error{409, "所选机房设备不可用或已被占用，未提交脚本"}
				}
				return nil
			}
		}
		if number(reply["total"]) <= page*100 {
			break
		}
		if page >= 20 {
			return &Error{409, "机房设备匹配过多，无法核对指定设备，未提交脚本"}
		}
	}
	return &Error{409, "未找到指定的机房设备，请核对设备编号或切换到个人设备"}
}

// NormalizeShellScript matches the bytes TitanX stores and hashes. Preserve
// quoted text, heredocs and trailing spaces. Input must already use LF.
func NormalizeShellScript(content string) string {
	return strings.TrimRight(content, "\n") + "\n"
}

func (p *Platform) submitScript(ctx context.Context, w Workbench, code string, d object) (object, error) {
	device := str(d["device_code"])
	if !definitionText(device, 200) || device != strings.TrimSpace(device) || strings.ContainsAny(device, "\r\n") {
		return nil, &Error{400, "请选择验证设备，或明确选择机房自动调度"}
	}
	serial, supplied := d["board_sn"]
	personal := strings.HasPrefix(device, "pc-") && strings.Contains(device, ":")
	if personal != supplied || personal && (!slotPattern.MatchString(device) || !definitionText(str(serial), 128)) {
		return nil, &Error{400, "仅个人设备需同时提供节点槽位编号和本机板卡序列号"}
	}
	content := str(d["script"])
	normalized := NormalizeShellScript(content)
	if !utf8.ValidString(content) || len(content) > 60*1024 || len(normalized) > 60*1024 ||
		strings.ContainsAny(content, "\x00\r") || !strings.HasPrefix(content, "#!/bin/sh\n") ||
		!strings.Contains(content, "##CASE_RESULT##") {
		return nil, &Error{400, "请使用 LF 换行，首行写 #!/bin/sh，输出 ##CASE_RESULT## 结果标记，脚本上限为 60 KiB"}
	}
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(normalized)))
	if d["target"] != shellTarget(normalized) {
		return nil, &Error{400, "执行位置与脚本头不一致。上位机脚本须在前 20 行声明 # @case.target pc"}
	}
	if !scriptRevision.MatchString(str(d["guide_commit"])) {
		return nil, &Error{400, "请先读取 TitanX 脚本规范并提供其版本"}
	}
	guide, err := p.shellGuide(ctx)
	if err != nil || guide["commit"] != d["guide_commit"] {
		return nil, &Error{409, "未能确认脚本规范版本，未提交脚本。请重新读取规范"}
	}
	detail, err := p.tool(ctx, "getCase", object{"caseCode": code})
	active, _ := detail["caseInfo"].(object)
	if err != nil || active["caseCode"] != code || active["executionMode"] != "script" {
		return nil, &Error{409, "未能确认该编号对应脚本用例，未提交脚本。请核对用例和执行方式"}
	}
	args := object{"caseCode": code, "scriptContent": content}
	if device != "auto" {
		if personal {
			err = p.verifyPersonalDevice(ctx, w, device, str(serial), d["target"] == "pc")
		} else {
			err = p.verifyRoomDevice(ctx, device)
		}
		if err != nil {
			return nil, err
		}
		args["deviceCode"] = device
	}
	// The platform may take over ten seconds to allocate a board. Never
	// issue a second write on timeout, even for the same case and script.
	row, err := p.authorWriter().tool(ctx, "submitCaseScript", args)
	if err != nil {
		return nil, err
	}
	if row["accepted"] == false && row["verifyId"] == nil {
		return nil, &Error{409, scriptRejection(str(row["message"]))}
	}
	if row["accepted"] != true || row["caseCode"] != code || row["engine"] != "shell" ||
		!scriptVerificationID.MatchString(str(row["verifyId"])) || row["contentSha"] != digest || !validScriptStatus(str(row["status"])) {
		return nil, invalid
	}
	return object{"accepted": true, "case_code": code, "verify_id": row["verifyId"], "status": row["status"],
		"content_sha": digest, "message": "已提交真机验证，请按验证编号分别核对验证和合入结果"}, nil
}

// A platform diagnostic can contain lint output with the submitted source.
// Report an actionable reason without replaying the script into a receipt.
func scriptRejection(message string) string {
	switch {
	case strings.Contains(message, "负责人"):
		return "请由用例负责人提交脚本"
	case strings.Contains(message, "titan 脚本"):
		return "已有 titan 脚本，请在 TitanX 平台处理"
	case strings.Contains(message, "执行位置"):
		return "无法更改已有脚本的执行位置，请核对原脚本"
	case strings.Contains(message, "验证正在进行"), strings.Contains(message, "正在合入"):
		return "该用例已有验证或合入任务，请先查询原任务"
	case strings.Contains(message, "设备"), strings.Contains(message, "调度"):
		return "验证设备不可用，请核对设备状态和占用"
	case strings.Contains(message, "已保存"):
		return "脚本已保存，但未能发起验证，请先在 TitanX 核对原提交"
	default:
		return "TitanX 未接受脚本，请核对平台脚本规范、语法和用例权限"
	}
}

func validScriptStatus(status string) bool {
	switch status {
	case "queued", "running", "passed", "failed", "error":
		return true
	}
	return false
}

func (p *Platform) scriptVerification(ctx context.Context, code, id string) (object, error) {
	args := object{"caseCode": code}
	if id != "" {
		args["verifyId"] = id
	}
	row, err := p.tool(ctx, "getCaseScriptVerifyResult", args)
	if err != nil {
		return nil, err
	}
	// The server looks up verifyId before caseCode. Check both on the
	// receipt, and never substitute the latest run for an explicit ID.
	status, actual := str(row["status"]), str(row["verifyId"])
	terminal := status == "passed" || status == "failed" || status == "error"
	noRun := id == "" && row["verifyId"] == nil && status == "error"
	if row["caseCode"] != code || !validScriptStatus(status) || row["terminal"] != terminal ||
		!noRun && !scriptVerificationID.MatchString(actual) || id != "" && id != actual {
		return nil, invalid
	}
	return object{"case_code": code, "verify_id": row["verifyId"], "status": status, "stage": str(row["stage"]),
		"device_id": str(row["deviceId"]), "runner": str(row["runner"]), "verification_error": str(row["errorMsg"]),
		"output": str(row["titanOutput"]), "terminal": terminal, "engine": str(row["engine"]),
		"merge_status": str(row["mergeStatus"]), "merge_commit": str(row["mergeCommit"]), "merge_error": str(row["mergeError"])}, nil
}
