//go:build decklab_registry_slice

package stationcore

import (
	"encoding/json"
	"regexp"

	"decklab/mcp-gateway/internal/stationcases"
	"decklab/mcp-gateway/internal/stationtask"
)

// A request ID locates the private journal. It cannot authorize a chip
// exception by itself. The Web runner saves its intent before dispatch.
var planChildRequest = regexp.MustCompile(`^case-([0-9a-f]{24})-[1-9][0-9]{0,2}$`)

func (c *teamCase) bindPlan(j *job) error {
	serial, request := j.target.serial(), j.admission.RequestID
	if m := planChildRequest.FindStringSubmatch(request); m != nil {
		reply, err := j.s.registry.Receipt(j.r.ctx, stationtask.ReceiptQuery{Actor: j.r.actor, TaskID: &m[1], Serial: &serial})
		if err != nil {
			return err
		}
		if err := c.bindIntent(reply.Task, j, m[1]); err != nil {
			return err
		}
	}
	if c.plan.Project == "Debian" {
		if j.target.b == nil {
			return problem(409, "无法核对 Debian 项目的实板型号")
		}
		return c.plan.BindProjectBoard(c.item, text(j.target.b.info, "model"), &c.environment)
	}
	if !c.environment.Release && j.target.b != nil && stationcases.OtherChip(c.plan.Project, stationcases.BoardChip(text(j.target.b.info, "model"))) {
		return problem(409, "项目与当前板卡芯片不符，未核对到适用的发版步骤")
	}
	return nil
}

func (c *teamCase) bindIntent(t *stationtask.TaskReceipt, j *job, parent string) error {
	invalid := problem(409, "原计划、板卡连接或当前步骤已变化，未下发团队用例")
	serial := j.target.serial()
	if t == nil || t.ID != parent || t.Kind != "case-plan" || t.Actor != j.r.actor || t.State != "running" || t.CancelRequested ||
		len(t.BoardTargets) != 1 || t.BoardTargets[0] != serial || len(t.Targets) != 1 || t.Targets[0].Serial != serial ||
		t.Targets[0].ConnectionID != j.target.connection() || j.target.b == nil {
		return invalid
	}
	var doc teamIntent
	if json.Unmarshal(t.Result, &doc) != nil || len(doc.Report) == 0 {
		return invalid
	}
	row := doc.Report[len(doc.Report)-1]
	if row.Batch != 0 || row.Position != 0 {
		return invalid
	}
	if row.Check == "" {
		return nil
	}
	steps := doc.Plan.Steps
	if doc.Expanded != nil {
		steps = doc.Expanded
	}
	if row.Step != len(doc.Report) || row.Step > len(steps) || row.Kind != "titanx" || row.State != "running" ||
		row.Device == "" || row.Device != c.plan.Code || len(row.Attempts) == 0 ||
		row.OS != "debian" || row.Medium != stationcases.ReleaseMedium(row.Check, row.Chip) || !stationcases.ReleaseBoard(text(j.target.b.info, "model"), row.Chip) {
		return invalid
	}
	intent := row.Attempts[len(row.Attempts)-1]
	for _, earlier := range row.Attempts[:len(row.Attempts)-1] {
		if earlier.Purpose != "os" || earlier.Channel == "titanx" {
			return invalid
		}
	}
	gate := stationcases.DebianCheck(steps, row.Step-1)
	if intent.Channel != "titanx" || intent.Status != "submitting" || intent.Request != j.admission.RequestID ||
		gate < 0 || doc.Report[gate].Step != gate+1 || doc.Report[gate].Kind != "check" || doc.Report[gate].State != "completed" || doc.Report[gate].OSID != "debian" {
		return invalid
	}
	step := steps[row.Step-1]
	if step.CaseID != row.ID || step.CaseCode != row.Code || step.Project != row.Project || step.BoardSHA != c.boardSHA || step.ScriptSHA != c.approvedSHA ||
		row.SHA != c.plan.ScriptSHA256 || row.Target != c.item["target"] {
		return invalid
	}
	env, err := c.plan.BindRelease(c.platform, step, row.Chip, row.Check, c.item)
	if err != nil {
		return err
	}
	c.environment = env
	if step.Temporary != nil {
		c.uploadBoot = step.Temporary.BootID
	}
	return nil
}

type teamIntent struct {
	Plan     stationcases.StepPlan   `json:"case_plan"`
	Expanded []stationcases.PlanStep `json:"expanded_steps"`
	Report   []struct {
		Step                               int
		Batch                              int `json:"team_batch"`
		Position                           int `json:"batch_index"`
		Rounds                             int `json:"total_rounds"`
		Kind, State, Chip, Project, Target string
		Check                              string `json:"release_check"`
		OS                                 string `json:"required_system"`
		OSID                               string `json:"os_id"`
		Device                             string `json:"device_code"`
		Medium                             string `json:"required_medium"`
		ID                                 string `json:"case_id"`
		Code                               string `json:"case_code"`
		SHA                                string `json:"script_sha256"`
		Attempts                           []struct {
			Task                     string `json:"task_id"`
			Request                  string `json:"request_id"`
			Status, Channel, Purpose string
		}
	}
}
