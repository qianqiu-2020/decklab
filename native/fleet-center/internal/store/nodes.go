package store

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"net/netip"
	"slices"
	"strings"
)

type Node struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Pool     string `json:"pool"`
	Paused   bool   `json:"paused"`
	Revoked  bool   `json:"revoked"`
	LastSeen int64  `json:"last_seen"`
	Online   bool   `json:"online"`
	Version  string `json:"version,omitempty"`
}

type Enrollment struct {
	Name  string `json:"name"`
	Token string `json:"token"`
}

// SelfEnroll establishes a station identity, its authorized IP and, when the
// center manages a DNS zone, the name <station>.<zone> in one transaction. The
// HTTP boundary supplies the verified peer address.
func (s *Store) SelfEnroll(ctx context.Context, project, token, name, address, zone string) (string, error) {
	name = strings.ToLower(name)
	if !validText(project, 128) || !dnsLabel.MatchString(name) {
		return "", invalid("invalid-station-name")
	}
	ip, err := netip.ParseAddr(address)
	if err != nil || ip.String() != address {
		return "", invalid("invalid-station-certificate-address")
	}
	if _, err := CertificateName(address); err != nil {
		return "", err
	}
	hash, err := credentialHash(token)
	if err != nil {
		return "", err
	}
	return transaction(ctx, s, func(tx *sql.Tx) (string, error) {
		var id, priorName, priorAddress string
		var revoked bool
		err := tx.QueryRowContext(ctx, `SELECT n.id,coalesce(e.name,''),coalesce(e.address,''),n.revoked
			FROM nodes n LEFT JOIN station_self_enrollments e ON e.node=n.id WHERE n.token=?`, hash).
			Scan(&id, &priorName, &priorAddress, &revoked)
		if err == nil {
			if revoked || priorName != name {
				return "", &Error{409, "station-registration-changed"}
			}
			// A station that lost the first response may retry after its IP changed.
			names, err := activeCertificateNames(ctx, tx, id)
			if err != nil {
				return "", err
			}
			_, _, err = followSelfEnrolledStation(ctx, tx, id, name, priorAddress, address, names,
				StationPolicy{Zone: zone, Movable: true}, s.now().Unix())
			return id, err
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return "", err
		}
		now := s.now().Unix()
		if err := reconcileRetiredName(ctx, tx, name, now); err != nil {
			return "", err
		}
		available, domainAfter, err := stationNameAvailable(ctx, tx, name, zone, "", now)
		if err != nil {
			return "", err
		}
		if !available {
			return "", &Error{409, "station-name-in-use"}
		}
		names := []string{address}
		if domain := StationDomain(name, zone); domain != "" && domainAfter == 0 {
			names = []string{domain, address}
		}
		id = randomID()
		if _, err := tx.ExecContext(ctx, "INSERT INTO nodes VALUES (?,?,?,?,?,0,1,0)", id, hash, project, "personal", name); err != nil {
			return "", err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO station_self_enrollments VALUES (?,?,?)", id, name, address); err != nil {
			return "", err
		}
		return id, assignCertificateNames(ctx, tx, id, names, now, address)
	})
}

// RenameSelfEnrolled preserves the legacy DNS reservation when a client
// cannot retire its old certificate before committing the name change.
func (s *Store) RenameSelfEnrolled(ctx context.Context, token, name, zone string) (string, error) {
	name, _, err := s.RenameStation(ctx, token, name, zone, nil)
	return name, err
}

// RenameStation accepts a CRL issuer only for a cooperative station. The
// original enrollment credential remains the sole proof of ownership.
func (s *Store) RenameStation(ctx context.Context, token, name, zone string, ca CRLIssuer) (string, bool, error) {
	name = strings.ToLower(name)
	if !dnsLabel.MatchString(name) {
		return "", false, invalid("invalid-station-name")
	}
	released, err := transaction(ctx, s, func(tx *sql.Tx) (bool, error) {
		id, _, err := stationFor(ctx, tx, token, false)
		if err != nil {
			return false, err
		}
		var prior, address string
		err = tx.QueryRowContext(ctx, "SELECT name,address FROM station_self_enrollments WHERE node=?", id).Scan(&prior, &address)
		if errors.Is(err, sql.ErrNoRows) {
			return false, &Error{409, "station-not-self-enrolled"}
		}
		if err != nil {
			return false, err
		}
		if prior == name {
			return previousRelease(ctx, tx, id, name)
		}
		if ca != nil {
			busy, e := unsettledNode(ctx, tx, id)
			if e != nil {
				return false, e
			}
			if busy {
				return false, &Error{409, "node-has-unsettled-allocations"}
			}
		}
		now := s.now().Unix()
		if err := reconcileRetiredName(ctx, tx, name, now); err != nil {
			return false, err
		}
		available, domainAfter, err := stationNameAvailable(ctx, tx, name, zone, id, now)
		if err != nil {
			return false, err
		}
		if !available {
			return false, &Error{409, "station-name-in-use"}
		}
		if _, err := tx.ExecContext(ctx, "UPDATE nodes SET name=? WHERE id=?", name, id); err != nil {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE station_self_enrollments SET name=? WHERE node=?", name, id); err != nil {
			return false, err
		}
		names, err := activeCertificateNames(ctx, tx, id)
		if err != nil {
			return false, err
		}
		if _, e := tx.ExecContext(ctx, "DELETE FROM station_domain_releases WHERE node=?", id); e != nil {
			return false, e
		}
		oldDomain := StationDomain(prior, zone)
		position := slices.Index(names, oldDomain)
		if zone == "" {
			return false, nil
		}
		if position < 0 {
			// An IP-only station may move to a free managed name. Never
			// synthesize a name for a disabled or operator-managed list.
			if domainAfter == 0 && slices.Equal(names, []string{address}) {
				return false, assignCertificateNames(ctx, tx, id, []string{StationDomain(name, zone), address}, now, "")
			}
			return false, nil
		}
		if domainAfter > 0 {
			// Only a verified IP alone can later pick up its managed name
			// automatically. Never drop an operator's list of aliases.
			if len(names) != 2 || !slices.Contains(names, address) {
				return false, &Error{409, "station-name-in-use"}
			}
			names = []string{address}
		} else {
			names[position] = StationDomain(name, zone)
		}
		if _, err := tx.ExecContext(ctx, "UPDATE station_certificate_names SET position=NULL WHERE node=?", id); err != nil {
			return false, err
		}
		released, err := releaseDomain(ctx, tx, ca, id, oldDomain, name, s.now())
		if err != nil {
			return false, err
		}
		return released, assignCertificateNames(ctx, tx, id, names, now, "")
	})
	if err != nil {
		return "", false, err
	}
	return name, released, nil
}

func (s *Store) IssueProjectToken(ctx context.Context, project string) (string, error) {
	if !validText(project, 128) {
		return "", invalid("invalid-text")
	}
	token := credential()
	_, err := s.db.ExecContext(ctx, "INSERT INTO projects VALUES (?,?)", digest(token), project)
	if err != nil {
		return "", err
	}
	return token, nil
}

func (s *Store) Invite(ctx context.Context, project, pool string, addresses ...string) (string, error) {
	if !validText(project, 128) {
		return "", invalid("invalid-text")
	}
	if pool != "personal" && pool != "rack" {
		return "", invalid("invalid-pool")
	}
	names, err := normalizeCertificateNames(addresses)
	if err != nil {
		return "", err
	}
	return transaction(ctx, s, func(tx *sql.Tx) (string, error) {
		token := credential()
		key := digest(token)
		now := s.now().Unix()
		if _, err := tx.ExecContext(ctx, `DELETE FROM invite_certificate_names WHERE invite IN
			(SELECT token FROM invites WHERE expires<=?)`, now); err != nil {
			return "", err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO invites VALUES (?,?,?,?,NULL)", key, project, pool, now+900); err != nil {
			return "", err
		}
		if len(names) != 0 {
			value, err := json.Marshal(names)
			if err != nil {
				return "", err
			}
			if _, err := tx.ExecContext(ctx, "INSERT INTO invite_certificate_names VALUES (?,?)", key, string(value)); err != nil {
				return "", err
			}
		}
		return token, nil
	})
}

func (s *Store) Enroll(ctx context.Context, invite string, request Enrollment) (string, error) {
	if !validText(request.Name, 128) {
		return "", invalid("invalid-text")
	}
	hash, err := credentialHash(request.Token)
	if err != nil {
		return "", err
	}
	inviteHash, err := credentialHash(invite)
	if err != nil {
		return "", err
	}
	return transaction(ctx, s, func(tx *sql.Tx) (string, error) {
		var project, pool string
		var registered sql.NullString
		var expires int64
		err := tx.QueryRowContext(ctx, "SELECT project,pool,node,expires FROM invites WHERE token=?", inviteHash).
			Scan(&project, &pool, &registered, &expires)
		if errors.Is(err, sql.ErrNoRows) {
			return "", &Error{401, "invalid-invitation"}
		}
		if err != nil {
			return "", err
		}
		if registered.Valid {
			var name, storedHash string
			var revoked bool
			err := tx.QueryRowContext(ctx, "SELECT name,token,revoked FROM nodes WHERE id=?", registered.String).
				Scan(&name, &storedHash, &revoked)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return "", err
			}
			if err == nil && !revoked && name == request.Name && subtle.ConstantTimeCompare([]byte(storedHash), []byte(hash)) == 1 {
				return registered.String, nil
			}
			return "", &Error{409, "invitation-used"}
		}
		if expires <= s.now().Unix() {
			return "", &Error{401, "invalid-invitation"}
		}
		var inUse bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM nodes WHERE token=?)", hash).Scan(&inUse); err != nil {
			return "", err
		}
		if inUse {
			return "", &Error{409, "node-credential-in-use"}
		}
		if err := reconcileRetiredName(ctx, tx, request.Name, s.now().Unix()); err != nil {
			return "", err
		}
		var reserved bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM station_self_enrollments WHERE name=lower(?))", request.Name).Scan(&reserved); err != nil {
			return "", err
		}
		if reserved {
			return "", &Error{409, "station-name-in-use"}
		}
		node := randomID()
		if _, err := tx.ExecContext(ctx, "INSERT INTO nodes VALUES (?,?,?,?,?,0,1,0)", node, hash, project, pool, request.Name); err != nil {
			return "", err
		}
		var addresses string
		err = tx.QueryRowContext(ctx, "SELECT addresses FROM invite_certificate_names WHERE invite=?", inviteHash).Scan(&addresses)
		if err == nil {
			var names []string
			if err := json.Unmarshal([]byte(addresses), &names); err != nil {
				return "", err
			}
			if err := assignCertificateNames(ctx, tx, node, names, s.now().Unix(), ""); err != nil {
				return "", err
			}
			if _, err := tx.ExecContext(ctx, "DELETE FROM invite_certificate_names WHERE invite=?", inviteHash); err != nil {
				return "", err
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return "", err
		}
		_, err = tx.ExecContext(ctx, "UPDATE invites SET node=? WHERE token=?", node, inviteHash)
		return node, err
	})
}

func stationFor(ctx context.Context, tx *sql.Tx, token string, retired bool) (id, project string, err error) {
	hash, err := credentialHash(token)
	if err != nil {
		return "", "", err
	}
	err = tx.QueryRowContext(ctx, "SELECT id,project FROM nodes WHERE token=? AND (revoked=0 OR ?)", hash, retired).Scan(&id, &project)
	if errors.Is(err, sql.ErrNoRows) {
		err = denied()
	}
	return
}

func (s *Store) Unenroll(ctx context.Context, token, node string) error {
	_, err := s.UnenrollStation(ctx, token, node, "", nil)
	return err
}

// UnenrollStation releases only a self-enrolled station's current managed
// domain. An invitation, an administrative revocation or a stale retry
// cannot remove an unrelated reservation.
func (s *Store) UnenrollStation(ctx context.Context, token, node, zone string, ca CRLIssuer) (bool, error) {
	if !validText(node, 128) {
		return false, invalid("invalid-text")
	}
	return transaction(ctx, s, func(tx *sql.Tx) (bool, error) {
		id, _, err := stationFor(ctx, tx, token, true)
		if err != nil {
			return false, err
		}
		if id != node {
			return false, denied()
		}
		busy, err := unsettledNode(ctx, tx, id)
		if err != nil {
			return false, err
		}
		if busy {
			return false, &Error{409, "node-has-unsettled-allocations"}
		}
		var revoked bool
		var name string
		err = tx.QueryRowContext(ctx, "SELECT n.revoked,COALESCE(e.name,'') FROM nodes n LEFT JOIN station_self_enrollments e ON n.id=e.node WHERE n.id=?", id).Scan(&revoked, &name)
		if err != nil {
			return false, err
		}
		now := s.now()
		if err := retireNode(ctx, tx, id, now.Unix()); err != nil {
			return false, err
		}
		var released bool
		if revoked {
			released, err = previousRelease(ctx, tx, id, "")
		} else if ca != nil && name != "" && zone != "" {
			domain := StationDomain(name, zone)
			res, e := tx.ExecContext(ctx, "UPDATE station_certificate_names SET position=NULL WHERE node=? AND name=? AND position IS NOT NULL", id, domain)
			if e != nil {
				return false, e
			}
			n, e := res.RowsAffected()
			if e != nil {
				return false, e
			}
			if n == 1 {
				released, err = releaseDomain(ctx, tx, ca, id, domain, "", now)
			}
		}
		if err != nil {
			return false, err
		}
		return released, releaseRetiredName(ctx, tx, id, now.Unix(), !revoked)
	})
}

func (s *Store) nodes(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, project string) ([]Node, error) {
	rows, err := db.QueryContext(ctx, `SELECT n.id,n.name,n.pool,n.paused,n.revoked,n.seen,COALESCE(v.version,'')
		FROM nodes n LEFT JOIN node_versions v ON v.node=n.id AND v.seen=n.seen
		WHERE n.project=? ORDER BY n.name,n.id`, project)
	cutoff := s.cutoff()
	return readRows(rows, err, func(row *sql.Rows) (Node, error) {
		var node Node
		err := row.Scan(&node.ID, &node.Name, &node.Pool, &node.Paused, &node.Revoked, &node.LastSeen, &node.Version)
		node.Online = !node.Revoked && node.LastSeen > cutoff
		return node, err
	})
}

func (s *Store) ProjectNodes(ctx context.Context, project string) ([]Node, error) {
	if !validText(project, 128) {
		return nil, invalid("invalid-text")
	}
	return s.nodes(ctx, s.db, project)
}

func (s *Store) Nodes(ctx context.Context, token string) ([]Node, error) {
	return transaction(ctx, s, func(tx *sql.Tx) ([]Node, error) {
		project, err := s.projectFor(ctx, tx, token)
		if err != nil {
			return nil, err
		}
		return s.nodes(ctx, tx, project)
	})
}

func (s *Store) AuthenticateStation(ctx context.Context, token string) error {
	_, err := transaction(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		_, _, err := stationFor(ctx, tx, token, false)
		return struct{}{}, err
	})
	return err
}
