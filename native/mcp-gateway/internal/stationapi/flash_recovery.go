package stationapi

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
)

// Recovery must work with a disconnected USB target. The saved generation
// is matched against the task and never replaced by a new device scan.
func (s *Session) confirmWorker(ctx context.Context, args Object, image bool) (Object, error) {
	id, attempt := str(args, "task_id"), str(args, "attempt_id")
	reason := strings.TrimSpace(str(args, "reason"))
	if args["confirm_stopped"] != true || !receiptID.MatchString(id) || attempt == "" || reason == "" || len(reason) > 2048 || strings.ContainsFunc(reason, func(c rune) bool { return c < 32 || c >= 127 && c <= 159 }) {
		return nil, errors.New("Review the task, attempt ID and operator's reason before confirming that the original worker stopped")
	}
	target := obj(args, "target")
	var v flashScope
	if image {
		if s.actor != "web" {
			return nil, errOwner
		}
		target = nil
	} else {
		var e error
		v, e = s.flashScope(ctx, target, false, true)
		if e != nil {
			return nil, e
		}
	}
	unlock, e := s.server.writes.try(s.operationKey("flash-recovery:" + id))
	if e != nil {
		return nil, e
	}
	defer unlock()
	fields := v.fields()
	fields["id"] = id
	if sn := str(target, "serial"); sn != "" {
		fields["serial"] = sn
	}
	valid := func(t Object) bool {
		f := obj(t, "flash")
		if t["id"] != id || f["attempt_id"] != attempt {
			return false
		}
		if image {
			return t["kind"] == "image-prepare"
		}
		if v.ID == "" {
			return true
		}
		for _, item := range list(t, "flash_targets") {
			row, _ := item.(Object)
			if row["target_id"] == v.ID && (row["generation"] == v.Generation || f["prepared_target_generation"] == v.Generation || f["target_generation"] == v.Generation) {
				return true
			}
		}
		return false
	}
	read := func() (Object, error) {
		query := v.fields()
		query["id"] = id
		delete(query, "target_generation")
		if sn := str(target, "serial"); sn != "" {
			query["serial"] = sn
		}
		resp, e := s.Get(ctx, Attachment{}, "/api/task", query)
		if e != nil {
			return nil, e
		}
		row := obj(resp, "task")
		if !valid(row) {
			return nil, failure("stale", "Select the original recovery task, attempt ID and USB attachment")
		}
		return row, nil
	}
	orig, e := read()
	if e != nil {
		return nil, e
	}
	actor := "web"
	if s.actor != "web" {
		actor = str(orig, "actor")
	}
	matches := func(t Object) bool {
		if !valid(t) || actor == "" || t["state"] != orig["state"] || t["kind"] != orig["kind"] || !reflect.DeepEqual(t["outcome"], orig["outcome"]) {
			return false
		}
		f := obj(t, "flash")
		proof := obj(f, "recovery_confirmation")
		if proof == nil {
			proof = obj(obj(t, "result"), "recovery_confirmation")
		}
		return f["recovery_required"] != true && (proof["attempt_id"] == nil || proof["attempt_id"] == attempt) && proof["actor"] == actor && proof["reason"] == reason && (proof["process_stopped_confirmed"] == true || proof["confirmed_stopped"] == true)
	}
	if matches(orig) {
		return Object{"ok": true, "task": orig}, nil
	}
	if obj(orig, "flash")["recovery_required"] != true || !slices.Contains([]string{"failed", "interrupted", "cancelled", "completed"}, str(orig, "state")) {
		return nil, errors.New("The reviewed attempt has no pending recovery")
	}
	fields["reason"], fields["confirm_stopped"], fields["attempt_id"] = reason, true, attempt
	route := "/api/flash-recovery"
	if image {
		route = "/api/image-prepare"
		delete(fields, "id")
		fields["action"], fields["task_id"] = "recover", id
	}
	doc, _, f := s.command(ctx, route, fields)
	if f == nil && matches(obj(doc, "task")) {
		return doc, nil
	}
	if f != nil && (f.Rejected || !f.Attempted) {
		return nil, f
	}
	if row, e := read(); e == nil && matches(row) {
		return Object{"ok": true, "task": row}, nil
	}
	if image {
		return nil, failure("image-recovery-unconfirmed", "Confirmation uncertain. Read original image task "+id+" before acting")
	}
	return nil, failure("flash-recovery-unconfirmed", "Confirmation uncertain. Read original flash task "+id+" before acting")
}
