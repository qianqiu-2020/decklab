//go:build decklab_registry_slice

package stationtitanx

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"decklab/mcp-gateway/internal/stationaccess"
)

// ErrWorkerBusy means an idle workstation could not be verified yet.
var ErrWorkerBusy = errors.New("原工位板卡尚未确认空闲，请稍后重试")

// RetireLab revokes only the per-board credentials recorded by the retired
// worker. Never use its slots for a new assignment or rewrite the old record.
func (s Station) RetireLab(ctx context.Context, grants *stationaccess.Store) error {
	path := filepath.Join(s.Base, "titanx-worker.json")
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	lock, err := s.lock(ctx)
	if err != nil {
		return err
	}
	defer lock.Close()
	ids, err := s.oldWorkerGrants(ctx, grants)
	if err != nil {
		return err
	}
	if len(ids) == 0 {
		return nil
	}
	if s.Devices == nil {
		return ErrWorkerBusy
	}
	// The personal inventory is a display summary and treats absent activity
	// flags as false. Require explicit idle evidence for each live old grant,
	// including on an offline board or when the collector is an older version.
	boards, err := s.Devices(ctx)
	if err != nil {
		return ErrWorkerBusy
	}
	seen := map[string]bool{}
	for _, b := range boards {
		sn := str(b["serial"])
		if _, ok := ids[sn]; !ok {
			continue
		}
		input, hasInput := b["input_owner"]
		op, hasOp := b["operation"]
		if seen[sn] || !confirmed(b) || b["registry_degraded"] == true ||
			!hasInput || input != nil || !hasOp || op != nil ||
			b["busy"] != false || b["session_active"] != false || b["task_busy"] != false {
			return ErrWorkerBusy
		}
		seen[sn] = true
	}
	if len(seen) != len(ids) {
		return ErrWorkerBusy
	}
	issuer := ""
	for _, id := range ids {
		if _, err := grants.Revoke(ctx, id, false, &issuer); err != nil {
			return err
		}
	}
	return nil
}

// WorkerWarning is a read-only check for the owner. A partially saved
// assignment must be inspected before the personal worker can run.
func (s Station) WorkerWarning(ctx context.Context, grants *stationaccess.Store) string {
	ids, err := s.oldWorkerGrants(ctx, grants)
	switch {
	case err != nil:
		return "旧执行器授权记录无法核实。请由工位主用户核对旧记录，暂勿手动删除。"
	case len(ids) != 0:
		return "旧执行器授权尚未收回。请先确认原板卡空闲并等待复查。"
	default:
		return ""
	}
}

func (s Station) oldWorkerGrants(ctx context.Context, grants *stationaccess.Store) (map[string]string, error) {
	state, err := load(filepath.Join(s.Base, "titanx-worker.json"))
	if err != nil || state == nil {
		return nil, err
	}
	slots, tokens := obj(state["slots"]), obj(state["tokens"])
	if len(state) != 2 || slots == nil || validSlots(slots) != nil || tokens == nil || len(slots) != len(tokens) {
		return nil, invalidState
	}

	// Check the entire record before the first revocation. The old worker
	// issued unnamed, non-expiring device grants directly on the station.
	ids := map[string]string{}
	for _, v := range slots {
		sn := str(v)
		token := str(tokens[sn])
		if grants == nil || !workerToken(token) {
			return nil, invalidState
		}
		g, err := grants.Lookup(ctx, token, "", nil)
		if errors.Is(err, stationaccess.ErrDenied) {
			continue // Already revoked or no longer in this grant store.
		}
		if err != nil {
			return nil, err
		}
		if g.Scope != "device" || g.Serial != sn || g.Issuer != "" || g.Fleet != nil ||
			g.Name != "" || g.Role != "" || g.Expires != nil || g.Key != "" || g.Connection != "" {
			return nil, invalidState
		}
		ids[sn] = g.ID
	}
	return ids, nil
}
