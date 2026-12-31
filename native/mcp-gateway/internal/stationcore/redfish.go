//go:build decklab_registry_slice

package stationcore

import (
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationuart"
)

// An observation-only BMC record cannot be claimed. A Redfish-only board
// must match its confirmed registry identity and latest verified system.
// ManagementID is set here, never copied from client data.
func (s *Station) checkClaimBinding(r request, v view, q *stationtask.LeaseRequest) error {
	stale := problem(409, "board connection changed")
	if v.b == nil || v.b.info["serial_source"] == "bmc" && v.b.info["identity_status"] == "provisional" {
		return stale
	}
	if v.a != nil {
		if !v.live() || !s.config.simulated && !stationuart.Attached(s.config.Directory, v.a.port) {
			return stale
		}
		if q.Channel == "" {
			if err := r.checkDesktopInput(v.a); err != nil {
				return err
			}
		}
		if owner := v.a.input.owner(); (q.Channel == "" || q.Channel == "serial") && owner != nil && (q.Channel != "" || !r.owns(owner)) {
			return problem(423, "serial input already owned")
		}
		return nil
	}
	if v.b.info["serial_source"] != "redfish" || v.b.info["identity_status"] != "confirmed" {
		return stale
	}
	c, status := s.managementStatus(v.serial())
	if c == nil || c.Redfish == nil || c.Resource == "" || v.b.info["management_id"] != c.Resource || status["reachable"] != true || status["resource_id"] != c.Resource || !s.current(v) {
		return stale
	}
	q.ManagementID = c.Resource
	return nil
}

func (s *Station) applyBoardLease(r request, v view, q stationtask.LeaseRequest) (stationtask.LeaseReply, error) {
	if q.ManagementID == "" {
		return s.registry.Lease(r.ctx, q)
	}
	return s.registry.ClaimManaged(r.ctx, q, func() (func(), error) {
		if !s.scan.TryLock() {
			return nil, problem(423, "board inventory busy")
		}
		current := q
		if r.ctx.Err() != nil || s.ctx.Err() != nil || v.connection() != q.ConnectionID || s.checkClaimBinding(r, v, &current) != nil || current.ManagementID != q.ManagementID {
			s.scan.Unlock()
			return nil, problem(409, "board management identity changed")
		}
		return s.scan.Unlock, nil
	})
}
