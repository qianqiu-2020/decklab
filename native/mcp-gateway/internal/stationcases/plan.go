package stationcases

import (
	"context"
	"regexp"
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
	jobID        = regexp.MustCompile("^[A-Za-z0-9_-]{1,100}$")
	badPlan      = &Error{409, "平台保存的计划与选择不一致"}
)

type Plan struct {
	Name, Code, CaseCode, ScriptSHA256 string
	VisualSHA256, Project              string
	CaseID, ID                         int64
	Rounds                             int
	Batch                              *BatchPlan
	release                            *releaseScript
	boardModel                         string
	requestedChip                      string // Only set if this draft explicitly selected a platform chip.
}

func Terminal(status int) bool { return status == 2 || status == -2 || status == -3 }
func (p *Platform) State(ctx context.Context, tid int64) (int, error) {
	row, err := p.overview(ctx, tid)
	if err != nil {
		return 0, err
	}
	return int(number(row["status"])), nil
}

// PlanResult keeps the platform verdict separate from the number of verified
// rounds. A failed job cannot become successful by reading its log.
type PlanResult struct {
	Rounds  []object
	Passed  int
	Success bool
}

// TerminalResults can also retain completed rounds from a stopped personal
// script. The fresh overview must match the terminal status already recorded.
func (p *Platform) TerminalResults(ctx context.Context, plan Plan, remote int64, status int) (PlanResult, error) {
	if plan.Batch != nil {
		return p.batchResults(ctx, plan, status)
	}
	if !Terminal(status) || status != 2 && (plan.ScriptSHA256 == "" || plan.VisualSHA256 != "") {
		return PlanResult{}, badPlan
	}
	rounds, confirmed, err := p.personalRecords(ctx, plan, remote, status)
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
