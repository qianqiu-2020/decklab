package stationcases

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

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

// Project-scoped servers have no all-projects query. Divide the existing
// page budget between enabled projects in stable code order. A page still
// reads at most ten overviews. An exact plan ID bypasses discovery entirely.
func (r planReader) historyRows(page int64, running bool) ([]object, bool, error) {
	scoped, err := projectParameter(r.ctx, r.session, "listTestPlans")
	if err != nil {
		return nil, false, err
	}
	codes := []string{""}
	if scoped {
		raw, err := callInSession(r.ctx, r.session, "listProjects", object{})
		if err != nil {
			return nil, false, err
		}
		projects, err := enabledProjects(raw)
		if err != nil || len(projects) == 0 {
			return nil, false, invalid
		}
		codes = nil
		for _, project := range projects {
			codes = append(codes, str(project["code"]))
		}
		slices.Sort(codes)
	}
	// Each project uses a fixed upstream page size so advancing a page
	// cannot repeat or skip rows. With many projects, split one round over
	// several pages and retain the earlier projects' more flags.
	windows := int64((len(codes) + planPageSize - 1) / planPageSize)
	start := int((page-1)%windows) * planPageSize
	end := min(start+planPageSize, len(codes))
	more := end < len(codes)
	part := (page-1)/windows + 1
	size := int64(max(1, planPageSize/len(codes)))
	var rows []object
	for i, code := range codes[:end] {
		if i < start && more {
			continue
		}
		args := object{"pageNo": part, "pageSize": size}
		if code != "" {
			args["project"] = code
		}
		if running {
			args["status"] = 1
		}
		data, err := r.read("listTestPlans", args)
		if err != nil {
			return nil, false, err
		}
		items, err := objects(data["list"])
		if err != nil || int64(len(items)) > size || number(data["total"]) < int64(len(items)) || data["pageNo"] != nil && number(data["pageNo"]) != part {
			return nil, false, invalid
		}
		if i >= start {
			for _, row := range items {
				row["_project"] = code
			}
			rows = append(rows, items...)
		}
		more = more || part*size < number(data["total"])
	}
	if scoped {
		slices.SortStableFunc(rows, func(a, b object) int { return strings.Compare(str(b["createTime"]), str(a["createTime"])) })
	}
	return rows, more, nil
}

func (r planReader) page(out object, page, id int64, running bool) error {
	var rows []object
	if id > 0 {
		rows = []object{{"taskId": id}}
	} else {
		var more bool
		var err error
		rows, more, err = r.historyRows(page, running)
		if err != nil {
			return err
		}
		out["has_more"] = more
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
		summary, err := r.summary(tid, str(row["_project"]))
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

func (r planReader) summary(tid int64, project string) (object, error) {
	key := strconv.FormatInt(tid, 10)
	detail, jobs, err := readPlanJobs(tid, func(page int64) (object, error) {
		return r.read("getTaskOverview", object{"taskId": tid, "pageNo": page, "pageSize": 100})
	})
	if err != nil {
		return nil, err
	}
	config, _ := detail["config"].(object)
	if project != "" && config["projectCode"] != project {
		return nil, invalid
	}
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
