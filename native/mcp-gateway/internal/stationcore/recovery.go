//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/strictjson"
)

type principal struct{ actor, serial string }

var operatorID = regexp.MustCompile(`^(?:shared-agent|collaborator)/[0-9a-f]{16}$`)

func (r *request) readPrincipal(raw string) error {
	if raw == "" {
		return nil
	}
	decoded, e := strictjson.Decode([]byte(raw))
	value, ok := decoded.(object)
	who := text(value, "actor")
	serial, valid := value["serial"].(string)
	if e != nil || !ok || len(value) != 2 || !operatorID.MatchString(who) || !valid || len(serial) > 100 {
		return problem(400, "invalid recovery maintainer")
	}
	if r.connection != "" || who != r.actor && !(r.actor == "web" && strings.HasPrefix(who, "collaborator/")) {
		return problem(403, "recovery actor mismatch")
	}
	r.principal = &principal{who, serial}
	return nil
}
func (p *principal) covers(ids []string) bool {
	if len(ids) == 0 {
		return false
	}
	for _, id := range ids {
		if id == "" || p.serial != "" && p.serial != id {
			return false
		}
	}
	return true
}
func pendingRecovery(row *stationtask.TaskReceipt) bool {
	if row == nil || row.State == "queued" || row.State == "running" {
		return false
	}
	var result, flash object
	if len(row.Result) > 0 && json.Unmarshal(row.Result, &result) != nil {
		return false
	}
	if len(row.Flash) > 0 && json.Unmarshal(row.Flash, &flash) != nil {
		return false
	}
	return result["recovery_confirmation"] == nil && flash["recovery_confirmation"] == nil && (result["cleanup_confirmed"] == false || flash["cleanup_confirmed"] == false || flash["recovery_required"] == true)
}
func (s *Station) authorizeRecovery(r request, ids []string, taskID, holder string) error {
	if r.principal == nil {
		if r.actor != "web" || r.connection != "" {
			return problem(403, "operator confirmation required")
		}
		return nil
	}
	if !r.principal.covers(ids) {
		return problem(403, "recovery requires permission on every affected board")
	}
	center := problem(403, "此占用来自中心分配，请在中心处理")
	if strings.HasPrefix(holder, "fleet/") {
		return center
	}
	if holder != r.principal.actor && strings.HasPrefix(holder, "shared-agent/") {
		held, e := s.grants.CenterActor(r.ctx, holder)
		if e != nil {
			return e
		}
		if held {
			return center
		}
	}
	for _, id := range ids {
		data, e := s.registry.Lease(r.ctx, stationtask.LeaseRequest{Action: "status", Serial: id, Actor: "web", TaskID: taskID, CenterHold: true})
		if e != nil {
			return problem(503, "cannot verify allocation ownership")
		}
		if data.CenterHold {
			return center
		}
	}
	return nil
}

// Keep the named maintainer visible while the journal retains its owner-only
// transition. If the audit write fails, never retry a committed recovery.
func (s *Station) noteRecovery(r request, ids []string, kind, id string, data object) {
	if r.principal == nil {
		return
	}
	detail := []rune(kind + " " + id + ": " + strings.TrimSpace(text(r.data, "reason")))
	data["recovered_by"] = r.principal.actor
	for _, serial := range ids {
		_, e := s.registry.Terminal(context.WithoutCancel(r.ctx), stationtask.TerminalRequest{Action: "event", Serial: serial, Actor: r.principal.actor, Event: "maintainer-recovery", Detail: string(detail[:min(2048, len(detail))])})
		if e != nil {
			data["audit_pending"] = true
		}
	}
}
func (s *Station) recoverJob(r request) (object, error) {
	if !r.owner && r.principal == nil {
		return nil, problem(403, "operator confirmation required")
	}
	id := text(r.data, "id")
	force, ok := r.data["force"].(bool)
	if _, exists := r.data["force"]; exists && !ok {
		return nil, problem(400, "invalid force flag")
	}
	rev, ok := r.data["expected_updated"].(json.Number)
	updated, err := rev.Float64()
	reason := text(r.data, "reason")
	if !ok || err != nil || !utf8.ValidString(reason) {
		return nil, problem(400, "expected original task revision and reason")
	}
	q := stationtask.ReceiptQuery{TaskID: &id, Actor: "web", HideBatches: !r.owner || r.principal != nil}
	before, err := s.registry.Receipt(r.ctx, q)
	if err != nil {
		return nil, err
	}
	if before.Status != 200 || before.Task == nil {
		return nil, problem(404, "task not found")
	}
	row := before.Task
	if err = s.authorizeRecovery(r, row.BoardTargets, id, row.Actor); err != nil {
		return nil, err
	}
	s.jobs.mu.Lock()
	active := s.jobs.active[id] != nil
	s.jobs.mu.Unlock()
	if active {
		return nil, problem(409, "task worker is still active; cancel it first")
	}
	if force && (row.State != "running" && row.State != "queued") {
		return nil, problem(409, "task has already ended")
	}
	changed, e := s.registry.Recover(r.ctx, stationtask.OperationRecovery{TaskID: id, Actor: "web", ExpectedUpdated: &updated, Stopped: force || r.data["process_stopped_confirmed"] == true, Reason: reason, Force: force})
	if e != nil {
		return nil, e
	}
	if !changed {
		return nil, problem(409, "operation changed")
	}
	data := object{"ok": true}
	s.noteRecovery(r, row.BoardTargets, "task", id, data)
	after, e := s.registry.Receipt(r.ctx, q)
	if e != nil || after.Task == nil {
		return nil, problem(503, "operation recorded; read the original receipt")
	}
	data["task"] = after.Task
	return data, nil
}

var attributionID = regexp.MustCompile("^[0-9a-f]{16}$")

func (r *request) attribution(raw, creator string) error {
	bad := problem(400, "invalid terminal attribution")
	if creator != "" {
		if !attributionID.MatchString(creator) || raw != "" {
			return bad
		}
		r.share = creator
	}
	if raw == "" {
		return nil
	}
	decoded, e := strictjson.Decode([]byte(raw))
	m, ok := decoded.(object)
	label := text(m, "name")
	name := strings.TrimSpace(label)
	if e != nil || !ok || len(m) != 2 || !attributionID.MatchString(text(m, "id")) || name == "" || utf8.RuneCountInString(name) > 64 || strings.ContainsFunc(label, func(r rune) bool { return unicode.Is(unicode.C, r) }) {
		return bad
	}
	r.member = object{"id": m["id"], "name": name}
	return nil
}
