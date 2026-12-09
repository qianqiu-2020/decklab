package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

const (
	identityCurrent   = "current"
	identityPrevious  = "previous-station"
	identityOffline   = "not-connected"
	identityDuplicate = "possibly-duplicate"
	identityOverlap   = time.Minute
)

type attachment struct{ node, id string }

type resourceSighting struct {
	attachment
	serial      string
	first, last int64
	confirmed   bool
	legacy      bool
}

type resourceIdentity struct {
	current   attachment
	duplicate bool
}

type resourceIdentities map[string]resourceIdentity

func (identities resourceIdentities) status(serial, node, id string) string {
	identity := identities[serial]
	switch {
	case identity.duplicate:
		return identityDuplicate
	case identity.current.node == "":
		return identityOffline
	case identity.current == (attachment{node, id}):
		return identityCurrent
	default:
		return identityPrevious
	}
}

func (s *Store) resourceIdentities(ctx context.Context, tx *sql.Tx, serials []string) (resourceIdentities, error) {
	result := make(resourceIdentities, len(serials))
	if len(serials) == 0 {
		return result, nil
	}
	encoded, err := json.Marshal(serials)
	if err != nil {
		return nil, err
	}
	now := s.now()
	rows, err := tx.QueryContext(ctx, `SELECT r.serial,r.node,r.id,
		COALESCE(p.first_seen,n.seen*1000000000),
		COALESCE(p.last_seen,CASE WHEN r.available=1 THEN n.seen*1000000000 ELSE 0 END) AS reported,
		(p.present IS 1 OR r.available=1) AS confirmed,p.present IS NULL
		FROM resources r JOIN nodes n ON n.id=r.node
		LEFT JOIN resource_presence p ON p.node=r.node AND p.id=r.id AND p.serial=r.serial AND p.connection=r.connection
		WHERE r.serial IN (SELECT value FROM json_each(?)) AND n.revoked=0 AND n.seen>? AND r.connection<>''
		AND (p.present=1 OR p.present IS NULL)
		ORDER BY r.serial,confirmed DESC,reported DESC,r.node,r.id`, string(encoded), s.cutoff())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	bySerial := make(map[string][]resourceSighting, len(serials))
	for rows.Next() {
		var sighting resourceSighting
		if err := rows.Scan(&sighting.serial, &sighting.node, &sighting.id, &sighting.first, &sighting.last,
			&sighting.confirmed, &sighting.legacy); err != nil {
			return nil, err
		}
		bySerial[sighting.serial] = append(bySerial[sighting.serial], sighting)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	fresh, overlap := now.Add(-s.heartbeatTimeout).UnixNano(), now.Add(-identityOverlap).UnixNano()
	for serial, sightings := range bySerial {
		identity := resolveIdentity(sightings, fresh, overlap)
		result[serial] = identity
	}
	return result, nil
}

func resolveIdentity(sightings []resourceSighting, fresh, overlap int64) resourceIdentity {
	var latest resourceSighting
	for _, observation := range sightings {
		if !observation.confirmed || observation.last <= fresh {
			continue
		}
		if latest.node == "" {
			latest = observation
			continue
		}
		// A followed by B is a handoff. A reporting again after B first
		// reported the same identity confirms that the two reports overlap.
		if observation.last > overlap && latest.last > overlap &&
			(observation.node == latest.node || observation.last >= latest.first) {
			return resourceIdentity{duplicate: true}
		}
	}
	if latest.node == "" {
		// A legacy station cannot distinguish a busy attachment from a
		// disconnected one. Keep the last observed binding eligible for
		// maintenance only, without treating this report as presence.
		first := sightings[0]
		if first.legacy && first.last > fresh && (len(sightings) == 1 || first.last > sightings[1].last) {
			latest = first
		}
	}
	return resourceIdentity{current: latest.attachment}
}
