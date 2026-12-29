package stationcases

import (
	"context"
	"fmt"
	"slices"

	"decklab/mcp-gateway/internal/teamrounds"
)

// Each definition keeps its own admission and release checks. The aggregate
// has no default case, so a single-case fallback cannot execute the first one.
type BatchPlan struct {
	Members []Plan
	Cases   teamrounds.Batch
}

func (plan Plan) batchMatches(recovering bool) bool {
	b := plan.Batch
	if b == nil || plan.CaseID != 0 || plan.CaseCode != "" || plan.ScriptSHA256 != "" || plan.VisualSHA256 != "" ||
		!b.Cases.Valid(plan.Rounds, recovering, false) || plan.Project != b.Cases[0].Project || !slotPattern.MatchString(plan.Code) {
		return false
	}
	if recovering {
		return true
	}
	if len(b.Members) != len(b.Cases) {
		return false
	}
	for i, s := range b.Members {
		m := b.Cases[i]
		if s.Batch != nil || s.Code != plan.Code || s.Project != plan.Project || s.boardModel != plan.boardModel || m.ID != s.CaseID || m.Code != s.CaseCode ||
			s.VisualSHA256 != "" || m.SHA != s.ScriptSHA256 || m.Total != s.Rounds {
			return false
		}
	}
	return true
}

func NewBatch(members []Plan) (Plan, error) {
	if len(members) < 2 {
		return Plan{}, badPlan
	}
	b := &BatchPlan{Members: members}
	for _, s := range members {
		b.Cases = append(b.Cases, teamrounds.Member{Pin: teamrounds.Pin{ID: s.CaseID, Code: s.CaseCode, SHA: s.ScriptSHA256, Target: "board", Project: s.Project, Total: s.Rounds}})
	}
	p := Plan{Batch: b, boardModel: members[0].boardModel, Code: members[0].Code, Project: members[0].Project, Rounds: b.Cases.Total()}
	if !p.batchMatches(false) {
		return Plan{}, badPlan
	}
	return p, nil
}

// Check both ordered lists. A case ID in the library is not a caseOnlyId
// assigned to this specific task. Never pair members by name or by sorting.
func batchCases(items []object, expected teamrounds.Batch, issued bool) (teamrounds.Batch, error) {
	if len(items) != len(expected) {
		return nil, badPlan
	}
	out := slices.Clone(expected)
	for i, item := range items {
		m := &out[i]
		id := number(item["caseOnlyId"])
		if id <= 0 || issued && id != m.Remote || item["caseCode"] != m.Code || number(item["times"]) != int64(m.Total) ||
			item["caseId"] != nil && number(item["caseId"]) != m.ID {
			return nil, badPlan
		}
		m.Remote = id
	}
	if !out.Valid(expected.Total(), true, false) {
		return nil, badPlan
	}
	return out, nil
}

func (p *Platform) verifyBatch(ctx context.Context, plan Plan, row object, recovering bool) error {
	if !plan.batchMatches(recovering) {
		return badPlan
	}
	items, e := plan.overviewCases(row, len(plan.Batch.Cases))
	if e != nil {
		return e
	}
	cfg, _ := row["config"].(object)
	if e := checkPlanTimeout(cfg, recovering); e != nil {
		return e
	}
	out, e := batchCases(items, plan.Batch.Cases, recovering)
	if e != nil {
		return e
	}
	if recovering {
		// Recovery only inspects the original job. It must not create,
		// start, or consult the latest definitions of historical cases.
		_, _, e := plan.batchJob(row)
		return e
	}
	if row["jobs"] != nil {
		if jobs, ok := row["jobs"].([]any); !ok || len(jobs) != 0 {
			return badPlan
		}
	}
	for _, s := range plan.Batch.Members {
		item, e := p.personalDetail(ctx, s.CaseID, s.CaseCode)
		if e != nil {
			return e
		}
		if item["personal"] != true || item["runnable"] != true || item["target"] != "board" || item["projects_explicit"] != true ||
			item["execution_mode"] != "script" || item["script_sha256"] != s.ScriptSHA256 {
			return badPlan
		}
		if e := s.CheckProject(item); e != nil {
			return e
		}
	}
	plan.Batch.Cases = out
	return nil
}

func (plan Plan) batchJob(row object) (object, []object, error) {
	job, e := singlePersonalJob(row, plan.Code)
	if e != nil {
		return nil, nil, e
	}
	items, e := objects(job["cases"])
	if e != nil {
		return nil, nil, e
	}
	if _, e = batchCases(items, plan.Batch.Cases, true); e != nil {
		return nil, nil, e
	}
	return job, items, nil
}

func (p *Platform) batchResults(ctx context.Context, plan Plan, status int) (PlanResult, error) {
	if !Terminal(status) || !plan.batchMatches(true) {
		return PlanResult{}, badPlan
	}
	row, e := p.overview(ctx, plan.ID)
	if e != nil {
		return PlanResult{}, e
	}
	if number(row["status"]) != int64(status) {
		return PlanResult{}, badPlan
	}
	items, e := plan.overviewCases(row, len(plan.Batch.Cases))
	if e != nil {
		return PlanResult{}, e
	}
	if _, e = batchCases(items, plan.Batch.Cases, true); e != nil {
		return PlanResult{}, e
	}
	job, items, e := plan.batchJob(row)
	if e != nil {
		return PlanResult{}, e
	}
	jobState := number(job["status"])
	passed := status == 2 && row["isPass"] == true && jobState == 2
	out := slices.Clone(plan.Batch.Cases)
	for i, item := range items {
		m := &out[i]
		m.Job = str(job["jobId"])
		s := Plan{CaseCode: m.Code, Rounds: m.Total, ScriptSHA256: m.SHA}
		rounds, _, err := p.itemRecords(ctx, s, m.Remote, m.Job, item, jobState, passed)
		if err != nil {
			return PlanResult{}, err
		}
		m.Completed = new(int)
		m.State = "interrupted"
		for j, r := range rounds {
			round := teamrounds.Round{Number: j + 1, Job: m.Job, Remote: m.Remote, Status: str(r["status"]),
				Source: str(r["status_source"]), Started: str(r["started_at"]), Ended: str(r["ended_at"])}
			m.Rounds = append(m.Rounds, round)
			switch round.Status {
			case "passed":
				*m.Completed++
			case "failed":
				m.State = "failed"
			}
		}
		// A failed sibling does not erase this case's own completed log.
		// A missing/NT case or a contradictory case status never passes.
		if *m.Completed == m.Total && number(item["status"]) == 3 && number(item["totalRounds"]) == int64(m.Total) {
			m.State = "completed"
		}
	}
	if !out.Valid(plan.Rounds, true, true) {
		return PlanResult{}, fmt.Errorf("无效的团队脚本批次回执")
	}
	plan.Batch.Cases = out
	return PlanResult{Passed: out.Passed(), Success: passed && out.Complete()}, nil
}
