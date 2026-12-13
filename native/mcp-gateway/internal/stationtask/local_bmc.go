//go:build decklab_registry_slice

package stationtask

import (
	"context"
	"database/sql"
	"encoding/json"
	"regexp"
)

var redfishResource = regexp.MustCompile("^redfish(:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|-(processor|slot):[0-9a-f]{64})$")

// RegisterManaged never refreshes the last seen time or replaces facts from
// UART. Both providers use the observation-only insert transaction, which
// also rejects a conflict and returns an existing row unchanged.
func (r *LocalRegistry) RegisterManaged(ctx context.Context, serial, provider, resource, hostname string, valid func() bool) (*BoardRecord, error) {
	info := map[string]string{"serial": serial, "serial_source": provider, "management_id": resource}
	req := IdentityRequest{Serial: serial}
	switch {
	case provider == "bmc":
		req.Action = "register-observed-bmc"
		info["identity_status"], info["hostname"] = "provisional", hostname
	case provider == "redfish" && redfishResource.MatchString(resource):
		req.Action = "bind"
		info["identity_status"] = "confirmed"
	default:
		return nil, &QueueFailure{400, "invalid management identity"}
	}
	req.Info, _ = json.Marshal(info)
	if e := validateBoardIdentity(req); e != nil {
		return nil, e
	}
	return useLocal(ctx, r, true, func(ctx context.Context, db *sql.Conn) (*BoardRecord, error) {
		return desktopTransaction(ctx, db, func(tx *sql.Tx) (*BoardRecord, error) {
			if !valid() {
				return nil, &QueueFailure{409, "board configuration changed"}
			}
			return registerObservedBMC(ctx, tx, req, desktopJournalTime())
		})
	})
}

// ClaimManaged waits for the existing registry writer before taking the
// short attachment guard. The guard only tries the scan lock, so it cannot
// wait behind a scan already entering the registry.
func (r *LocalRegistry) ClaimManaged(ctx context.Context, q LeaseRequest, guard func() (func(), error)) (LeaseReply, error) {
	if q.ManagementID == "" || q.Action != "claim" {
		return LeaseReply{}, &QueueFailure{400, "invalid management claim"}
	}
	return useLocal(ctx, r, true, func(ctx context.Context, c *sql.Conn) (LeaseReply, error) {
		release, e := guard()
		if e != nil {
			return LeaseReply{}, e
		}
		defer release()
		return mutateBoardLease(ctx, c, q)
	})
}
