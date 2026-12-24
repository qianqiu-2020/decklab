package store

import (
	"context"
	"crypto/x509"
	"database/sql"
	"encoding/pem"
	"errors"
	"time"
)

// Revocation identifies an issued leaf by its canonical hex serial number.
// Revoked is the time of revocation in Unix seconds.
type Revocation struct {
	Serial  string
	Revoked int64
}

type CRLIssuer interface {
	Issuer
	CRLURL() string
	IssuerID() string
	Issued(*x509.Certificate) bool
	RevocationList(int64, time.Time, []Revocation) ([]byte, error)
}

var errLeaf = errors.New("invalid station certificate history")

// Retain the signed DNS set, not the requested set or a mutable node label.
// Old versions have at most the last response per station. Do not invent
// serials for missing records or attribute a previous CA's leaves to this CA.
func rememberLeaf(ctx context.Context, tx *sql.Tx, ca CRLIssuer, node string, cert Certificate, importing bool) error {
	block, _ := pem.Decode([]byte(cert.Chain))
	if block == nil || block.Type != "CERTIFICATE" {
		return errLeaf
	}
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil || leaf.SerialNumber.Sign() <= 0 || leaf.NotAfter.Unix() != cert.Expires {
		return errLeaf
	}
	if !ca.Issued(leaf) {
		if importing {
			return nil
		}
		return errLeaf
	}
	if !importing && ca.CRLURL() != "" && (len(leaf.CRLDistributionPoints) != 1 || leaf.CRLDistributionPoints[0] != ca.CRLURL()) {
		return errLeaf
	}
	dns, err := canonicalJSON(leaf.DNSNames)
	if err != nil {
		return err
	}
	key, serial, fingerprint := ca.IssuerID(), leaf.SerialNumber.Text(16), digest(string(leaf.Raw))
	res, err := tx.ExecContext(ctx, `INSERT INTO station_leaves(issuer,serial,node,fingerprint,dns,expires)
		VALUES(?,?,?,?,?,?) ON CONFLICT(issuer,serial) DO NOTHING`, key, serial, node, fingerprint, dns, cert.Expires)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 1 {
		return err
	}
	if !importing {
		return errLeaf
	}
	var same bool
	if err := tx.QueryRowContext(ctx, `SELECT node=? AND fingerprint=? AND dns=? AND expires=? AND revoked=0
		FROM station_leaves WHERE issuer=? AND serial=?`, node, fingerprint, dns, cert.Expires, key, serial).Scan(&same); err != nil {
		return err
	}
	if !same {
		return errLeaf
	}
	return nil
}

// PrepareStationCRL upgrades the legacy response cache while holding the
// same SQLite lock as issuance. Import only verifiable, unexpired leaves.
func (s *Store) PrepareStationCRL(ctx context.Context, ca CRLIssuer) error {
	_, err := transaction(ctx, s, func(tx *sql.Tx) ([]byte, error) {
		now := s.now()
		type cached struct{ node, payload string }
		rows, err := tx.QueryContext(ctx, "SELECT node,response FROM station_certificates")
		items, err := readRows(rows, err, func(row *sql.Rows) (cached, error) {
			var c cached
			err := row.Scan(&c.node, &c.payload)
			return c, err
		})
		if err != nil {
			return nil, err
		}
		for _, c := range items {
			var result Certificate
			if err := decodeJSON(c.payload, &result); err != nil {
				return nil, err
			}
			if result.Expires <= now.Unix() {
				continue
			}
			if err := rememberLeaf(ctx, tx, ca, c.node, result, true); err != nil {
				return nil, err
			}
		}
		// A legacy process can retire a node during rollback without
		// updating the ledger. The CSR cache can disappear independently.
		rows, err = tx.QueryContext(ctx, `SELECT DISTINCT l.node FROM station_leaves l JOIN nodes n ON l.node=n.id
			WHERE n.revoked=1 AND l.revoked=0 AND l.expires>?`, now.Unix())
		retired, err := readRows(rows, err, func(row *sql.Rows) (string, error) {
			var id string
			err := row.Scan(&id)
			return id, err
		})
		if err != nil {
			return nil, err
		}
		for _, id := range retired {
			if err := revokeLeaves(ctx, tx, id, "", now.Unix()); err != nil {
				return nil, err
			}
		}
		return signedCRL(ctx, tx, ca, now)
	})
	return err
}

// A separate administrative process may retire nodes without loading the CA.
// Null the affected snapshots in the same transaction. No old list can be
// served from an in-process cache after that change commits.
func revokeLeaves(ctx context.Context, tx *sql.Tx, node, domain string, now int64) error {
	res, err := tx.ExecContext(ctx, `UPDATE station_leaves SET revoked=? WHERE node=? AND revoked=0 AND expires>?
		AND (?='' OR EXISTS (SELECT 1 FROM json_each(station_leaves.dns) WHERE value=?))`, now, node, now, domain, domain)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE station_crls SET der=NULL WHERE issuer IN
		(SELECT issuer FROM station_leaves WHERE node=? AND revoked=?)`, node, now); err != nil {
		return err
	}
	// A repeated CSR must never revive a withdrawn leaf. The new managed
	// name can be issued at once without hitting the previous CSR's limit.
	_, err = tx.ExecContext(ctx, "DELETE FROM station_certificates WHERE node=?", node)
	return err
}

// StationCRL returns a complete DER list. Most requests are a single read;
// concurrent refreshes recheck the persisted version under the write lock.
func (s *Store) StationCRL(ctx context.Context, ca CRLIssuer) ([]byte, error) {
	var der []byte
	now := s.now().Unix()
	err := s.db.QueryRowContext(ctx, `SELECT der FROM station_crls WHERE issuer=? AND issued<=? AND refresh>? AND der IS NOT NULL`, ca.IssuerID(), now, now).Scan(&der)
	if err == nil && len(der) > 0 {
		return der, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	return transaction(ctx, s, func(tx *sql.Tx) ([]byte, error) { return signedCRL(ctx, tx, ca, s.now()) })
}

func signedCRL(ctx context.Context, tx *sql.Tx, ca CRLIssuer, now time.Time) ([]byte, error) {
	key := ca.IssuerID()
	var number, issued, refresh int64
	var der []byte
	err := tx.QueryRowContext(ctx, "SELECT number,issued,refresh,der FROM station_crls WHERE issuer=?", key).Scan(&number, &issued, &refresh, &der)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if issued > now.Unix() {
		return nil, errors.New("station CRL clock moved backwards")
	}
	if len(der) > 0 && refresh > now.Unix() {
		return der, nil
	}
	// A revoked serial must appear on a full CRL issued after its
	// certificate expires. Use this issuer's last issuance time, not
	// wall-clock age, so even a long outage preserves that final entry.
	if _, err := tx.ExecContext(ctx, `DELETE FROM station_leaves WHERE issuer=? AND
		((revoked=0 AND expires<=?) OR expires<?)`, key, now.Unix(), issued); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, "SELECT serial,revoked FROM station_leaves WHERE issuer=? AND revoked>0 ORDER BY serial", key)
	entries, err := readRows(rows, err, func(row *sql.Rows) (Revocation, error) {
		var v Revocation
		err := row.Scan(&v.Serial, &v.Revoked)
		return v, err
	})
	if err != nil {
		return nil, err
	}
	next := max(number+1, now.UnixMilli())
	if next <= number {
		return nil, errors.New("invalid station CRL number")
	}
	der, err = ca.RevocationList(next, now, entries)
	if err != nil {
		return nil, err
	}
	list, err := x509.ParseRevocationList(der)
	if err != nil || list.Number == nil || !list.Number.IsInt64() || list.Number.Int64() != next ||
		list.ThisUpdate.Unix() != now.Unix() || !list.NextUpdate.After(now) {
		return nil, errors.New("invalid station CRL")
	}
	refresh = min(now.Add(30*time.Minute).Unix(), list.NextUpdate.Unix())
	_, err = tx.ExecContext(ctx, `INSERT OR REPLACE INTO station_crls(issuer,number,issued,refresh,der) VALUES(?,?,?,?,?)`, key, next, now.Unix(), refresh, der)
	return der, err
}
