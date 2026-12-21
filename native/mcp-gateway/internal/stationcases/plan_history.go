package stationcases

import (
	"context"
	"fmt"
	"net/url"
	"strconv"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TitanX lists plans by creation time, without an assignment filter. Page
// through that list, but return only jobs for this workstation. Never copy
// the plan-wide case list, credentials, image URLs or free-form result text.
const planPageSize = 10

type planReader struct {
	*Platform
	ctx     context.Context
	session *mcp.ClientSession
	boards  map[string]string // verified platform device code -> local serial
}

func (r planReader) read(tool string, args object) (object, error) {
	result, err := r.session.CallTool(r.ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		return nil, &Error{502, "未能读取 TitanX 计划，请检查连接与账号权限"}
	}
	value, err := toolValue(result)
	if err != nil {
		return nil, err
	}
	row, ok := value.(object)
	if !ok {
		return nil, invalid
	}
	return row, nil
}

func (p *Platform) Plans(ctx context.Context, paths Workbench, serial string, q url.Values) (object, error) {
	page := int64(1)
	if q.Has("page") {
		page = positive(q.Get("page"), 6)
	}
	id := positive(q.Get("plan_id"), 18)
	if page == 0 || q.Has("plan_id") && (id == 0 || page != 1 || q.Has("status")) || q.Has("status") && q.Get("status") != "running" {
		return nil, &Error{400, "请检查计划编号、页码和状态"}
	}
	r := planReader{Platform: p, ctx: ctx, boards: map[string]string{}}
	partial, err := r.assignedBoards(paths, serial)
	if err != nil {
		return nil, err
	}
	out := object{"configured": true, "personal": true, "page": page, "mapped": len(r.boards) > 0, "plans": []object{}, "has_more": false, "partial": partial}
	if len(r.boards) == 0 {
		return out, nil
	}
	// One short-lived read-only MCP session per page, never one handshake
	// per job. A broken detail need not hide the other boards' results.
	var readErr error
	err = p.withMCPSession(ctx, func(session *mcp.ClientSession) error {
		r.session = session
		readErr = r.page(out, page, id, q.Has("status"))
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, readErr
}

func (r planReader) assignedBoards(paths Workbench, serial string) (bool, error) {
	w, err := paths.Read()
	if err != nil {
		return false, err
	}
	slots, err := r.personalSlots(w)
	if err != nil {
		return false, err
	}
	expected := map[string]string{}
	for sn, m := range slots {
		if m != nil && (serial == "" || sn == serial) {
			expected[m.Code] = sn
		}
	}
	if len(expected) == 0 {
		return false, nil
	}
	devices, err := r.PersonalDevices(r.ctx)
	if err != nil {
		return false, err
	}
	for _, row := range devices {
		code := str(row["deviceCode"])
		if sn := expected[code]; sn != "" && row["boardSn"] == sn {
			r.boards[code] = sn
		}
	}
	return len(expected) != len(r.boards), nil
}

func (r planReader) page(out object, page, id int64, running bool) error {
	var rows []object
	if id > 0 {
		rows = []object{{"taskId": id}}
	} else {
		args := object{"pageNo": page, "pageSize": planPageSize}
		if running {
			args["status"] = 1
		}
		data, err := r.read("listTestPlans", args)
		if err != nil {
			return err
		}
		rows, err = objects(data["list"])
		if err != nil || len(rows) > planPageSize || number(data["total"]) < int64(len(rows)) || data["pageNo"] != nil && number(data["pageNo"]) != page {
			return invalid
		}
		out["has_more"] = page*planPageSize < number(data["total"])
	}
	plans := []object{}
	seen := map[int64]bool{}
	for _, row := range rows {
		if err := r.ctx.Err(); err != nil {
			return err
		}
		tid := id
		if tid == 0 {
			tid = number(row["taskId"])
		}
		if tid <= 0 || seen[tid] {
			return invalid
		}
		seen[tid] = true
		summary, err := r.summary(tid)
		if err != nil {
			if id > 0 {
				return err
			}
			out["partial"] = true
			continue
		}
		if summary != nil {
			plans = append(plans, summary)
		}
	}
	out["plans"] = plans
	return nil
}

// A job page can be smaller than the number of devices in a plan. Validate
// every page and stop on repeated jobs or a changing total.
func readPlanJobs(tid int64, page func(int64) (object, error)) (object, []object, error) {
	var first object
	var jobs []object
	seen := map[string]bool{}
	for n := int64(1); ; n++ {
		data, err := page(n)
		if err != nil {
			return nil, nil, err
		}
		if first == nil {
			first = data
		}
		total := number(data["jobTotal"])
		rows, err := objects(data["jobs"])
		if err != nil || number(data["taskId"]) != tid || total < 0 || total > 10000 || total != number(first["jobTotal"]) ||
			len(rows) > 100 || int64(len(jobs)+len(rows)) > total || total > 0 && len(rows) == 0 {
			return nil, nil, invalid
		}
		for _, job := range rows {
			id := str(job["jobId"])
			if !jobID.MatchString(id) || seen[id] {
				return nil, nil, invalid
			}
			seen[id] = true
			jobs = append(jobs, job)
		}
		if int64(len(jobs)) == total {
			return first, jobs, nil
		}
	}
}

func (r planReader) summary(tid int64) (object, error) {
	key := strconv.FormatInt(tid, 10)
	detail, jobs, err := readPlanJobs(tid, func(page int64) (object, error) {
		return r.read("getTaskOverview", object{"taskId": tid, "pageNo": page, "pageSize": 100})
	})
	if err != nil {
		return nil, err
	}
	config, _ := detail["config"].(object)
	assigned := []object{}
	seen := map[string]bool{}
	for _, job := range jobs {
		code := str(job["deviceCode"])
		sn := r.boards[code]
		if sn == "" {
			continue
		}
		cases, err := objects(job["cases"])
		if err != nil {
			return nil, invalid
		}
		items := []object{}
		unique := map[string]bool{}
		for _, item := range cases {
			cid := fmt.Sprint(item["caseOnlyId"])
			if positive(cid, 19) == 0 || unique[cid] {
				return nil, invalid
			}
			unique[cid] = true
			entry := object{"id": cid, "code": str(item["caseCode"]), "name": str(item["caseName"]), "state": str(item["statusName"])}
			if times := number(item["times"]); times > 0 {
				entry["times"] = times
				// A started round is not necessarily a successful round.
				if count := number(item["totalRounds"]); item["totalRounds"] != nil && count >= 0 && count <= times {
					entry["started"] = count
				}
				if failed, ok := item["failedRounds"].([]any); ok {
					indices := []int64{}
					seenRound := map[int64]bool{}
					for _, v := range failed {
						n := number(v)
						if n < 1 || n > times || seenRound[n] {
							return nil, invalid
						}
						seenRound[n] = true
						indices = append(indices, n)
					}
					entry["failed"] = indices
				}
			}
			items = append(items, entry)
		}
		seen[code] = true
		assigned = append(assigned, object{"serial": sn, "job_id": str(job["jobId"]), "state": str(job["statusName"]), "cases": items})
	}
	// Explicit targets can precede dispatch. No case can be attributed to
	// one of those devices until TitanX creates its own job.
	codes, _ := config["deviceCodes"].([]any)
	for _, value := range codes {
		code := str(value)
		if sn := r.boards[code]; sn != "" && !seen[code] {
			assigned = append(assigned, object{"serial": sn, "cases": []object{}})
			seen[code] = true
		}
	}
	if len(assigned) == 0 {
		return nil, nil
	}
	summary := object{"plan_id": key, "plan_url": r.planURL(tid), "name": str(detail["taskName"]), "state": str(detail["statusName"]),
		"running": number(detail["status"]) == 1 || number(detail["status"]) == -1, "created": str(config["createTime"]),
		"started": str(config["startTime"]), "ended": str(config["endTime"]), "project": str(config["projectName"]), "jobs": assigned}
	if pass, ok := detail["isPass"].(bool); ok && number(detail["status"]) == 2 {
		summary["passed"] = pass
	}
	return summary, nil
}
