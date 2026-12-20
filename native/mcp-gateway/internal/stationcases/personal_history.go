package stationcases

import (
	"context"
	"fmt"
	"net/url"

	"decklab/mcp-gateway/internal/stationshell"
)

// PersonalHistory also covers runs started by the TitanX UI. Resolve every
// job and case against the current board before using the account-wide log
// reader. Never accept a free-standing job ID as evidence of ownership.
func (p *Platform) PersonalHistory(ctx context.Context, m *Mapping, q url.Values) (object, error) {
	tid := positive(q.Get("plan_id"), 18)
	if !p.personal || m == nil || m.serial == "" || tid == 0 {
		return nil, &Error{400, "请选择已接入的个人设备并填写计划编号"}
	}
	overview, e := p.tool(ctx, "getTaskOverview", object{"taskId": tid, "pageSize": 100})
	if e != nil {
		return nil, e
	}
	jobs, e := objects(overview["jobs"])
	if e != nil || number(overview["taskId"]) != tid || number(overview["jobTotal"]) != int64(len(jobs)) || len(jobs) > 100 {
		return nil, &Error{409, "无法核对计划，请检查编号和权限。暂支持最多 100 个作业的计划"}
	}
	var selected object
	for _, job := range jobs {
		if job["deviceCode"] != m.Code {
			continue
		}
		if selected != nil {
			return nil, badPlan
		}
		selected = job
	}
	id := str(selected["jobId"])
	if !jobID.MatchString(id) {
		return nil, &Error{409, "计划中还没有当前板卡的作业，请核对板号和派发状态"}
	}
	cases, e := objects(selected["cases"])
	if e != nil {
		return nil, e
	}
	target := q.Get("task_case_id")
	round := positive(q.Get("round"), 7)
	options := []object{}
	params := object{"jobId": id, "logScope": "JOB", "order": 1, "size": 100}
	code := ""
	seen := map[string]bool{}
	jobCodes := map[string]bool{}
	for _, item := range cases {
		key := fmt.Sprint(item["caseOnlyId"])
		n := number(item["times"])
		if positive(key, 19) == 0 || seen[key] || str(item["caseCode"]) == "" || n < 1 || n > 1000000 {
			return nil, invalid
		}
		seen[key] = true
		jobCodes[str(item["caseCode"])] = true
		options = append(options, object{"id": key, "code": item["caseCode"], "name": str(item["caseName"]), "times": n, "state": str(item["statusName"])})
		if target == key {
			if round < 1 || round > n {
				return nil, &Error{400, "所选轮次不在计划范围内"}
			}
			code = str(item["caseCode"])
			params["caseOnlyId"], params["round"], params["logScope"] = item["caseOnlyId"], round, "CASE"
		}
	}
	if target != "" && code == "" {
		return nil, badPlan
	}
	if q.Has("cursor") {
		cursor := positive(q.Get("cursor"), 19)
		if cursor == 0 {
			return nil, &Error{400, "日志游标无效"}
		}
		params["cursor"] = cursor
	}
	page, e := p.tool(ctx, "getTestJobLog", params)
	if e != nil {
		return nil, e
	}
	logs, e := objects(page["lines"])
	if e != nil || len(logs) > 100 {
		return nil, invalid
	}
	lines := []string{}
	for _, line := range logs {
		value, ok := line["text"].(string)
		// Job-level start banners can have a case code but no round.
		// Keep them only when they refer to a case of this job.
		if !ok || code != "" && (line["caseCode"] != code || number(line["round"]) != round) ||
			code == "" && (line["round"] != nil || line["caseCode"] != nil && line["caseCode"] != "" && !jobCodes[str(line["caseCode"])]) {
			return nil, invalid
		}
		value = stationshell.WirelessPreview(value)
		if text := []rune(value); len(text) > 8192 {
			value = string(text[:8192]) + " …（已截断）"
		}
		lines = append(lines, str(line["time"])+" "+value)
	}
	out := object{"plan_id": q.Get("plan_id"), "plan_url": p.planURL(tid), "job_id": id, "state": str(selected["statusName"]), "cases": options,
		"case_code": code, "logs": lines, "running": number(overview["status"]) == 1 || number(overview["status"]) == -1}
	if page["hasMore"] == true {
		if number(page["nextCursor"]) <= 0 || fmt.Sprint(page["nextCursor"]) == q.Get("cursor") {
			return nil, invalid
		}
		out["cursor"] = fmt.Sprint(page["nextCursor"])
	}
	return out, nil
}
