package stationcases

import (
	"context"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/teamrounds"
)

// PCDispatch contains references only. Neither an uploaded script nor a
// command supplied by the scheduler is a source of executable bytes.
type PCDispatch struct {
	Job, Ref, Code, Digest string
	Round                  int
}

func (d PCDispatch) PlanID() int64 {
	id, _, _ := strings.Cut(d.Job, "_")
	return positive(id, 19)
}

// PublishedPCScript is for plans started outside DeckLab. Verify ownership
// with the configured account, independently of the node transport.
func (p *Platform) PublishedPCScript(ctx context.Context, m *Mapping, d PCDispatch) (string, error) {
	id := d.PlanID()
	if p == nil || p.token == "" || m == nil || m.serial == "" || m.Code != m.Device ||
		!slotPattern.MatchString(m.Code) || id == 0 || !jobID.MatchString(d.Job) || positive(d.Ref, 19) == 0 ||
		!validDefinitionCode(d.Code) || d.Round < 1 || d.Round > teamrounds.ScriptLimit || len(d.Digest) != 64 {
		return "", badPlan
	}
	board, err := p.personalBoard(ctx, m)
	if err != nil || board["online"] != true || board["present"] == false {
		return "", &Error{409, "TitanX 个人设备与本机执行器不匹配"}
	}
	if _, supplied := board["capabilities"]; supplied && !p.personalPCShell(ctx, board) {
		return "", &Error{409, "TitanX 个人设备未开放上位机脚本"}
	}
	result, err := p.tool(ctx, "getCase", object{"caseCode": d.Code})
	if err != nil {
		return "", err
	}
	active, _ := result["caseInfo"].(object)
	if active["caseCode"] != d.Code || number(active["caseId"]) <= 0 {
		return "", badPlan
	}
	item := object{"reviewed": number(active["reviewStatus"]) == 2}
	if err = p.personalPlanLabels(ctx, result, item); err != nil {
		return "", err
	}
	var plans object
	var project string
	err = p.withMCPSession(ctx, func(session *mcp.ClientSession) error {
		scoped, err := projectParameter(ctx, session, "listTestPlans")
		if err != nil {
			return err
		}
		args := object{"mineOnly": true, "status": 1, "pageNo": 1, "pageSize": 100}
		if scoped {
			project = str(item["project"])
			if item["projects_explicit"] != true || !ValidProjectCode(project) {
				return badPlan
			}
			args["project"] = project
		}
		plans, err = (planReader{Platform: p, ctx: ctx, session: session}).read("listTestPlans", args)
		return err
	})
	if err != nil {
		return "", err
	}
	rows, err := objects(plans["list"])
	if err != nil || number(plans["pageNo"]) != 1 || len(rows) > 100 || number(plans["total"]) < int64(len(rows)) {
		return "", badPlan
	}
	var name string
	for _, row := range rows {
		if number(row["taskId"]) == id {
			if name != "" || number(row["status"]) != 1 || str(row["name"]) == "" {
				return "", badPlan
			}
			name = str(row["name"])
		}
	}
	if name == "" {
		return "", &Error{403, "当前 TitanX 账号没有这个运行中的测试计划"}
	}
	available, err := p.pcVersion(ctx, result, item)
	if err != nil {
		return "", err
	}
	if !available {
		return "", &Error{403, "TitanX 网页只能直接下发已生效并发布的上位机脚本"}
	}
	script, err := p.PCScript(ctx, d.Code, d.Digest)
	if err != nil {
		return "", err
	}
	if err = p.checkPCRound(ctx, m.Code, name, project, d); err != nil {
		return "", err
	}
	return script, nil
}

// The scheduler can send the command before the round-start record is
// visible. Only poll the read-only overview, never retry the dispatch.
func (p *Platform) checkPCRound(ctx context.Context, device, name, project string, d PCDispatch) error {
	for attempt := 0; ; attempt++ {
		row, err := p.tool(ctx, "getTaskOverview", object{"taskId": d.PlanID(), "pageSize": 100})
		if err != nil {
			return err
		}
		config, _ := row["config"].(object)
		if project != "" && config["projectCode"] != project {
			return badPlan
		}
		jobs, err := objects(row["jobs"])
		if err != nil || number(row["taskId"]) != d.PlanID() || row["taskName"] != name || number(row["status"]) != 1 ||
			number(row["jobTotal"]) != int64(len(jobs)) || len(jobs) > 100 {
			return badPlan
		}
		wait, err := d.verifyRound(jobs, device)
		if err != nil || !wait {
			return err
		}
		if attempt == 6 {
			return &Error{409, "TitanX 未确认本次作业的运行轮次"}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func (d PCDispatch) verifyRound(jobs []object, device string) (bool, error) {
	var job object
	for _, j := range jobs {
		if j["jobId"] == d.Job {
			if job != nil || j["deviceCode"] != device {
				return false, badPlan
			}
			job = j
		}
	}
	if job == nil || number(job["status"]) == 0 {
		return true, nil
	}
	items, err := objects(job["cases"])
	if err != nil || number(job["status"]) != 1 {
		return false, badPlan
	}
	var found object
	for _, item := range items {
		if number(item["caseOnlyId"]) == positive(d.Ref, 19) {
			if found != nil || item["caseCode"] != d.Code {
				return false, badPlan
			}
			found = item
		}
	}
	if found == nil {
		return true, nil
	}
	times, total, status := number(found["times"]), number(found["totalRounds"]), number(found["status"])
	if times < int64(d.Round) || times > teamrounds.ScriptLimit || total < 0 || total > int64(d.Round) || (status != 2 && status != 5) {
		return false, badPlan
	}
	return status == 5 || total < int64(d.Round), nil
}
