//go:build decklab_registry_slice

package stationcore

import (
	"decklab/mcp-gateway/internal/stationtask"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
)

// Match the submitted attachment against the held task, not a fresh USB
// scan. Recovery is also needed when a board has been unplugged.
func (s *Station) recoverFlash(r request) (object, error) {
	m := r.data
	id, attempt, target, generation := text(m, "id"), text(m, "attempt_id"), text(m, "target_id"), text(m, "target_generation")
	reason := strings.TrimSpace(text(m, "reason"))
	serial := text(m, "serial")
	if r.connection != "" || !r.owner && r.principal == nil && (r.actor == "web" || !r.flashMaintainer) {
		return nil, problem(403, "flash recovery requires a board maintainer grant")
	}
	if !r.only("id", "attempt_id", "confirm_stopped", "reason", "target_id", "target_generation") || m["kind"] != nil || m["connection_id"] != nil || m["execution_lease"] != nil || m["request_id"] != nil || !taskID.MatchString(id) || attempt == "" || reason == "" || len(reason) > 2048 || m["confirm_stopped"] != true || strings.ContainsFunc(reason, func(c rune) bool { return c < 32 || c >= 127 && c <= 159 }) {
		return nil, problem(400, "invalid flash recovery confirmation")
	}
	if target != "" && !taskID.MatchString(target) || generation != "" && !taskID.MatchString(generation) {
		return nil, problem(400, "invalid USB target")
	}
	if r.actor != "web" && target != "" && generation == "" {
		return nil, problem(409, "USB flash recovery requires the original attachment")
	}
	lookup := stationtask.ReceiptQuery{Actor: r.actor, TaskID: &id, TargetID: optional(target), HideBatches: !r.owner || r.principal != nil}
	if r.principal != nil {
		lookup.Actor = "web"
	}
	before, e := s.registry.Receipt(r.ctx, lookup)
	if e != nil {
		return nil, e
	}
	if before.Status != 200 || before.Task == nil {
		return nil, problem(404, "flash task not found")
	}
	row := before.Task
	var f object
	if json.Unmarshal(row.Flash, &f) != nil || f["attempt_id"] != attempt {
		return nil, problem(409, "select the original flash attempt for recovery")
	}
	delegated := r.principal != nil && (r.actor == "web" || r.actor != row.Actor)
	if delegated {
		if e = s.authorizeRecovery(r, row.BoardTargets, id, row.Actor); e != nil {
			return nil, e
		}
	} else if r.actor != "web" && (r.actor != row.Actor || !r.flashMaintainer || serial == "" || generation == "" || target == "") {
		return nil, problem(403, "USB flash recovery requires a board maintainer grant and the original attachment")
	}
	if serial != "" && !slices.Contains(row.BoardTargets, serial) {
		return nil, problem(409, "select the original board for recovery")
	}
	if target == "" {
		return s.recoverBoardCase(r, row, f, serial)
	}
	matched := false
	for _, a := range row.FlashTargets {
		if a.TargetID == target && (generation == "" || a.Generation == generation || f["prepared_target_generation"] == generation || f["target_generation"] == generation) {
			matched = true
		}
	}
	if !matched {
		return nil, problem(409, "USB flash recovery requires the original attachment")
	}
	s.jobs.mu.Lock()
	active := s.jobs.active[id] != nil
	s.jobs.mu.Unlock()
	if active {
		return nil, problem(409, "task worker is still active; cancel it first")
	}
	q := stationtask.FlashPrepare{Actor: lookup.Actor, TaskID: id, TargetID: target, Attempt: attempt, Reason: reason, Stopped: true, Generation: generation}
	if q.Actor != "web" {
		q.Serial, q.Maintainer = serial, true
	}
	reply, e := s.confirmFlash(r, q, f, row.Kind)
	if e != nil {
		return nil, e
	}
	if reply.Workspace != "" {
		s.cleanupFlash(reply.Workspace)
	}
	result := object{"ok": true}
	if delegated {
		s.noteRecovery(r, row.BoardTargets, "flash", id, result)
	}
	after, e := s.registry.Receipt(r.ctx, lookup)
	if e != nil || after.Task == nil {
		return nil, problem(503, "confirmation recorded; read the original flash task")
	}
	result["task"] = after.Task
	return result, nil
}

func (s *Station) confirmFlash(r request, q stationtask.FlashPrepare, f object, kind string) (out stationtask.PrepareReply, e error) {
	db, ctx := s.registry, r.ctx
	switch {
	case f["native_execute"] == "native-ready-flash-v1" || kind == "flash-preview" && f["native_preview"] == "native-ready-flash-preview-v1":
		prefix := "execute-"
		if kind == "flash-preview" {
			prefix = "preview-"
		}
		held, e := db.Prepare(ctx, stationtask.FlashPrepare{Action: prefix + "claims", Actor: q.Actor, Maintainer: q.Maintainer, Serial: q.Serial, TaskID: q.TaskID})
		if e != nil {
			return out, e
		}
		if held.Claims == nil {
			return out, problem(503, "could not verify reserved images")
		}
		q.Action, q.Claims = prefix+"recover", *held.Claims
		e = s.artifacts.WithClaims(q.Claims, true, func() error {
			var err error
			out, err = db.Prepare(ctx, q)
			return err
		})
		return out, e
	case f["native_prepare"] == "native-storage-inventory-v1":
		q.Action = "recover"
	case f["native_ram_boot"] == "native-ready-ram-boot-v1":
		q.Action = "ram-recover"
	case f["native_stream"] == "native-url-stream-v1":
		q.Action = "stream-recover"
	case f["native_eeprom"] == "native-flash-eeprom-read-v1":
		q.Action = "recover"
		return db.EEPROM(ctx, q)
	case f["native_priority"] == "native-boot-priority-v1":
		q.Action = "priority-recover"
	case f["native_calibration"] == "native-usb-calibration-v1":
		if !r.owner {
			return out, problem(403, "this USB maintenance task requires the station owner")
		}
		q.Action = "calibrate-recover"
	default:
		_, e = db.Probe(ctx, stationtask.FlashProbe{Action: "recover", Actor: q.Actor, Maintainer: q.Maintainer, Serial: q.Serial, Generation: q.Generation, TaskID: q.TaskID, TargetID: q.TargetID, Attempt: q.Attempt, Reason: q.Reason, Stopped: true})
		return out, e
	}
	return db.Prepare(ctx, q)
}

func (s *Station) recoverBoardCase(r request, task *stationtask.TaskReceipt, f object, serial string) (object, error) {
	if f["native_team"] != nil {
		return s.recoverTeam(r, task)
	}
	if serial == "" || task.Kind != "board-test" || f["case_run"] == nil {
		return nil, problem(409, "select the original board case attempt for recovery")
	}
	v, e := r.target(s)
	if e != nil || v.serial() != serial {
		return nil, problem(409, "select the original board for shell case recovery")
	}
	var result object
	_ = json.Unmarshal(task.Result, &result)
	proof := child(result, "recovery_confirmation")
	revision := task.Updated
	if proof["confirmed_stopped"] == true && proof["reason"] == strings.TrimSpace(text(r.data, "reason")) {
		if old, ok := proof["previous_updated"].(float64); ok {
			revision = old
		}
	}
	r.data = object{"id": task.ID, "expected_updated": json.Number(strconv.FormatFloat(revision, 'g', -1, 64)), "process_stopped_confirmed": true, "reason": r.data["reason"]}
	return s.recoverJob(r)
}
