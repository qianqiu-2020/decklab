//go:build decklab_registry_slice

package stationcore

import (
	"encoding/json"

	"decklab/mcp-gateway/internal/stationtask"
)

// This private route is only called by the authenticated Web runner. It
// cannot submit a child action. All children use the regular public routes.
func (s *Station) casePlanJournal(r request) (int, object, error) {
	m := r.data
	if !r.managesCases() || r.share != "" || r.connection != "" || r.caseSerial != "" && r.caseSerial != text(m, "serial") {
		return 403, nil, problem(403, "需要当前板卡的用例管理权限")
	}
	if m["action"] == "checkpoint" {
		progress, _ := json.Marshal(m["progress"])
		report, _ := json.Marshal(m["report"])
		active, e := s.registry.PlanCheckpoint(r.ctx, text(m, "task_id"), r.actor, text(m, "state"), text(m, "outcome"), text(m, "message"), progress, report)
		return 200, object{"active": active}, e
	}
	definition, _ := m["plan"].(object)
	steps, _ := definition["steps"].([]any)
	if text(m, "key") == "" || text(m, "connection_id") == "" || text(m, "serial") == "" ||
		m["action"] != "image" && (m["action"] != "start" || !requestPattern.MatchString(text(m, "request_id")) || len(steps) == 0) {
		return 400, nil, problem(400, "invalid test plan request")
	}
	v, e := r.target(s)
	if e != nil || v.byPort() || !v.live() || !s.current(v) || v.serial() != text(m, "serial") || v.connection() != text(m, "connection_id") {
		return 409, nil, problem(409, "请选择当前已识别的板卡连接")
	}
	if m["action"] == "image" {
		image, err := s.registry.PlanImage(r.ctx, v.serial())
		if err != nil {
			return 503, nil, err
		}
		return 200, object{"image": image}, nil
	}
	digest, e := s.registry.Digest(r.ctx, object{"kind": "case-plan", "serial": v.serial(), "connection_id": v.connection(), "key": m["key"], "plan": definition})
	if e != nil {
		return 400, nil, e
	}
	raw, _ := json.Marshal(definition)
	var flat json.RawMessage
	if expanded, ok := m["expanded_steps"].([]any); ok {
		if len(expanded) <= len(steps) || len(expanded) > 32 {
			return 400, nil, problem(400, "invalid step count")
		}
		steps = expanded
		flat, _ = json.Marshal(steps)
	}
	result, e := s.registry.AdmitPlan(r.ctx, stationtask.PlanAdmission{
		Actor: r.actor, Client: r.client, TaskID: randomID(), RequestID: text(m, "request_id"),
		Digest: digest, Serial: v.serial(), ConnectionID: v.connection(), Steps: len(steps), Definition: raw, Expanded: flat,
	})
	if e != nil {
		return 409, nil, e
	}
	return 200, object{"task_id": result.TaskID, "replayed": result.Replayed}, nil
}
