//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"errors"
	"time"

	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/strictjson"
)

func (r request) canFlash() bool {
	if r.share != "" || r.connection != "" {
		return false
	}
	if r.owner || r.actor != "web" {
		return r.owner || r.flashMaintainer
	}
	// A browser collaborator runs as web. The private Web transport must
	// supply the named member and the maintainer decision for this action.
	return r.scoped && r.member != nil && r.generation == 0 && r.flashMaintainer && r.allFlash
}
func (s *Station) skipVerification(r request) (int, object, error) {
	if !r.canFlash() {
		return 403, nil, problem(403, "跳过验证需要目标板卡的维护权限")
	}
	if !r.only("id", "action", "target_id", "target_generation") || !taskID.MatchString(text(r.data, "id")) {
		return 400, nil, problem(400, "invalid flash verification request")
	}
	q := stationtask.FlashPrepare{Action: "execute-skip", Actor: r.actor, TaskID: text(r.data, "id"), TargetID: text(r.data, "target_id"), Generation: text(r.data, "target_generation"), Serial: text(r.data, "serial"), Maintainer: r.flashMaintainer}
	if _, e := s.registry.Prepare(r.ctx, q); e != nil {
		return 0, nil, e
	}
	s.jobs.mu.Lock()
	j := s.jobs.active[q.TaskID]
	s.jobs.mu.Unlock()
	if j != nil && j.verify != nil {
		if e := j.verify.Request(); e != nil {
			return 0, nil, flashError(e)
		}
	}
	receipt, e := s.readJob(r, q.TaskID)
	return 200, receipt, e
}

func (s *Station) executeFlash(r request) (int, object, error) {
	if !r.canFlash() {
		return 403, nil, problem(403, "普通刷机需要目标板卡的维护者授权或工位主访问身份。")
	}
	d := r.data
	if !r.only("plan_id", "binding_revision", "target_id", "target_generation", "retain_backup", "temporary_snapshot", "prepare_for_review") || d["connection_id"] != nil || !requestPattern.MatchString(text(d, "request_id")) || !taskID.MatchString(text(d, "plan_id")) {
		return 400, nil, problem(400, "flash tasks accept only a fixed plan and board binding")
	}
	identity := object{"serial": d["serial"], "plan_id": d["plan_id"], "binding_revision": d["binding_revision"], "target_id": d["target_id"], "target_generation": d["target_generation"]}
	for _, k := range []string{"retain_backup", "temporary_snapshot", "prepare_for_review"} {
		if v, ok := d[k]; ok {
			if _, valid := v.(bool); !valid {
				return 400, nil, problem(400, k+" must be boolean")
			}
			if v == true {
				identity[k] = true
			}
		}
	}
	q := stationtask.FlashPrepare{Action: "execute-match", Actor: r.actor, Maintainer: r.flashMaintainer, RequestID: text(d, "request_id"), InputDigest: fingerprint(stationconfig.CompactASCII(identity)), PlanID: text(d, "plan_id"), BindingRevision: 1}
	old, e := s.registry.Prepare(r.ctx, q)
	if e != nil {
		return 0, nil, e
	}
	if old.TaskID != nil {
		return s.acceptedFlash(r, *old.TaskID)
	}
	if d["prepare_for_review"] == true {
		return 409, nil, problem(409, "准备设备需要可在写入前暂停确认的计划，请重新预览")
	}
	a, e := s.newDiskAttempt(r, q)
	if e != nil {
		return 0, nil, e
	}
	a.prefix = "execute-"
	if r.actor != "web" {
		a.q.ClientID = ""
	}
	a.q.Action = "execute-plan"
	reply, e := s.registry.Prepare(r.ctx, a.q)
	if e != nil {
		return 0, nil, e
	}
	raw, e := strictjson.Decode(reply.Plan)
	plan, ok := raw.(object)
	if e != nil || !ok || plan["plan_id"] != q.PlanID || !stationtask.ValidDigest(text(plan, "digest")) || plan["binding_digest"] != stationflash.BindingDigest(a.binding(), []string{s.config.FlashProgram}) {
		return 409, nil, problem(409, "flash binding changed; refresh the preview")
	}
	if intent := child(plan, "intent"); stationflash.CardMode(text(intent, "mode")) {
		if d["retain_backup"] == true || d["temporary_snapshot"] == true {
			return 400, nil, problem(400, "制卡不支持备份板载固件。")
		}
		if e := a.checkCardChoice(s, r, intent); e != nil {
			return 409, nil, e
		}
		if !sameSelectedCard(a.cardInventory, child(child(plan, "executor_plan"), "media")) {
			return 409, nil, problem(409, "制卡介质已变化，请重新预览。")
		}
	}
	if d["retain_backup"] == true && stationflash.SnapshotInspection(plan) == nil {
		return 409, nil, problem(409, "this plan cannot read a verified NOR snapshot")
	}
	a.q.PlanDigest = text(plan, "digest")
	a.q.Details, e = flashDocument(object{"plan": stationflash.Preview(plan, q.PlanID, a.q.PlanDigest), "retain_backup": d["retain_backup"] == true, "temporary_snapshot": d["temporary_snapshot"] == true}, 48<<10)
	if e != nil {
		return 0, nil, e
	}
	attempt := writeAttempt{diskAttempt: a, recorded: plan}
	return a.launch(s, r, attempt.run)
}

type writeAttempt struct {
	*diskAttempt
	recorded         object
	componentResults object
	claimed          []string
	progress         *stationflash.WriteProgress
	systemOS         string
	systemWritten    bool
}

func (w *writeAttempt) run(j *job) error {
	result, err := w.perform(j)
	return w.complete(j, result, err)
}
func (w *writeAttempt) complete(j *job, result object, err error) error {
	ctx := context.WithoutCancel(j.ctx)
	q := w.record("finish")
	if confirmedCleanup(err) && !j.s.registry.Lost() {
		for _, id := range w.claimed {
			if e := j.s.artifacts.Finish(ctx, id, w.q.TaskID, false); e != nil {
				err = &stationflash.Failure{Status: 503, Message: "source release not confirmed; check flash recovery", CleanupUnknown: true}
				break
			}
		}
	}
	if result != nil {
		allowed := object{}
		for _, k := range []string{"write_result", "ec_result", "verify_result", "boot_result", "written_bytes", "verified_bytes", "readback_bytes", "verification_scope", "media_result"} {
			if v, ok := result[k]; ok {
				allowed[k] = stationflash.Public(v)
			}
		}
		if w.componentResults != nil {
			allowed["component_results"] = w.componentResults
		}
		if err == nil {
			allowed["ok"] = true
			if w.systemOS != "" {
				allowed["system_os"] = w.systemOS
			}
			if w.systemWritten {
				if status := w.restoreSSH(j, result, child(w.recorded, "intent")["reset_after"] == true); status != nil {
					allowed["ssh_key_restore"] = status
				}
			}
		}
		var e error
		q.Result, e = flashDocument(allowed, 16384)
		if e != nil && err == nil {
			err = e
		}
	}
	return w.finish(j, q, err)
}

func (w *writeAttempt) details(j *job, m object) error {
	q := w.record("details")
	var e error
	q.Details, e = flashDocument(m, 64<<10)
	if e != nil {
		return e
	}
	return w.persist(j, q)
}
func (w *writeAttempt) event(j *job, component string) stationflash.EventSink {
	sink := w.events(j)
	return func(m object) error {
		if component != "" {
			m["component"] = component
		}
		if e := sink(m); e != nil {
			return e
		}
		if m["event"] != "progress" && m["event"] != "phase" {
			return nil
		}
		p := object{"done": 0, "total": 0, "phase": "flash", "event": m["event"]}
		for _, k := range []string{"phase", "done", "total", "storage", "partition", "component", "partition_done", "partition_total", "step_started_ms", "bytes_per_second"} {
			if m[k] != nil {
				p[k] = m[k]
			}
		}
		switch p["phase"] {
		case "writing":
			w.progress.Measure(p, time.Now())
		case "verifying", "verifying-system", "verifying-nor":
			// Ordinary readback follows the component write. The next
			// component, if any, crosses a fresh dispatch boundary.
			// Card writers finish every segment before the optional readback, even on K1.
			if w.profile["ram_loader_protocol"] != stationflash.K1NOR || stationflash.CardMode(text(child(w.recorded, "intent"), "mode")) {
				j.endStorageWrite()
			}
		}
		delete(p, "event")
		q := w.record("progress")
		var e error
		q.Progress, e = flashDocument(p, 4096)
		if e != nil {
			return e
		}
		return w.persist(j, q)
	}
}
func (w *writeAttempt) call(j *job, req object, component string) (object, error) {
	w.progress = stationflash.NewWriteProgress(child(w.recorded, "executor_plan"))
	op := "execute"
	if req["card_plan"] != nil {
		op = "media-execute"
	}
	result, e := j.flashCall(op, req, time.Hour, func() error { return w.check(j) }, w.event(j, component))
	if e != nil {
		var failed *stationflash.Failure
		if errors.As(e, &failed) {
			return failed.Outcome, e
		}
		return nil, e
	}
	if plan := child(req, "card_plan"); plan != nil {
		receipt, e := stationflash.CardReceipt(plan, result)
		if e != nil {
			return nil, e
		}
		result["media_result"] = receipt
		return result, nil
	}
	if result["ok"] != true || result["write_result"] != "completed" {
		return result, problem(502, "flash executor did not confirm all planned writes")
	}
	// Check each component before moving to the next one. A conflicting
	// firmware receipt must stop the OS write and remain visible.
	if !stationflash.ConfirmsEC(child(req, "plan"), result) {
		return result, problem(502, "flash executor EC result differs from the preview")
	}
	if result["verify_result"] == "skipped" && !j.verify.Requested() {
		result["verify_result"] = "unavailable"
		return result, problem(502, "flash verification skipped without an operator request")
	}
	if child(w.recorded, "intent")["verify"] == "required" && result["verify_result"] != "verified" && result["verify_result"] != "skipped" {
		return result, problem(502, "required flash verification did not pass")
	}
	if result["boot_result"] == nil {
		result["boot_result"] = "not-requested"
	}
	return result, nil
}
