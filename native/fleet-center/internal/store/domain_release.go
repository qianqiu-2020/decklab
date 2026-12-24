package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// A release is scoped to one self-enrolled node and its former managed
// address, never all names on the same host. A stale retry only reads the
// previous receipt; it cannot change the assignment of the new owner.
func previousRelease(ctx context.Context, tx *sql.Tx, node, next string) (bool, error) {
	var released bool
	err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM station_domain_releases WHERE node=? AND next_name=?)", node, next).Scan(&released)
	return released, err
}

// The caller has authenticated the old node, checked pending work and
// detached exactly this name. A cooperative client has stopped serving
// the old certificate. Keep the original hold for unsupported clients,
// missing issuance records, rotated CAs and administrator-managed names.
func releaseDomain(ctx context.Context, tx *sql.Tx, ca CRLIssuer, node, domain, next string, now time.Time) (bool, error) {
	if domain == "" || ca == nil || ca.CRLURL() == "" {
		return false, nil
	}
	var until int64
	err := tx.QueryRowContext(ctx, `SELECT reserved_until FROM station_certificate_names
		WHERE name=? AND node=? AND position IS NULL`, domain, node).Scan(&until)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if until > now.Unix() {
		var latest int64
		var different bool
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(max(expires),0),COALESCE(max(issuer<>?),0)
			FROM station_leaves WHERE node=? AND expires>? AND EXISTS
			(SELECT 1 FROM json_each(station_leaves.dns) WHERE value=?)`, ca.IssuerID(), node, now.Unix(), domain).Scan(&latest, &different)
		if err != nil || different || latest < until {
			return false, err
		}
	}
	if err := revokeLeaves(ctx, tx, node, domain, now.Unix()); err != nil {
		return false, err
	}
	if _, err := signedCRL(ctx, tx, ca, now); err != nil {
		return false, err
	}
	err = finishDomainRelease(ctx, tx, node, domain, next, now.Unix())
	return err == nil, err
}

func finishDomainRelease(ctx context.Context, tx *sql.Tx, node, domain, next string, now int64) error {
	result, err := tx.ExecContext(ctx, `DELETE FROM station_certificate_names WHERE name=? AND node=? AND position IS NULL`, domain, node)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return &Error{409, "station-registration-changed"}
	}
	_, err = tx.ExecContext(ctx, `INSERT OR REPLACE INTO station_domain_releases(node,domain,next_name,released_at) VALUES(?,?,?,?)`, node, domain, next, now)
	return err
}
