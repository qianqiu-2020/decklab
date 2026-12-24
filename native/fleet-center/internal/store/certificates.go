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
		// Self-enrollment verified only the station's source IP. The operator may
		// add DNS names, but that IP stays assigned so the HTTPS entry opened by
		// the setup wizard and existing bookmarks keep matching the certificate.
		var enrolled string
		err = tx.QueryRowContext(ctx, "SELECT address FROM station_self_enrollments WHERE node=?", id).Scan(&enrolled)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if enrolled != "" && len(names) != 0 && !slices.Contains(names, enrolled) {
			return nil, &Error{409, "station-self-enrolled-address-required"}
		}
		if _, err := tx.ExecContext(ctx, "UPDATE station_certificate_names SET position=NULL WHERE node=?", id); err != nil {
			return nil, err
		}
		if err := assignCertificateNames(ctx, tx, id, names, s.now().Unix(), ""); err != nil {
			return nil, err
		}
		return names, releaseAddresses(ctx, tx, id)
	})
}

// assignCertificateNames gives names to a station in order. verified is the
// IP the station is connecting from right now, or empty for operator edits.
//
// DNS names are reserved until expiry unless the center explicitly releases
// a managed name after withdrawal and signed revocation of the old leaves.
// IP addresses are not reserved: whoever connects from an IP holds it, and a
// DHCP lease may pass an address to another station at any time.
func assignCertificateNames(ctx context.Context, tx *sql.Tx, id string, names []string, now int64, verified string) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM station_certificate_names WHERE position IS NULL AND reserved_until<=?", now); err != nil {
		return err
	}
	for index, name := range names {
		if err := claimCertificateName(ctx, tx, id, name, verified); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO station_certificate_names(name,node,position) VALUES (?,?,?)
				ON CONFLICT(name) DO UPDATE SET position=excluded.position`, name, id, index); err != nil {
			return err
		}
	}
	return nil
}

func claimCertificateName(ctx context.Context, tx *sql.Tx, id, name, verified string) error {
	var owner string
	var position sql.NullInt64
	var revoked bool
	err := tx.QueryRowContext(ctx, `SELECT c.node,c.position,coalesce(n.revoked,1) FROM station_certificate_names c
		LEFT JOIN nodes n ON n.id=c.node WHERE c.name=?`, name).Scan(&owner, &position, &revoked)
	if errors.Is(err, sql.ErrNoRows) || err == nil && owner == id {
		return nil
	}
	if err != nil {
		return err
	}
	if _, ipErr := netip.ParseAddr(name); ipErr != nil {
		return &Error{409, "station-certificate-address-already-assigned"}
	}
	release := !position.Valid || revoked
	if !release && name == verified {
		// Another self-enrolled station registered from this IP has moved
		// without reconnecting yet. Its next connection claims its new IP.
		var registered string
		err := tx.QueryRowContext(ctx, "SELECT address FROM station_self_enrollments WHERE node=?", owner).Scan(&registered)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		release = registered == name
	}
	if !release {
		return &Error{409, "station-certificate-address-already-assigned"}
	}
	_, err = tx.ExecContext(ctx, "DELETE FROM station_certificate_names WHERE name=?", name)
	return err
}

// releaseAddresses removes this station's unassigned IPs at once. Its unassigned
// DNS names keep their reservation.
func releaseAddresses(ctx context.Context, tx *sql.Tx, id string) error {
	rows, err := tx.QueryContext(ctx, "SELECT name FROM station_certificate_names WHERE node=? AND position IS NULL", id)
	names, err := readRows(rows, err, func(row *sql.Rows) (string, error) {
		var name string
		err := row.Scan(&name)
		return name, err
	})
	if err != nil {
		return err
	}
	for _, name := range names {
		if _, ipErr := netip.ParseAddr(name); ipErr == nil {
			if _, err := tx.ExecContext(ctx, "DELETE FROM station_certificate_names WHERE name=?", name); err != nil {
				return err
			}
		}
	}
	return nil
}

type Certificate struct {
	Names   []string `json:"names"`
	Chain   string   `json:"chain,omitempty"`
	Root    string   `json:"root,omitempty"`
	Expires int64    `json:"expires,omitempty"`
	// Moved records the address change made by this request for the center log.
	Moved *AddressChange `json:"-"`
	// Discovery only. Do not copy registration metadata into the CSR cache.
	SelfEnrolledName string `json:"-"`
}

type AddressChange struct {
	Node, From, To string
}

type Issuer interface {
	Allowed(string) bool
	ChainPEM() (root, intermediates string)
	Issue(request string, names []string, now time.Time) (Certificate, error)
}

// StationPolicy is the center configuration applied to self-enrolled
// workstations while they request a certificate.
type StationPolicy struct {
	// Zone is the managed DNS zone. A self-enrolled station holds <name>.<Zone>.
	Zone string
	// Movable reports that the verified peer IP may become the station's
	// address: it lies in a self-enrollment network and the CA may sign it.
	Movable bool
}

// StationDomain returns the managed DNS name of a self-enrolled station.
func StationDomain(name, zone string) string {
	if zone == "" {
		return ""
	}
	return name + "." + zone
}

func (s *Store) StationCertificate(ctx context.Context, token, peer string, policy StationPolicy, csr *string, issuer Issuer) (Certificate, error) {
	return transaction(ctx, s, func(tx *sql.Tx) (Certificate, error) {
		var empty Certificate
		id, _, err := stationFor(ctx, tx, token, false)
		if err != nil {
			return empty, err
		}
		var label, address string
		err = tx.QueryRowContext(ctx, "SELECT name,address FROM station_self_enrollments WHERE node=?", id).Scan(&label, &address)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return empty, err
		}
		names, err := activeCertificateNames(ctx, tx, id)
		if err != nil {
			return empty, err
		}
		var moved *AddressChange
		if address != "" {
			previous := address
			if address, names, err = followSelfEnrolledStation(ctx, tx, id, label, address, peer, names, policy, s.now().Unix()); err != nil {
				return empty, err
			}
			if address != previous {
				moved = &AddressChange{Node: id, From: previous, To: address}
			}
		}
		if address != "" && !slices.Contains(names, address) {
			return empty, &Error{403, "station-certificate-address-not-allowed"}
		}
		if len(names) == 0 || slices.ContainsFunc(names, func(name string) bool { return !issuer.Allowed(name) }) {
			return empty, &Error{403, "station-certificate-address-not-allowed"}
		}
		if csr == nil {
			return Certificate{Names: names, Moved: moved, SelfEnrolledName: label}, nil
		}
		if len(*csr) == 0 || len(*csr) > 8192 || strings.ContainsFunc(*csr, func(r rune) bool { return r > 127 }) {
			return empty, invalid("invalid-station-certificate-request")
		}
		root, chain := issuer.ChainPEM()
		requestKey := []any{*csr, names, root, chain}
		ca, _ := issuer.(CRLIssuer)
		if ca != nil && ca.CRLURL() != "" {
			requestKey = append(requestKey, ca.CRLURL())
		}
		encoded, err := canonicalJSON(requestKey)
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
		if ca != nil {
			if err := rememberLeaf(ctx, tx, ca, id, result, false); err != nil {
				return empty, err
			}
		}
		result.Names = names
		payload, err := canonicalJSON(result)
		result.Moved = moved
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

func activeCertificateNames(ctx context.Context, tx *sql.Tx, id string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, "SELECT name FROM station_certificate_names WHERE node=? AND position IS NOT NULL ORDER BY position", id)
	return readRows(rows, err, func(row *sql.Rows) (string, error) {
		var name string
		err := row.Scan(&name)
		return name, err
	})
}

// followSelfEnrolledStation keeps a self-enrolled station's certificate names,
// and therefore its DNS records, on the IP it currently connects from. The
// station proves its identity with its credential; the server has already
// checked that the new IP belongs to a self-enrollment network. A DHCP move
// alone is never proof that the station has withdrawn its old certificate.
func followSelfEnrolledStation(ctx context.Context, tx *sql.Tx, id, label, address, peer string, names []string,
	policy StationPolicy, now int64) (string, []string, error) {
	desired := slices.Clone(names)
	if peer != address && !policy.Movable || len(names) == 0 {
		// An operator who removes every name has stopped this station's certificates.
		return "", nil, &Error{403, "station-source-address-changed"}
	}
	if position := slices.Index(names, address); position >= 0 {
		desired[position] = peer
	} else if !slices.Contains(names, peer) {
		// Another station that arrived on this station's IP has claimed it.
		desired = append(desired, peer)
	}
	// Stations enrolled before the center managed a DNS zone still hold only
	// their IP. Operator-assigned name lists are left unchanged.
	if domain := StationDomain(label, policy.Zone); domain != "" && slices.Equal(desired, []string{peer}) {
		var owner string
		err := tx.QueryRowContext(ctx, `SELECT node FROM station_certificate_names
			WHERE name=? AND (position IS NOT NULL OR reserved_until>?)`, domain, now).Scan(&owner)
		if errors.Is(err, sql.ErrNoRows) || err == nil && owner == id {
			desired = []string{domain, peer}
		} else if err != nil {
			return "", nil, err
		}
	}
	if slices.Equal(desired, names) {
		return address, names, nil
	}
	if peer != address {
		if _, err := tx.ExecContext(ctx, "UPDATE station_self_enrollments SET address=? WHERE node=?", peer, id); err != nil {
			return "", nil, err
		}
	}
	if _, err := tx.ExecContext(ctx, "UPDATE station_certificate_names SET position=NULL WHERE node=?", id); err != nil {
		return "", nil, err
	}
	if err := assignCertificateNames(ctx, tx, id, desired, now, peer); err != nil {
		var conflict *Error
		if errors.As(err, &conflict) && conflict.Code == "station-certificate-address-already-assigned" {
			return "", nil, &Error{403, "station-address-in-use"}
		}
		return "", nil, err
	}
	if err := releaseAddresses(ctx, tx, id); err != nil {
		return "", nil, err
	}
	return peer, desired, nil
}

// StationAddresses resolves a certificate name held by a live station to the
// IP addresses assigned to the same station, in assignment order.
func (s *Store) StationAddresses(ctx context.Context, name string) ([]netip.Addr, bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT other.name FROM station_certificate_names held
		JOIN nodes n ON n.id=held.node AND n.revoked=0
		JOIN station_certificate_names other ON other.node=held.node AND other.position IS NOT NULL
		WHERE held.name=? AND held.position IS NOT NULL ORDER BY other.position`, name)
	names, err := readRows(rows, err, func(row *sql.Rows) (string, error) {
		var value string
		err := row.Scan(&value)
		return value, err
	})
	if err != nil || len(names) == 0 {
		return nil, false, err
	}
	var addresses []netip.Addr
	for _, value := range names {
		if address, err := netip.ParseAddr(value); err == nil {
			addresses = append(addresses, address)
		}
	}
	return addresses, true, nil
}
