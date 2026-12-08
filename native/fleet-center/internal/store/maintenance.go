package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
)

// MaintainerCapability is advertised only for boards whose station owner has
// explicitly opted in to project maintenance access.
const MaintainerCapability = "board-maintainer"

type MaintenanceTarget struct {
	Project    string
	Node       string
	Resource   string
	Serial     string
	Connection string
}

// MaintenanceTarget resolves an exact, fresh station inventory entry in a
// project. A normal shared resource is not an authorization to maintain it.
func (s *Store) MaintenanceTarget(ctx context.Context, token, node, resource string) (MaintenanceTarget, error) {
	return transaction(ctx, s, func(tx *sql.Tx) (MaintenanceTarget, error) {
		var result MaintenanceTarget
		if !validText(node, 128) || !validText(resource, 128) {
			return result, invalid("invalid-maintenance-target")
		}
		project, err := projectFor(ctx, tx, token)
		if err != nil {
			return result, err
		}
		result.Project, result.Node, result.Resource = project, node, resource
		var caps string
		var aliases int
		var seen int64
		var paused, revoked bool
		err = tx.QueryRowContext(ctx, `SELECT r.serial,r.connection,r.caps,n.seen,n.paused,n.revoked,
			(SELECT count(*) FROM resources other WHERE other.serial=r.serial)
			FROM resources r JOIN nodes n ON n.id=r.node WHERE n.project=? AND r.node=? AND r.id=?`,
			project, node, resource).Scan(&result.Serial, &result.Connection, &caps, &seen, &paused, &revoked, &aliases)
		if errors.Is(err, sql.ErrNoRows) {
			return MaintenanceTarget{}, &Error{404, "maintenance-target-not-found"}
		}
		if err != nil {
			return MaintenanceTarget{}, err
		}
		var advertised []string
		if err := json.Unmarshal([]byte(caps), &advertised); err != nil {
			return MaintenanceTarget{}, err
		}
		if !slices.Contains(advertised, MaintainerCapability) {
			return MaintenanceTarget{}, &Error{403, "station-maintenance-not-enabled"}
		}
		if paused || revoked || seen <= s.cutoff() || aliases != 1 || result.Connection == "" {
			return MaintenanceTarget{}, &Error{409, "maintenance-target-unavailable"}
		}
		return result, nil
	})
}
