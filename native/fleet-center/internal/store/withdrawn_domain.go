package store

import (
	"bytes"
	"context"
	"crypto/x509"
	"database/sql"
	"errors"
)

// For lost installations the operator first retires the exact old node.
// Only after confirming that the former serving key is gone and fetching
// the signed public CRL may the operator release the remaining DNS hold.
// A delayed retry only reads the old receipt, even after a new enrollment.
func (s *Store) releaseWithdrawnDomain(ctx context.Context, tx *sql.Tx, req ReclaimRequest, out *NameRelease) error {
	domain := StationDomain(req.Name, req.Zone)
	var done bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM station_domain_releases
        WHERE node=? AND domain=? AND next_name='')`, req.NodeID, domain).Scan(&done)
	if err != nil {
		return err
	}
	if done {
		out.DomainReleased = true
		return nil
	}
	if busy, err := unsettledNode(ctx, tx, req.NodeID); err != nil {
		return err
	} else if busy {
		return &Error{409, "node-has-unsettled-allocations"}
	}
	now := s.now()
	var until int64
	err = tx.QueryRowContext(ctx, `SELECT reserved_until FROM station_certificate_names
        WHERE name=? AND node=? AND position IS NULL`, domain, req.NodeID).Scan(&until)
	if errors.Is(err, sql.ErrNoRows) || err == nil && until <= now.Unix() {
		return &Error{409, "station-domain-hold-changed"}
	}
	if err != nil {
		return err
	}
	ca := req.IssuingCA
	issuer := digest(string(ca.Raw))
	invalid := &Error{409, "station-domain-crl-unconfirmed"}
	var der []byte
	var number int64
	err = tx.QueryRowContext(ctx, `SELECT number,der FROM station_crls WHERE issuer=? AND der IS NOT NULL`, issuer).Scan(&number, &der)
	if errors.Is(err, sql.ErrNoRows) {
		return invalid
	}
	if err != nil {
		return err
	}
	list, err := x509.ParseRevocationList(der)
	if err != nil || digest(string(der)) != req.WithdrawnCRL || list.Number == nil || !list.Number.IsInt64() || list.Number.Int64() != number ||
		list.ThisUpdate.After(now) || !now.Before(list.NextUpdate) || !ca.IsCA || ca.KeyUsage&x509.KeyUsageCRLSign == 0 ||
		now.Before(ca.NotBefore) || !now.Before(ca.NotAfter) || !bytes.Equal(ca.RawSubject, list.RawIssuer) || list.CheckSignatureFrom(ca) != nil {
		return invalid
	}
	revoked := map[string]int64{}
	for _, entry := range list.RevokedCertificateEntries {
		revoked[entry.SerialNumber.Text(16)] = entry.RevocationTime.Unix()
	}
	rows, err := tx.QueryContext(ctx, `SELECT issuer,serial,expires,revoked FROM station_leaves
        WHERE node=? AND expires>? AND EXISTS (SELECT 1 FROM json_each(station_leaves.dns) WHERE value=?)`, req.NodeID, now.Unix(), domain)
	if err != nil {
		return err
	}
	defer rows.Close()
	var latest int64
	for rows.Next() {
		var key, serial string
		var expiry, stamp int64
		if err := rows.Scan(&key, &serial, &expiry, &stamp); err != nil {
			return err
		}
		if key != issuer || stamp <= 0 || revoked[serial] != stamp {
			return invalid
		}
		latest = max(latest, expiry)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if latest < until {
		return invalid
	}
	out.DomainReleaseReady = true
	if !req.Apply {
		return nil
	}
	if err := finishDomainRelease(ctx, tx, req.NodeID, domain, "", now.Unix()); err != nil {
		return err
	}
	out.DomainReleased = true
	return nil
}
