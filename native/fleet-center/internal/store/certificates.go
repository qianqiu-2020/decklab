package store

import (
	"context"
	"database/sql"
	"errors"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"time"
)

var dnsLabel = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
var numericTLD = regexp.MustCompile(`^(?:[0-9]+|0x[0-9a-f]+)$`)

// CertificateName canonicalizes literal IP addresses and DNS names that may
// be assigned by the center operator. Wildcards may only appear in CA policy.
func CertificateName(value string) (string, error) {
	if ip, err := netip.ParseAddr(value); err == nil {
		if ip.IsLoopback() || ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() || ip.Zone() != "" || ip.Is4In6() {
			return "", invalid("invalid-station-certificate-address")
		}
		return ip.String(), nil
	}
	for _, ch := range value {
		if ch > 127 {
			return "", invalid("invalid-station-certificate-address")
		}
	}
	name := strings.ToLower(value)
	labels := strings.Split(name, ".")
	if len(name) > 253 || len(labels) < 2 || numericTLD.MatchString(labels[len(labels)-1]) {
		return "", invalid("invalid-station-certificate-address")
	}
	for _, label := range labels {
		if !dnsLabel.MatchString(label) {
			return "", invalid("invalid-station-certificate-address")
		}
	}
	return name, nil
}

func normalizeCertificateNames(addresses []string) ([]string, error) {
	names := make([]string, 0, len(addresses))
	for _, address := range addresses {
		name, err := CertificateName(address)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	if len(names) > 8 {
		return nil, invalid("too-many-station-certificate-addresses")
	}
	return names, nil
}

func (s *Store) AssignCertificateNames(ctx context.Context, id string, addresses []string) ([]string, error) {
	names, err := normalizeCertificateNames(addresses)
	if err != nil {
		return nil, err
	}
	if !validText(id, 128) {
		return nil, invalid("invalid-text")
	}
	return transaction(ctx, s, func(tx *sql.Tx) ([]string, error) {
		var revoked bool
		err := tx.QueryRowContext(ctx, "SELECT revoked FROM nodes WHERE id=?", id).Scan(&revoked)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, &Error{404, "node-not-found"}
		}
		if err != nil {
			return nil, err
		}
		if revoked && len(names) != 0 {
			return nil, &Error{409, "station-is-retired"}
		}
		if _, err := tx.ExecContext(ctx, "UPDATE station_certificate_names SET position=NULL WHERE node=?", id); err != nil {
			return nil, err
		}
		return names, assignCertificateNames(ctx, tx, id, names, s.now().Unix())
	})
}

func assignCertificateNames(ctx context.Context, tx *sql.Tx, id string, names []string, now int64) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM station_certificate_names WHERE position IS NULL AND reserved_until<=?", now); err != nil {
		return err
	}
	for index, name := range names {
		var owner string
		err := tx.QueryRowContext(ctx, "SELECT node FROM station_certificate_names WHERE name=?", name).Scan(&owner)
		if err == nil && owner != id {
			return &Error{409, "station-certificate-address-already-assigned"}
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO station_certificate_names(name,node,position) VALUES (?,?,?)
				ON CONFLICT(name) DO UPDATE SET position=excluded.position`, name, id, index); err != nil {
			return err
		}
	}
	return nil
}

type Certificate struct {
	Names   []string `json:"names"`
	Chain   string   `json:"chain,omitempty"`
	Root    string   `json:"root,omitempty"`
	Expires int64    `json:"expires,omitempty"`
}

type Issuer interface {
	Allowed(string) bool
	ChainPEM() (root, intermediates string)
	Issue(request string, names []string, now time.Time) (Certificate, error)
}

func (s *Store) StationCertificate(ctx context.Context, token, peer string, csr *string, issuer Issuer) (Certificate, error) {
	return transaction(ctx, s, func(tx *sql.Tx) (Certificate, error) {
		var empty Certificate
		id, _, err := stationFor(ctx, tx, token, false)
		if err != nil {
			return empty, err
		}
		var address string
		err = tx.QueryRowContext(ctx, "SELECT address FROM station_self_enrollments WHERE node=?", id).Scan(&address)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return empty, err
		}
		if address != "" && address != peer {
			return empty, &Error{403, "station-source-address-changed"}
		}
		rows, err := tx.QueryContext(ctx, "SELECT name FROM station_certificate_names WHERE node=? AND position IS NOT NULL ORDER BY position", id)
		names, err := readRows(rows, err, func(row *sql.Rows) (string, error) {
			var name string
			err := row.Scan(&name)
			return name, err
		})
		if err != nil {
			return empty, err
		}
		if address != "" && !slices.Equal(names, []string{address}) {
			return empty, &Error{403, "station-certificate-address-not-allowed"}
		}
		if len(names) == 0 || slices.ContainsFunc(names, func(name string) bool { return !issuer.Allowed(name) }) {
			return empty, &Error{403, "station-certificate-address-not-allowed"}
		}
		if csr == nil {
			return Certificate{Names: names}, nil
		}
		if len(*csr) == 0 || len(*csr) > 8192 || strings.ContainsFunc(*csr, func(r rune) bool { return r > 127 }) {
			return empty, invalid("invalid-station-certificate-request")
		}
		root, chain := issuer.ChainPEM()
		encoded, err := canonicalJSON([]any{*csr, names, root, chain})
		if err != nil {
			return empty, err
		}
		fingerprint := digest(encoded)
		now := s.now()
		var prior, response string
		var issuedAt int64
		err = tx.QueryRowContext(ctx, "SELECT request,issued,response FROM station_certificates WHERE node=?", id).
			Scan(&prior, &issuedAt, &response)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return empty, err
		}
		if err == nil && prior == fingerprint {
			var existing Certificate
			if err := decodeJSON(response, &existing); err != nil {
				return empty, err
			}
			if existing.Expires > now.Unix()+3600 {
				return existing, nil
			}
		}
		if issuedAt > now.Unix()-60 {
			return empty, &Error{429, "station-certificate-rate-limit"}
		}
		result, err := issuer.Issue(*csr, names, now)
		if err != nil {
			return empty, err
		}
		result.Names = names
		payload, err := canonicalJSON(result)
		if err != nil {
			return empty, err
		}
		if _, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO station_certificates VALUES(?,?,?,?)", id, fingerprint, now.Unix(), payload); err != nil {
			return empty, err
		}
		_, err = tx.ExecContext(ctx, `UPDATE station_certificate_names SET reserved_until=max(reserved_until,?)
			WHERE node=? AND position IS NOT NULL`, result.Expires, id)
		return result, err
	})
}
