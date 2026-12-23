package stationcases

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"decklab/mcp-gateway/internal/teamrounds"
)

// Keep omission distinct from null or an empty list. Dropping a requested
// group must never turn one reviewed dispatch into several platform tasks.
func (p *StepPlan) UnmarshalJSON(data []byte) error {
	type plain StepPlan
	var doc struct {
		plain
		Batches json.RawMessage `json:"team_batches"`
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&doc); err != nil {
		return err
	}
	if doc.Batches != nil && (json.Unmarshal(doc.Batches, &doc.TeamBatches) != nil || len(doc.TeamBatches) == 0) {
		return errors.New("请提供非空的用例批次")
	}
	*p = StepPlan(doc.plain)
	return nil
}

func (p StepPlan) ValidateBatches() error {
	if p.TeamBatches == nil {
		return nil
	}
	if len(p.TeamBatches) == 0 || slices.ContainsFunc(p.Steps, func(s PlanStep) bool { return s.Kind == "mixed" }) {
		return errors.New("合批计划不能含有会改变步骤编号的混合用例")
	}
	last := 0
	for _, group := range p.TeamBatches {
		if len(group) < 2 || len(group) > teamrounds.BatchLimit || group[0] <= last {
			return errors.New("每批需要 2 至 16 个按原顺序连续的步骤，批次之间不能重叠")
		}
		ids, codes := map[string]bool{}, map[string]bool{}
		project, rounds := "", 0
		for j, n := range group {
			if n < 1 || n > len(p.Steps) || n != group[0]+j {
				return errors.New("请按原计划中连续的步骤号填写批次")
			}
			step := p.Steps[n-1]
			rounds += step.Rounds
			code := strings.ToLower(step.CaseCode)
			if step.Kind != "titanx" || !teamrounds.CaseCode(step.CaseCode) || step.BoardSHA == "" || step.Project == "" || step.Temporary != nil ||
				len(step.Systems) > 0 || step.Rounds < 1 || rounds > teamrounds.StandardLimit || ids[step.CaseID] || codes[code] || j > 0 && project != step.Project {
				return errors.New("仅可合并同项目、不同编号、指定原码和摘要的板端脚本，每批最多 100 轮。系统检查和临时上传请单独执行")
			}
			last, project, ids[step.CaseID], codes[code] = n, step.Project, true, true
		}
	}
	return nil
}

// BatchAt accepts a zero-based step and returns one-based public positions.
func (p StepPlan) BatchAt(i int) (int, int) {
	for b, group := range p.TeamBatches {
		if pos := slices.Index(group, i+1); pos >= 0 {
			return b + 1, pos + 1
		}
	}
	return 0, 0
}
