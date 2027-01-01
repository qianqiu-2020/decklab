//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"encoding/json"
	"strconv"

	"decklab/mcp-gateway/internal/stationcases"
	"decklab/mcp-gateway/internal/stationtask"
)

// The child request carries only a group position. Definitions and pins
// always come from the saved parent, never from an unreviewed task-start.
func (j *job) batchCase() (*string, error) {
	r, a := j.r, &j.admission
	if !r.managesCases() || r.caseDebug != nil || a.Proof != nil {
		return nil, problem(403, "批次需要板卡维护权限和已预检的原计划")
	}
	number, e := intField(r.data, "team_batch", 0, 1, 16)
	owner := planChildRequest.FindStringSubmatch(a.RequestID)
	if e != nil || number < 1 || owner == nil || !r.only("source", "team_batch") {
		return nil, problem(400, "批次只接受原计划已核实的步骤")
	}
	c := &teamCase{batch: int(number)}
	return c.match(j, object{"source": "titanx", "serial": a.Serial, "generation": a.ConnectionID, "parent": owner[1], "team_batch": number})
}

func (c *teamCase) batchIntent(ctx context.Context, j *job) (*teamIntent, error) {
	invalid := problem(409, "批次、板卡、原请求或授权已变化，请重新核对原计划")
	serial := j.target.serial()
	m := planChildRequest.FindStringSubmatch(j.admission.RequestID)
	if m == nil || j.target.b == nil || !j.s.current(j.target) {
		return nil, invalid
	}
	reply, err := j.s.registry.Receipt(ctx, stationtask.ReceiptQuery{Actor: j.r.actor, TaskID: &m[1], Serial: &serial})
	if err != nil {
		return nil, err
	}
	t := reply.Task
	if t == nil || t.ID != m[1] || t.Kind != "case-plan" || t.Actor != j.r.actor || t.State != "running" || t.CancelRequested ||
		len(t.BoardTargets) != 1 || t.BoardTargets[0] != serial || len(t.Targets) != 1 || t.Targets[0].Serial != serial ||
		t.Targets[0].ConnectionID != j.target.connection() {
		return nil, invalid
	}
	var doc teamIntent
	if json.Unmarshal(t.Result, &doc) != nil || doc.Expanded != nil || c.batch < 1 || c.batch > len(doc.Plan.TeamBatches) {
		return nil, invalid
	}
	if _, err := stationcases.ParseStepPlan(doc.Plan); err != nil {
		return nil, invalid
	}
	group := doc.Plan.TeamBatches[c.batch-1]
	if len(doc.Report) != group[len(group)-1] {
		return nil, invalid
	}
	for i, prev := range doc.Report[:group[0]-1] {
		if prev.Step != i+1 || prev.State != "completed" || prev.Kind != doc.Plan.Steps[i].Kind {
			return nil, invalid
		}
	}
	for i, n := range group {
		row, step := doc.Report[n-1], doc.Plan.Steps[n-1]
		if row.Step != n || row.Kind != "titanx" || row.State != "running" || row.Batch != c.batch || row.Position != i+1 ||
			row.Rounds != step.Rounds || step.CaseID != row.ID || step.CaseCode != row.Code || step.BoardSHA != row.SHA ||
			step.Project != row.Project || row.Device != c.mapping.Code || row.Target != "board" || len(row.Attempts) != 1 {
			return nil, invalid
		}
		intent := row.Attempts[0]
		// The parent can checkpoint the same accepted child while the
		// collector is verifying the platform. Never accept a replacement.
		submitting := intent.Status == "submitting" && intent.Task == ""
		accepted := j.id != "" && intent.Task == j.id && (intent.Status == "queued" || intent.Status == "running")
		if intent.Purpose != "" || intent.Channel != "titanx" || !submitting && !accepted || intent.Request != j.admission.RequestID {
			return nil, invalid
		}
	}
	return &doc, nil
}

func (c *teamCase) prepareBatch(ctx context.Context, j *job) error {
	doc, err := c.batchIntent(ctx, j)
	if err != nil {
		return err
	}
	var idx *stationcases.ReleaseIndex
	if c.platform.LocalReleaseIndex != nil {
		idx, err = c.platform.LocalReleaseIndex()
		if err != nil {
			return err
		}
	}
	model := text(j.target.b.info, "model")
	chip := stationcases.BoardChip(model)
	scoped, err := idx.ForBatch(doc.Plan, c.batch, model)
	if err != nil {
		return err
	}
	group := doc.Plan.TeamBatches[c.batch-1]
	gate := stationcases.DebianCheck(doc.Plan.Steps, group[0]-1)
	if gate >= 0 && doc.Report[gate].OSID != "debian" {
		return stationcases.ErrReleaseIndex
	}
	var members []stationcases.Plan
	for _, n := range group {
		step, row := doc.Plan.Steps[n-1], doc.Report[n-1]
		id, err := strconv.ParseInt(step.CaseID, 10, 64)
		if err != nil {
			return stationcases.ErrReleaseIndex
		}
		s := teamCase{platform: c.platform, mapping: c.mapping, boardSHA: step.BoardSHA, plan: stationcases.Plan{
			CaseID: id, CaseCode: step.CaseCode, Project: step.Project, Rounds: step.Rounds}}
		if err := s.definition(ctx); err != nil {
			return err
		}
		if s.item["personal"] != true || s.item["projects_explicit"] != true {
			return problem(409, "请核对个人用例的显式项目")
		}
		check := ""
		if gate >= 0 {
			check, err = scoped.ScriptCheck(step, chip, s.item)
			if err != nil {
				return err
			}
		}
		if check != row.Check || row.Medium != "" {
			return stationcases.ErrReleaseIndex
		}
		if check != "" {
			if !scoped.MatchesBoard(check, model) || row.Chip != chip || row.OS != "debian" || !stationcases.ReleaseBoard(model, chip) {
				return stationcases.ErrReleaseIndex
			}
			s.environment, err = s.plan.BindIndexedRelease(scoped, step, chip, check, s.item)
			if err != nil {
				return err
			}
		} else if row.Chip != "" || stationcases.OtherChip(step.Project, chip) {
			return problem(409, "实际板型与项目不符，未核对到适用的发版步骤")
		}
		// Check the union of all requirements on the same boot before
		// creating the plan and again between verification and issue.
		e := s.environment
		c.environment.Debian = c.environment.Debian || e.Debian
		c.environment.GNOME = c.environment.GNOME || e.GNOME
		c.environment.MemoryTool = c.environment.MemoryTool || e.MemoryTool
		if e.Chip != "" {
			if c.environment.Chip != "" && c.environment.Chip != e.Chip {
				return stationcases.ErrReleaseIndex
			}
			c.environment.Chip = e.Chip
		}
		if err := s.plan.BindProjectBoard(s.item, model, &c.environment); err != nil {
			return err
		}
		c.environment.Release = c.environment.Release || e.Release
		members = append(members, s.plan)
	}
	if scoped != idx {
		c.environment.BatchModel = model
	}
	c.plan, err = stationcases.NewBatch(members)
	return err
}
