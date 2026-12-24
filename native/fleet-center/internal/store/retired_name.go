package store

import (
	"context"
	"crypto/x509"
	"database/sql"
	"errors"
)

// Keep the original credential on a revoked node. This makes a lost unenroll
// reply safe to retry even after a different node has claimed the same label.
func retireNode(ctx context.Context, tx *sql.Tx, id string, now int64) error {
	if err := revokeLeaves(ctx, tx, id, "", now); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE nodes SET revoked=1,paused=1 WHERE id=?", id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM resources WHERE node=?", id); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "DELETE FROM maintenance_origins WHERE node=?", id)
	return err
}

func unsettledNode(ctx context.Context, tx *sql.Tx, id string) (bool, error) {
	var busy bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM allocations WHERE node=? AND state!='released'
		UNION ALL SELECT 1 FROM commands WHERE node=? AND status IN ('queued','sent'))`, id, id).Scan(&busy)
	return busy, err
}

// releaseRetiredName detaches a settled self-enrollment without transferring
// its certificate. Only an explicit exit or a verified operator release may
// make the label available before the old DNS reservation expires.
func releaseRetiredName(ctx context.Context, tx *sql.Tx, id string, now int64, allowIPOnly bool) error {
	var name string
	err := tx.QueryRowContext(ctx, `SELECT e.name FROM station_self_enrollments e JOIN nodes n ON n.id=e.node
		WHERE e.node=? AND n.revoked=1`, id).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	// An administrative revocation may leave a pending physical recovery.
	// ResolveRetired will try again when the last allocation is settled.
	if busy, err := unsettledNode(ctx, tx, id); err != nil || busy {
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO station_name_releases(node,name,released_at,allow_ip_only) VALUES(?,?,?,?)", id, name, now, allowIPOnly); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM station_self_enrollments WHERE node=?", id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE station_certificate_names SET position=NULL WHERE node=?", id); err != nil {
		return err
	}
	if err := releaseAddresses(ctx, tx, id); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "DELETE FROM station_certificate_names WHERE node=? AND reserved_until<=?", id, now)
	return err
}

// Reconcile only the requested label. Older centers left retired identities
// in the unique index, even if they never received a certificate.
func reconcileRetiredName(ctx context.Context, tx *sql.Tx, name string, now int64) error {
	var id string
	err := tx.QueryRowContext(ctx, `SELECT e.node FROM station_self_enrollments e JOIN nodes n ON n.id=e.node
		WHERE e.name=lower(?) AND n.revoked=1`, name).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return releaseRetiredName(ctx, tx, id, now, false)
}

// stationNameAvailable checks both namespaces. An inactive but unexpired DNS
// reservation is not an address that can be assigned to a new station.
func stationNameAvailable(ctx context.Context, tx *sql.Tx, name, zone, except string, now int64) (available bool, domainAfter int64, err error) {
	err = tx.QueryRowContext(ctx, `SELECT NOT EXISTS(
		SELECT 1 FROM nodes WHERE revoked=0 AND lower(name)=? AND id<>?
		UNION ALL SELECT 1 FROM station_self_enrollments WHERE name=? AND node<>?)`, name, except, name, except).Scan(&available)
	if err != nil || zone == "" {
		return available, 0, err
	}
	var deferred bool
	err = tx.QueryRowContext(ctx, `SELECT c.reserved_until,
		COALESCE(c.position IS NULL AND n.revoked=1 AND r.name=? AND r.allow_ip_only=1,0)
		FROM station_certificate_names c LEFT JOIN nodes n ON n.id=c.node
		LEFT JOIN station_name_releases r ON r.node=c.node
		WHERE c.name=? AND c.node<>? AND (c.position IS NOT NULL OR c.reserved_until>?)`, name, StationDomain(name, zone), except, now).Scan(&domainAfter, &deferred)
	if errors.Is(err, sql.ErrNoRows) {
		return available, 0, nil
	}
	if err != nil {
		return false, 0, err
	}
	return available && deferred, domainAfter, nil
}

// ReclaimRequest is local to the center operator. Bind the decision to the
// exact registration and heartbeat observed with "nodes", never to a label
// or a DHCP address alone.
type ReclaimRequest struct {
	NodeID, Project, Name, Zone string
	LastSeen                    int64
	Apply                       bool
	// Only a separate operator decision on a previously retired station
	// may release a legacy hold. No signing key is used by this command.
	WithdrawnCRL string
	IssuingCA    *x509.Certificate
}

type NameRelease struct {
	NodeID              string `json:"node_id"`
	Name                string `json:"name"`
	LastSeen            int64  `json:"last_seen"`
	ReleasedAt          int64  `json:"released_at"`
	NameAvailable       bool   `json:"name_available"`
	DomainReservedUntil int64  `json:"domain_reserved_until"`
	DomainReleaseReady  bool   `json:"domain_release_ready,omitempty"`
	DomainReleased      bool   `json:"domain_released,omitempty"`
}

// ReclaimStationName handles lost workstation data. Unlike revoke-node, it
// must not interrupt a connected station or send an allocation into recovery.
func (s *Store) ReclaimStationName(ctx context.Context, req ReclaimRequest) (NameRelease, error) {
	if !validText(req.NodeID, 128) || !validText(req.Project, 128) || !dnsLabel.MatchString(req.Name) || req.LastSeen < 0 {
		return NameRelease{}, invalid("invalid-station-release")
	}
	if req.Zone != "" {
		domain := StationDomain(req.Name, req.Zone)
		if literal, err := CertificateName(domain); err != nil || domain != literal {
			return NameRelease{}, invalid("invalid-station-dns-zone")
		}
	}
	return transaction(ctx, s, func(tx *sql.Tx) (NameRelease, error) {
		out := NameRelease{NodeID: req.NodeID, Name: req.Name, LastSeen: req.LastSeen}
		var revoked, registered, released bool
		var issued int64
		err := tx.QueryRowContext(ctx, `SELECT n.revoked, e.node IS NOT NULL, coalesce(r.allow_ip_only,0),
			coalesce(r.released_at,0),coalesce(c.issued,0)
			FROM nodes n LEFT JOIN station_self_enrollments e ON e.node=n.id AND e.name=n.name
			LEFT JOIN station_name_releases r ON r.node=n.id AND r.name=n.name
			LEFT JOIN station_certificates c ON c.node=n.id
			WHERE n.id=? AND n.project=? AND n.name=? AND n.seen=? AND n.pool='personal'
			AND (e.node IS NOT NULL OR (n.revoked=1 AND r.node IS NOT NULL))`,
			req.NodeID, req.Project, req.Name, req.LastSeen).Scan(&revoked, &registered, &released, &out.ReleasedAt, &issued)
		if errors.Is(err, sql.ErrNoRows) {
			return out, &Error{409, "station-registration-changed"}
		}
		if err != nil {
			return out, err
		}
		now := s.now().Unix()
		if req.WithdrawnCRL != "" || req.IssuingCA != nil {
			if !released || registered || !revoked || req.Zone == "" || req.WithdrawnCRL == "" || req.IssuingCA == nil {
				return out, &Error{409, "station-domain-retirement-required"}
			}
			if err := s.releaseWithdrawnDomain(ctx, tx, req, &out); err != nil {
				return out, err
			}
		} else if !released {
			if cutoff := s.cutoff(); !revoked && (req.LastSeen == 0 || req.LastSeen > cutoff || issued > cutoff) {
				return out, &Error{409, "station-not-confirmed-offline"}
			}
			busy, err := unsettledNode(ctx, tx, req.NodeID)
			if err != nil {
				return out, err
			}
			if busy {
				return out, &Error{409, "node-has-unsettled-allocations"}
			}
			free, _, err := stationNameAvailable(ctx, tx, req.Name, req.Zone, req.NodeID, now)
			if err != nil {
				return out, err
			}
			if !free {
				return out, &Error{409, "station-name-in-use"}
			}
			if req.Apply {
				if registered {
					if err := retireNode(ctx, tx, req.NodeID, now); err != nil {
						return out, err
					}
					if err := releaseRetiredName(ctx, tx, req.NodeID, now, true); err != nil {
						return out, err
					}
				} else if _, err := tx.ExecContext(ctx, "UPDATE station_name_releases SET allow_ip_only=1,released_at=? WHERE node=?", now, req.NodeID); err != nil {
					return out, err
				}
				out.ReleasedAt = now
			}
		}
		out.NameAvailable, out.DomainReservedUntil, err = stationNameAvailable(ctx, tx, req.Name, req.Zone, "", now)
		return out, err
	})
}
