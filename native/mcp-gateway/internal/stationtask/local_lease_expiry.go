//go:build decklab_registry_slice

package stationtask

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// LeaseExpiry distinguishes a renewed reservation from a stale timer.
type LeaseExpiry struct {
	Released bool
	Next     float64
}

// ExpireIdleLease is collector-only. The timer is a hint, not authorization.
// Recheck the deadline, attachment and exact reservation in the same writer
// transaction as task admission. Never recover a restart or operator fence.
func (r *LocalRegistry) ExpireIdleLease(ctx context.Context, owner LeaseOwner, connection string) (LeaseExpiry, error) {
	if connection == "" || owner.State != "active" || strings.HasPrefix(owner.Actor, "fleet/") {
		return LeaseExpiry{}, nil
	}
	return useLocalOp(ctx, r, true, "lease-expiry", func(ctx context.Context, db *sql.Conn) (LeaseExpiry, error) {
		return desktopTransaction(ctx, db, func(tx *sql.Tx) (LeaseExpiry, error) {
			now := desktopJournalTime()
			req := boardLeaseRequest{Action: "expire", Serial: owner.Serial, Channel: owner.Channel, Actor: "service", Reason: "idle lease expired"}
			table, where, args := req.leaseTarget()
			if owner.Channel != "" {
				where += " AND connection_id=?"
				args = append(args, connection)
			}
			var row boardLeaseRow
			err := tx.QueryRowContext(ctx, "SELECT id,generation,state,expires FROM "+table+" o WHERE "+where+`
    AND id=? AND generation=? AND actor=? AND client_id=?
    AND (state='active' OR (state='recovery' AND EXISTS(
     SELECT 1 FROM events e WHERE e.serial=o.serial AND e.ts=o.updated AND e.actor='service'
     AND e.action='input-expired' AND e.detail=o.id)))`,
				append(args, owner.ID, owner.Generation, owner.Actor, owner.ClientID)...).Scan(&row.ID, &row.Generation, &row.State, &row.expires)
			if errors.Is(err, sql.ErrNoRows) {
				return LeaseExpiry{}, nil
			}
			if err != nil {
				return LeaseExpiry{}, err
			}
			if row.expires > now {
				// Renewal can commit before its caller publishes the new deadline.
				return LeaseExpiry{Next: row.expires}, nil
			}
			if err := boardValidateTarget(ctx, tx, owner.Serial, connection); err != nil {
				return LeaseExpiry{}, err
			}
			if err := releaseBoardLease(ctx, tx, req, &row, now); err != nil {
				return LeaseExpiry{}, err
			}
			return LeaseExpiry{Released: true}, nil
		})
	})
}
