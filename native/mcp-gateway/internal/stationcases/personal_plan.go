package stationcases

import (
	"context"
	"fmt"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationshell"
	"decklab/mcp-gateway/internal/teamrounds"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Link only to the configured site, never to a URL supplied by a case or
// an AI response. The browser uses its own platform login to view evidence.
func (p *Platform) ReceiptPlanURL(result object) string {
	id := number(result["platform_task_id"])
	if id <= 0 || result["platform_origin"] != p.fingerprint || result["personal"] != true {
		return ""
	}
	return p.planURL(id)
}

func (p *Platform) VisualPlanURL(result object) string {
	if result["execution_mode"] != "ai_visual" {
		return ""
	}
	return p.ReceiptPlanURL(result)
}

func (p *Platform) planURL(id int64) string {
	return fmt.Sprintf("%s/task/taskdetail?id=%d", p.origin, id)
}

func (plan Plan) validPersonalRounds() bool {
	return plan.Rounds > 0 && (plan.Rounds <= teamrounds.StandardLimit || plan.Rounds <= teamrounds.ScriptLimit && plan.ScriptSHA256 != "" && plan.VisualSHA256 == "")
}

// A plan always names exactly one personal device. An empty deviceCodes
// array would authorize the scheduler to pick another board.
func (p *Platform) Create(ctx context.Context, plan *Plan) (int64, error) {
	if plan == nil || !slotPattern.MatchString(plan.Code) || !plan.validPersonalRounds() || plan.Project == "Debian" && debianModel(plan.boardModel) == "" {
		return 0, badPlan
	}
	cases := []object{{"caseCode": plan.CaseCode, "times": plan.Rounds}}
	if plan.Batch != nil {
		if !plan.batchMatches(false) {
			return 0, badPlan
		}
		cases = nil
		for _, m := range plan.Batch.Cases {
			cases = append(cases, object{"caseCode": m.Code, "times": m.Total})
		}
	} else if plan.CaseCode == "" {
		return 0, badPlan
	}
	args := object{
		"name": plan.Name, "deviceCodes": []string{plan.Code}, "cases": cases,
		"restartDeviceBeforeTest": false, "autoCommitBug": false, "timeoutMinutes": PlanTimeoutMinutes}
	if plan.Project != "" {
		if !planProjectCode.MatchString(plan.Project) {
			return 0, badPlan
		}
		args["project"] = plan.Project
	}
	var row object
	e := p.withMCPSession(ctx, func(session *mcp.ClientSession) error {
		chip, err := plan.draftChip(ctx, session)
		if err != nil {
			return err
		}
		if chip != "" {
			args["chip"] = chip
		}
		plan.requestedChip = chip
		value, err := callInSession(ctx, session, "createTestPlan", args)
		if err != nil {
			return err
		}
		row, _ = value.(object)
		return nil
	})
	if e != nil {
		return 0, e
	}
	if row["success"] != true || number(row["taskId"]) <= 0 || row["name"] != plan.Name || number(row["caseCount"]) != int64(len(cases)) {
		return 0, badPlan
	}
	return number(row["taskId"]), nil
}

func (p *Platform) overview(ctx context.Context, id int64) (object, error) {
	row, e := p.tool(ctx, "getTaskOverview", object{"taskId": id})
	if e != nil {
		return nil, e
	}
	status := int(number(row["status"]))
	if number(row["taskId"]) != id || status != 0 && status != 1 && status != -1 && !Terminal(status) {
		return nil, ErrPlanState
	}
	return row, nil
}

// Personal case steps never authorize an image. TitanX has used both a
// scalar URL and ordered image lists. Check every representation, including
// on recovery, so an empty legacy field cannot mask a new flash sequence.
func caseOnlyConfig(cfg object) bool {
	if cfg["imageUrl"] != nil && cfg["imageUrl"] != "" ||
		cfg["versionId"] != nil || cfg["versionName"] != nil && cfg["versionName"] != "" {
		return false
	}
	for _, key := range []string{"images", "imageUrls", "imageOverrides"} {
		if cfg[key] != nil {
			if list, ok := cfg[key].([]any); !ok || len(list) != 0 {
				return false
			}
		}
	}
	return true
}

func (plan Plan) overviewCases(row object, count int) ([]object, error) {
	cfg, _ := row["config"].(object)
	if plan.Project != "" && cfg["projectCode"] != plan.Project {
		return nil, &Error{409, "TitanX 计划项目与本次选择不一致，请核对原计划"}
	}
	if plan.boardModel != "" {
		if plan.requestedChip != "" && cfg["chip"] != plan.requestedChip ||
			cfg["chip"] != nil && cfg["chip"] != "" && cfg["chip"] != "SPACEMIT-"+BoardChip(plan.boardModel) ||
			cfg["boardModel"] != nil && cfg["boardModel"] != "" && cfg["boardModel"] != debianModel(plan.boardModel) {
			return nil, &Error{409, "TitanX 计划的芯片或板型与本次设备不一致，请核对原计划"}
		}
	}
	devices, _ := cfg["deviceCodes"].([]any)
	cases, e := objects(row["cases"])
	if e != nil || number(row["taskId"]) != plan.ID || row["taskName"] != plan.Name ||
		len(devices) != 1 || devices[0] != plan.Code || number(row["caseTotal"]) != int64(count) || len(cases) != count ||
		!caseOnlyConfig(cfg) || !caseOnlyConfig(row) || cfg["scheduleMode"] != nil && cfg["scheduleMode"] != "指定设备" ||
		cfg["restartDeviceBeforeTest"] != false || cfg["autoCommitBug"] != false {
		return nil, badPlan
	}
	return cases, nil
}

func (plan Plan) checkOverview(row object) (int64, error) {
	cases, err := plan.overviewCases(row, 1)
	if err != nil {
		return 0, err
	}
	if plan.CaseCode == "" || cases[0]["caseCode"] != plan.CaseCode || number(cases[0]["times"]) != int64(plan.Rounds) ||
		number(cases[0]["caseOnlyId"]) <= 0 {
		return 0, badPlan
	}
	return number(cases[0]["caseOnlyId"]), nil
}

func (p *Platform) Verify(ctx context.Context, plan Plan, recovering bool) (int64, int, error) {
	row, e := p.overview(ctx, plan.ID)
	if e != nil {
		return 0, 0, e
	}
	status := int(number(row["status"]))
	if recovering && !Terminal(status) || !recovering && (status != 0 || number(row["jobTotal"]) != 0) {
		return 0, 0, badPlan
	}
	if plan.Batch != nil {
		if e := p.verifyBatch(ctx, plan, row, recovering); e != nil {
			return 0, 0, e
		}
		return 0, status, nil
	}
	remote, e := plan.checkOverview(row)
	if e != nil {
		return 0, 0, e
	}
	config, _ := row["config"].(object)
	if e := checkPlanTimeout(config, recovering); e != nil {
		return 0, 0, e
	}
	if !recovering {
		item, e := p.personalDetail(ctx, plan.CaseID, plan.CaseCode)
		if e != nil {
			return 0, 0, e
		}
		if item["runnable"] != true {
			return 0, 0, badPlan
		}
		if err := plan.CheckProject(item); err != nil {
			return 0, 0, err
		}
		if plan.VisualSHA256 != "" {
			if plan.ScriptSHA256 != "" || item["execution_mode"] != "ai_visual" || item["visual_sha256"] != plan.VisualSHA256 {
				return 0, 0, &Error{409, "图形用例已更改，计划未启动。请重新查看用例步骤和预期结果"}
			}
		} else if plan.ScriptSHA256 == "" || item["execution_mode"] != "script" || item["script_sha256"] != plan.ScriptSHA256 {
			return 0, 0, badPlan
		}
	}
	return remote, status, nil
}

func (p *Platform) Start(ctx context.Context, id int64) error {
	reply, e := p.tool(ctx, "startTestPlan", object{"taskId": id})
	if e == nil && reply["success"] == true && number(reply["taskId"]) == id {
		return nil
	}
	// Never resend startTestPlan, even when the connection died before the ack.
	if status, err := p.State(ctx, id); err == nil && (status == 1 || Terminal(status)) {
		return nil
	}
	if e != nil {
		return e
	}
	return badPlan
}

func singlePersonalJob(row object, code string) (object, error) {
	jobs, err := objects(row["jobs"])
	if err != nil || number(row["jobTotal"]) != 1 || len(jobs) != 1 || jobs[0]["deviceCode"] != code ||
		!jobID.MatchString(str(jobs[0]["jobId"])) {
		return nil, badPlan
	}
	return jobs[0], nil
}

// MatchesPCJob checks the dispatched job against the original running plan.
// An Edge job ID alone does not establish its board or plan membership.
func (p *Platform) MatchesPCJob(ctx context.Context, planID int64, job string, m *Mapping) error {
	if p == nil || p.token == "" || planID <= 0 || !jobID.MatchString(job) || m == nil || m.serial == "" || m.Code != m.Device || !slotPattern.MatchString(m.Code) {
		return badPlan
	}
	row, err := p.overview(ctx, planID)
	if err != nil {
		return err
	}
	cfg, _ := row["config"].(object)
	devices, _ := cfg["deviceCodes"].([]any)
	selected, err := singlePersonalJob(row, m.Code)
	state := number(selected["status"])
	if err != nil || number(row["status"]) != 1 || len(devices) != 1 || devices[0] != m.Code ||
		selected["jobId"] != job || state != 0 && state != 1 {
		return badPlan
	}
	return nil
}

func (plan Plan) personalJob(row object, remote int64) (string, object, error) {
	id, e := plan.checkOverview(row)
	selected, err := singlePersonalJob(row, plan.Code)
	if e != nil || err != nil || id != remote {
		return "", nil, badPlan
	}
	items, e := objects(selected["cases"])
	if e != nil || len(items) != 1 || items[0]["caseCode"] != plan.CaseCode ||
		number(items[0]["caseOnlyId"]) != remote || number(items[0]["times"]) != int64(plan.Rounds) {
		return "", nil, badPlan
	}
	return str(selected["jobId"]), items[0], nil
}

func (p *Platform) personalRecords(ctx context.Context, plan Plan, remote int64, status int) ([]object, bool, error) {
	row, e := p.overview(ctx, plan.ID)
	if e != nil {
		return nil, false, e
	}
	job, item, e := plan.personalJob(row, remote)
	if e != nil || number(row["status"]) != int64(status) || !plan.validPersonalRounds() {
		return nil, false, badPlan
	}
	jobs, _ := objects(row["jobs"])
	return p.itemRecords(ctx, plan, remote, job, item, number(jobs[0]["status"]), status == 2 && row["isPass"] == true)
}

func (p *Platform) itemRecords(ctx context.Context, plan Plan, remote int64, job string, item object, jobState int64, passed bool) ([]object, bool, error) {
	failed, ok := item["failedRounds"].([]any)
	total := number(item["totalRounds"])
	if !ok || total < 0 || total > int64(plan.Rounds) || int64(len(failed)) > total {
		return nil, false, invalid
	}
	// The overview aggregates all statuses (including NT and cancelled). It
	// identifies failed rounds only. Never turn an unlisted round into a pass
	// solely because it is missing from failedRounds.
	state := "uncertain"
	if passed && jobState == 2 && number(item["status"]) == 3 && total == int64(plan.Rounds) && len(failed) == 0 {
		state = "passed"
	}
	rounds := make([]object, plan.Rounds)
	for i := range rounds {
		rounds[i] = object{"round": i + 1, "status": state, "job_id": job, "task_case_id": remote}
	}
	if plan.VisualSHA256 != "" && plan.Rounds == 1 && number(item["status"]) == 6 && len(failed) == 0 {
		rounds[0]["reason"] = "TitanX 标记为 NA/NT，请在计划详情核对未执行原因"
		// The free-form model response can include account details or input.
		// Expose only the known failure category, never a copy of that text.
		if strings.Contains(str(item["result"]), "等待板子重启后重连桌面超时") {
			rounds[0]["reason"] = "TitanX 标记为 NA/NT，桌面重连超时。请检查登录状态、远程桌面和原预约"
		}
	}
	// totalRounds counts records and is not itself a list of round numbers.
	// If the reported failures are sparse, keep them but do not infer which
	// other round numbers are covered by the count.
	contiguous := true
	for _, v := range failed {
		n := number(v)
		if n < 1 || n > int64(plan.Rounds) || rounds[n-1]["status"] == "failed" {
			return nil, false, invalid
		}
		rounds[n-1]["status"] = "failed"
		contiguous = contiguous && n <= total
	}
	if state != "passed" && plan.ScriptSHA256 != "" && plan.VisualSHA256 == "" && contiguous && total > int64(len(failed)) &&
		finishedPersonalScript(jobState, number(item["status"])) {
		p.confirmScriptRounds(ctx, plan, job, remote, rounds, int(total))
	}
	return rounds, state == "passed", nil
}

// LiveVisualRound identifies a running plan's job. Its final verdict still
// comes exclusively from Records, even if a log line already claims success.
func (p *Platform) LiveVisualRound(ctx context.Context, result object, taskID string, m *Mapping, rounds, n int) (object, error) {
	if p.VisualPlanURL(result) == "" || m == nil || m.serial == "" || m.Code != result["platform_device"] ||
		n < 1 || n > rounds || rounds > teamrounds.StandardLimit || taskID == "" || result["platform_plan"] != "DeckLab-"+taskID {
		return nil, badPlan
	}
	plan := Plan{ID: number(result["platform_task_id"]), Name: str(result["platform_plan"]),
		Code: m.Code, CaseCode: str(result["case_code"]), Project: str(result["project"]), Rounds: rounds}
	row, err := p.overview(ctx, plan.ID)
	if err != nil {
		return nil, err
	}
	remote, err := plan.checkOverview(row)
	if err != nil || number(row["status"]) != 1 {
		return nil, &Error{409, "请等待 TitanX 返回运行中的作业或最终轮次回执"}
	}
	job, _, err := plan.personalJob(row, remote)
	if err != nil {
		return nil, err
	}
	return object{"round": n, "status": "pending", "job_id": job, "task_case_id": remote}, nil
}

// VisualLogs also supplies the timestamps of the platform's round markers.
// A partial page cannot establish the whole interval for serial log lookup.
func (p *Platform) VisualLogs(ctx context.Context, row object, round int, code string) ([]string, bool, error) {
	if p == nil || p.token == "" || positive(fmt.Sprint(row["round"]), 3) != int64(round) {
		return nil, false, invalid
	}
	logs, limited, _, err := p.PersonalLogPage(ctx, row["job_id"], row["task_case_id"], round, code, row, "")
	return logs, limited, err
}

// PersonalLogPage reads one bounded page of the original round. Keep the
// cursor as a string outside Go to preserve 64-bit IDs in the browser.
func (p *Platform) PersonalLogPage(ctx context.Context, job, taskCase any, round int, code string, visual object, cursor string) ([]string, bool, string, error) {
	if p == nil || p.token == "" || !jobID.MatchString(str(job)) || positive(fmt.Sprint(taskCase), 19) == 0 || round < 1 || code == "" {
		return nil, false, "", invalid
	}
	args := object{"jobId": job, "caseOnlyId": taskCase, "round": round, "logScope": "CASE", "size": 100, "order": 0}
	if cursor != "" {
		c := positive(cursor, 19)
		if c == 0 || visual != nil {
			return nil, false, "", &Error{400, "日志游标无效"}
		}
		args["cursor"] = c
	}
	page, e := p.tool(ctx, "getTestJobLog", args)
	if e != nil {
		return nil, false, "", e
	}
	rows, e := objects(page["lines"])
	more, ok := page["hasMore"].(bool)
	if e != nil || !ok || len(rows) > 100 {
		return nil, false, "", invalid
	}
	next := ""
	if more && visual == nil && number(page["nextCursor"]) > 0 {
		next = fmt.Sprint(page["nextCursor"])
		if next == cursor || len(rows) == 0 {
			return nil, false, "", invalid
		}
	}
	out := []string{}
	var markers roundMarkers
	prefix := "[" + code + "] "
	for _, row := range rows {
		line, ok := row["text"].(string)
		if !ok || number(row["round"]) != int64(round) || row["caseCode"] != code ||
			row["jobId"] != nil && row["jobId"] != job ||
			row["caseOnlyId"] != nil && fmt.Sprint(row["caseOnlyId"]) != fmt.Sprint(taskCase) {
			return nil, false, "", invalid
		}
		text := []rune(stationshell.WirelessPreview(line))
		more = more || len(text) > 8192
		line = string(text[:min(len(text), 8192)])
		if visual != nil {
			stamp := str(row["time"])
			parsed, err := time.Parse(time.DateTime, stamp)
			valid := err == nil && parsed.Format(time.DateTime) == stamp
			markers.observe(strings.TrimPrefix(line, prefix), stamp, round)
			if valid {
				line = stamp + " " + line
			}
		}
		out = append(out, line)
	}
	if visual != nil && !more && markers.complete() && visual["status"] != "pending" {
		visual["started_at"], visual["ended_at"] = markers.start, markers.end
	}
	return out, more, next, nil
}
