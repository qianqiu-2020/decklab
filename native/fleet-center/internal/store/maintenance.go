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
	Origin     string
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
		err = tx.QueryRowContext(ctx, `SELECT r.serial,r.connection,r.caps,n.seen,n.paused,n.revoked,COALESCE(m.origin,''),
			(SELECT count(*) FROM resources other WHERE other.serial=r.serial)
			FROM resources r JOIN nodes n ON n.id=r.node LEFT JOIN maintenance_origins m ON m.node=n.id
			AND EXISTS(SELECT 1 FROM station_certificate_names a WHERE a.node=m.node AND a.name=m.hostname AND a.position IS NOT NULL)
			WHERE n.project=? AND r.node=? AND r.id=?`,
			project, node, resource).Scan(&result.Serial, &result.Connection, &caps, &seen, &paused, &revoked, &result.Origin, &aliases)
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
		if revoked || paused || seen <= s.cutoff() {
			return MaintenanceTarget{}, &Error{409, "maintenance-station-offline"}
		}
		if !slices.Contains(advertised, MaintainerCapability) {
			return MaintenanceTarget{}, &Error{403, "station-maintenance-not-enabled"}
		}
		if result.Origin == "" {
			return MaintenanceTarget{}, &Error{409, "maintenance-address-unavailable"}
		}
		if aliases != 1 || result.Connection == "" {
			return MaintenanceTarget{}, &Error{409, "maintenance-target-unavailable"}
		}
		return result, nil
	})
}
