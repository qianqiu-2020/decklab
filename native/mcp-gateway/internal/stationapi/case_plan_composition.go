package stationapi

import (
	"context"
	"errors"
	"reflect"

	"decklab/mcp-gateway/internal/stationcases"
)

func ParseMixedCase(name string, steps any) (CasePlan, error) {
	definition, err := stationcases.ParseMixedCase(name, steps)
	return CasePlan(definition), err
}

type MixedStep struct {
	ID       string
	Revision int64
	Name     string
	Index    int
}

func (s *Session) mixedLibrary(ctx context.Context) ([]any, error) {
	library, err := s.Get(ctx, Attachment{}, "/api/board-test-cases", nil)
	if err != nil {
		return nil, errors.New("无法读取混合用例")
	}
	return list(library, "cases"), nil
}

func mixedSnapshot(rows []any, id string, revision int64) (CasePlan, error) {
	item := byID(rows, id)
	saved, _ := number64(item, "revision")
	if item["kind"] != "mixed" || saved != revision {
		return CasePlan{}, errors.New("混合用例已删除或版本已变更，请重新预检")
	}
	return ParseMixedCase(str(item, "name"), item["steps"])
}

// Expand before review and again on start. Keep the submitted references
// in the parent task for exact request recovery. The flat execution list uses
// the existing per-step checks, handoffs, stop rules and one attempt budget.
func (s *Session) ExpandPlan(ctx context.Context, plan CasePlan) (CasePlan, map[int]MixedStep, error) {
	var library []any
	var groups map[int]MixedStep
	out := CasePlan{Name: plan.Name}
	for _, step := range plan.Steps {
		if step.Kind != "mixed" {
			out.Steps = append(out.Steps, step)
			continue
		}
		if groups == nil {
			var err error
			library, err = s.mixedLibrary(ctx)
			if err != nil {
				return CasePlan{}, nil, err
			}
			groups = make(map[int]MixedStep)
		}
		ref, err := mixedSnapshot(library, step.CaseID, step.Revision)
		if err != nil {
			return CasePlan{}, nil, err
		}
		for j, child := range ref.Steps {
			groups[len(out.Steps)] = MixedStep{step.CaseID, step.Revision, ref.Name, j + 1}
			out.Steps = append(out.Steps, child)
		}
		if len(out.Steps) > 32 {
			return CasePlan{}, nil, errors.New("展开混合用例后最多允许 32 步")
		}
	}
	if groups == nil {
		return plan, nil, nil
	}
	validated, err := ParseCasePlan(out)
	return validated, groups, err
}

func (p *PlanReview) LinkMixed(groups map[int]MixedStep) {
	p.groups = groups
	for i, g := range groups {
		row := p.Items[i]
		row["mixed_id"], row["mixed_revision"], row["mixed_name"], row["mixed_step"] = g.ID, g.Revision, g.Name, g.Index
	}
}

func (r *planRun) verifyMixed(step CaseStep) error {
	g, ok := r.review.groups[len(r.report)-1]
	if !ok {
		return nil
	}
	rows, err := r.session.mixedLibrary(r.ctx)
	if err != nil {
		return err
	}
	plan, err := mixedSnapshot(rows, g.ID, g.Revision)
	if err != nil {
		return err
	}
	if len(plan.Steps) < g.Index || !reflect.DeepEqual(plan.Steps[g.Index-1], step) {
		return errors.New("混合用例步骤与预检不一致")
	}
	return nil
}
