package stationapi

import (
	"context"
	"net/url"
)

// User confirmations update an existing task. Reconcile a missing response
// only by reading that task. Never retry a write or accept a sibling device.
func (s *Session) updateUSB(ctx context.Context, v flashScope, fields Object, id, code string, confirmed func(Object) bool) (Object, error) {
	matches := func(response Object) bool {
		t := obj(response, "task")
		if t["id"] != id || t["kind"] != "flash" || !confirmed(t) {
			return false
		}
		targets := list(t, "flash_targets")
		if len(targets) != 1 {
			return false
		}
		a, _ := targets[0].(Object)
		return a["target_id"] == v.ID && (a["generation"] == v.Generation || obj(t, "flash")["prepared_target_generation"] == v.Generation)
	}
	result, _, f := s.command(ctx, "/api/flash-selection", fields)
	if f == nil && matches(result) {
		return result, nil
	}
	if f != nil && (f.Rejected || !f.Attempted) {
		return nil, f
	}
	m, e := s.read(ctx, "/api/task", url.Values{"id": {id}, "target_id": {v.ID}})
	if e == nil && matches(m) {
		return m, nil
	}
	return nil, failure(code, "Could not confirm the update. Read original task "+id)
}
