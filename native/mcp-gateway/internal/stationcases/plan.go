package stationcases

import (
	"context"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strconv"

	"decklab/mcp-gateway/internal/stationshell"
	"decklab/mcp-gateway/internal/teamrounds"
)

// PlanTimeoutMinutes covers all rounds of a newly scheduled TitanX plan.
// Individual steps and commands keep their own deadlines.
const PlanTimeoutMinutes = 7 * 24 * 60

// Older platforms may omit the field. Never apply a new deadline to an
// existing plan when reconciling its original terminal receipt.
func checkPlanTimeout(info object, recovering bool) error {
	if v := info["timeoutMinutes"]; !recovering && v != nil && number(v) != PlanTimeoutMinutes {
		return &Error{409, "TitanX 返回的计划超时与请求的 7 天不一致，计划未启动。请核对原计划"}
	}
	return nil
}

var (
	ErrPlanState = &Error{502, "测试平台返回的任务编号或状态无效，请核对原计划"}
	decimal      = regexp.MustCompile("^[1-9][0-9]{0,17}$")
	jobID        = regexp.MustCompile("^[A-Za-z0-9_-]{1,100}$")
	badPlan      = &Error{409, "平台保存的计划与选择不一致"}
	badRetry     = &Error{409, "原失败记录与这块板或本次复测不符"}
)

func ValidReference(ref object) bool {
	return len(ref) == 3 && decimal.MatchString(str(ref["plan_id"])) && jobID.MatchString(str(ref["job_id"])) && decimal.MatchString(str(ref["record_id"]))
}

func (p *Platform) Retry(ctx context.Context, serial string, ref object) (object, error) {
	if p.personal {
		return nil, &Error{409, "TitanX MCP 未提供原始失败记录，请从团队用例列表新建计划"}
	}
	if !ValidReference(ref) {
		return nil, &Error{400, "复测链接缺少有效的原计划、作业或失败记录"}
	}
	rows, e := p.many(ctx, "/task/record/job/"+str(ref["job_id"]), nil)
	if e != nil {
		return nil, e
	}
	var selected object
	for _, row := range rows {
		if fmt.Sprint(row["id"]) == ref["record_id"] {
			if selected != nil {
				return nil, badRetry
			}
			selected = row
		}
	}
	tid := positive(str(ref["plan_id"]), 18)
	board, e := url.Parse(str(selected["decklabUrl"]))
	if e != nil {
		return nil, badRetry
	}
	fragment, e := url.ParseQuery(board.EscapedFragment())
	if e != nil || !slices.Equal(fragment["device"], []string{serial}) || selected["jobId"] != ref["job_id"] ||
		number(selected["taskId"]) != tid || number(selected["status"]) != -1 || number(selected["taskCaseId"]) <= 0 || number(selected["index"]) < 1 {
		return nil, badRetry
	}
	state, e := p.State(ctx, tid)
	if e != nil {
		return nil, e
	}
	if !Terminal(state) {
		return nil, &Error{409, "请等 TitanX 原计划结束后再复测"}
	}
	cases, e := p.many(ctx, fmt.Sprintf("/taskInfo/taskCase/list/%d", tid), nil)
	if e != nil {
		return nil, e
	}
	out := maps.Clone(ref)
	for _, row := range cases {
		if row["id"] == selected["taskCaseId"] {
			if out["case_id"] != nil || number(row["caseId"]) <= 0 {
				return nil, badRetry
			}
			out["case_id"], out["round"] = number(row["caseId"]), number(selected["index"])
		}
	}
	if out["case_id"] == nil {
		return nil, badRetry
	}
	return out, nil
}

type Plan struct {
	Name, Code, Remark, CaseCode, ScriptSHA256 string
	VisualSHA256, Project                      string
	CaseID, ID                                 int64
	Rounds                                     int
}

func (p *Platform) Create(ctx context.Context, plan Plan, project string) (int64, error) {
	if p.personal {
		return p.createPersonal(ctx, plan)
	}
	if plan.Rounds < 1 || plan.Rounds > teamrounds.StandardLimit {
		return 0, badPlan
	}
	user, e := p.one(ctx, "/userInfo/detail", nil)
	if e != nil {
		return 0, e
	}
	if user["id"] == nil {
		return 0, invalid
	}
	info := object{"name": plan.Name, "owner": user["id"], "follower": "", "imageUrl": "", "restartDeviceBeforeTest": false,
		"aiAutoHeal": false, "debugMode": false, "autoCommitBug": false, "projectLabel": project, "deviceType": "", "timeoutMinutes": PlanTimeoutMinutes}
	if plan.Remark != "" {
		info["remark"] = plan.Remark
	}
	saved, e := p.one(ctx, "/taskInfo/saveOrUpdate", object{"taskInfo": info, "taskDevices": []object{{"deviceId": plan.Code}},
		"taskCases": []object{{"caseId": plan.CaseID, "executeOrder": 0, "times": plan.Rounds}}})
	if e != nil {
		return 0, e
	}
	if number(saved["id"]) <= 0 {
		return 0, invalid
	}
	return number(saved["id"]), nil
}
func Terminal(status int) bool { return status == 2 || status == -2 || status == -3 }
func (p *Platform) State(ctx context.Context, tid int64) (int, error) {
	if p.personal {
		row, e := p.overview(ctx, tid)
		if e != nil {
			return 0, e
		}
		return int(number(row["status"])), nil
	}
	row, e := p.one(ctx, fmt.Sprintf("/taskInfo/%d", tid), nil)
	if e != nil {
		return 0, e
	}
	state := int(number(row["status"]))
	if number(row["id"]) != tid || state != 0 && state != 1 && !Terminal(state) {
		return 0, ErrPlanState
	}
	return state, nil
}
func (p *Platform) Verify(ctx context.Context, plan Plan, recovering bool) (int64, int, error) {
	if p.personal {
		return p.verifyPersonal(ctx, plan, recovering)
	}
	key := strconv.FormatInt(plan.ID, 10)
	devices, e := p.many(ctx, "/taskInfo/taskDevice/list/"+key, nil)
	if e != nil {
		return 0, 0, e
	}
	cases, e := p.many(ctx, "/taskInfo/taskCase/list/"+key, nil)
	if e != nil {
		return 0, 0, e
	}
	row, e := p.one(ctx, "/taskInfo/"+key, nil)
	if e != nil {
		return 0, 0, e
	}
	status := int(number(row["status"]))
	if number(row["id"]) != plan.ID || row["name"] != plan.Name || recovering && !Terminal(status) || !recovering && status != 0 ||
		plan.Remark != "" && row["remark"] != plan.Remark || row["imageUrl"] != nil && row["imageUrl"] != "" ||
		len(devices) != 1 || devices[0]["deviceId"] != plan.Code || len(cases) != 1 || number(cases[0]["caseId"]) != plan.CaseID ||
		number(cases[0]["times"]) != int64(plan.Rounds) || number(cases[0]["id"]) <= 0 {
		return 0, 0, badPlan
	}
	for _, field := range []string{"aiAutoHeal", "restartDeviceBeforeTest", "debugMode", "autoCommitBug"} {
		if row[field] != false {
			return 0, 0, badPlan
		}
	}
	if e := checkPlanTimeout(row, recovering); e != nil {
		return 0, 0, e
	}
	return number(cases[0]["id"]), status, nil
}
func (p *Platform) Start(ctx context.Context, tid int64) error {
	if p.personal {
		return p.startPersonal(ctx, tid)
	}
	_, e := p.request(ctx, fmt.Sprintf("/taskInfo/start?taskId=%d", tid), nil)
	if e != nil {
		if status, err := p.State(ctx, tid); err != nil || status != 1 && !Terminal(status) {
			return e
		}
	}
	return nil
}
func (p *Platform) Cancel(ctx context.Context, tid int64) error {
	_, e := p.request(ctx, fmt.Sprintf("/taskInfo/cancelTask/%d", tid), object{})
	return e
}

// PlanResult keeps the platform verdict separate from the number of verified
// rounds. A failed job cannot become successful by reading its log.
type PlanResult struct {
	Rounds  []object
	Passed  int
	Success bool
}

func (p *Platform) Results(ctx context.Context, plan Plan, remote int64) (PlanResult, error) {
	return p.TerminalResults(ctx, plan, remote, 2)
}

// TerminalResults can also retain completed rounds from a stopped personal
// script. The fresh overview must match the terminal status already recorded.
func (p *Platform) TerminalResults(ctx context.Context, plan Plan, remote int64, status int) (PlanResult, error) {
	if !Terminal(status) || status != 2 && (!p.personal || plan.ScriptSHA256 == "" || plan.VisualSHA256 != "") {
		return PlanResult{}, badPlan
	}
	var rounds []object
	var err error
	confirmed := true
	if p.personal {
		rounds, confirmed, err = p.personalRecords(ctx, plan, remote, status)
	} else {
		rounds, err = p.labRecords(ctx, plan, remote)
	}
	if err != nil {
		return PlanResult{}, err
	}
	result := PlanResult{Rounds: rounds}
	for _, row := range rounds {
		if row["status"] == "passed" {
			result.Passed++
		}
	}
	result.Success = confirmed && result.Passed == plan.Rounds
	return result, nil
}

func (p *Platform) Records(ctx context.Context, plan Plan, remote int64) ([]object, error) {
	result, err := p.Results(ctx, plan, remote)
	return result.Rounds, err
}

func (p *Platform) labRecords(ctx context.Context, plan Plan, remote int64) ([]object, error) {
	data, e := p.one(ctx, "/taskInfo/listJob/page", object{"taskId": plan.ID, "pageNo": 1, "pageSize": 2})
	if e != nil {
		return nil, e
	}
	jobs, e := objects(data["list"])
	if e != nil || number(data["total"]) != 1 || len(jobs) != 1 {
		return nil, invalid
	}
	job := jobs[0]
	id := fmt.Sprint(job["id"])
	if number(job["taskId"]) != plan.ID || job["deviceId"] != plan.Code || !jobID.MatchString(id) {
		return nil, invalid
	}
	records, e := p.many(ctx, "/task/record/job/"+id, nil)
	if e != nil {
		return nil, e
	}
	if len(records) != plan.Rounds || plan.Rounds < 1 || plan.Rounds > teamrounds.StandardLimit {
		return nil, invalid
	}
	rounds := make([]object, plan.Rounds)
	for _, r := range records {
		index := number(r["index"])
		if r["jobId"] != job["id"] || number(r["taskCaseId"]) != remote || index < 1 || index > int64(plan.Rounds) || rounds[index-1] != nil {
			return nil, invalid
		}
		status := "uncertain"
		switch number(r["status"]) {
		case 1:
			status = "passed"
		case -1:
			status = "failed"
		case -2:
			status = "cancelled"
		}
		rounds[index-1] = object{"round": index, "status": status, "job_id": job["id"], "task_case_id": remote, "record_id": r["id"], "started_at": r["startTime"], "ended_at": r["endTime"]}
	}
	return rounds, nil
}

// Resolve older receipts which only contain the round number and status.
func (p *Platform) Historical(ctx context.Context, id string, result, row object) (object, string, string, error) {
	tid := number(result["platform_task_id"])
	if tid < 1 {
		return nil, "", "", badPlan
	}
	plan, e := p.one(ctx, fmt.Sprintf("/taskInfo/%d", tid), nil)
	if e != nil {
		return nil, "", "", e
	}
	list, e := p.many(ctx, fmt.Sprintf("/taskInfo/taskCase/list/%d", tid), nil)
	if e != nil {
		return nil, "", "", e
	}
	if number(plan["id"]) != tid || plan["name"] != "DeckLab-"+id || len(list) != 1 || number(list[0]["taskId"]) != tid {
		return nil, "", "", badPlan
	}
	item := list[0]
	records, e := p.Records(ctx, Plan{ID: tid, Code: str(result["platform_device"]), Rounds: int(number(item["times"]))}, number(item["id"]))
	if e != nil {
		return nil, "", "", e
	}
	index := number(row["round"])
	if index < 1 || index > int64(len(records)) || records[index-1]["status"] != row["status"] {
		return nil, "", "", badPlan
	}
	code, script := str(item["caseCode"]), str(result["script_url"])
	if n := number(item["caseId"]); n > 0 {
		src, e := p.one(ctx, fmt.Sprintf("/caseInfo/%d", n), nil)
		if e == nil && number(src["id"]) == n && src["caseCode"] == code {
			script = str(src["scriptUrl"])
		}
	}
	return records[index-1], code, script, nil
}
func (p *Platform) Logs(ctx context.Context, job, taskCase any, round int, code string) ([]string, bool, error) {
	if p.personal {
		lines, limited, _, err := p.PersonalLogPage(ctx, job, taskCase, round, code, nil, "")
		return lines, limited, err
	}
	rows, e := p.many(ctx, "/deviceLog/testJobLog", object{"jobId": job, "caseOnlyId": taskCase, "round": round, "size": 101, "order": 0})
	if e != nil {
		return nil, false, e
	}
	out := []string{}
	limited := len(rows) > 100
	for i, row := range rows {
		if row["jobId"] != job || fmt.Sprint(row["caseOnlyId"]) != fmt.Sprint(taskCase) || number(row["round"]) != int64(round) {
			return nil, false, invalid
		}
		if i < 100 {
			text := []rune(stationshell.WirelessPreview(str(row["log"])))
			limited = limited || len(text) > 8192
			out = append(out, string(text[:min(len(text), 8192)]))
		}
	}
	return out, limited, nil
}
