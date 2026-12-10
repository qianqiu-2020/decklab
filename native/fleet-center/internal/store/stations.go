package store

import (
	"context"
	"database/sql"
	"net/netip"
	"slices"
	"strings"
)

// Station is the registration a browser lists: the names the center assigned
// to a live station and the addresses those names resolve to.
type Station struct {
	Name      string          `json:"name"`
	Online    bool            `json:"online"`
	LastSeen  int64           `json:"last_seen"`
	Domains   []StationRecord `json:"domains"`
	Addresses []string        `json:"addresses"`
	// CertificateExpires is when the newest certificate issued to the station
	// ends. It is zero while no certificate covers all of its assigned names.
	CertificateExpires int64 `json:"certificate_expires"`
}

type StationRecord struct {
	Name string `json:"name"`
	// Answered reports that the center's own DNS zone answers this name.
	Answered bool `json:"answered"`
}

type stationQueries interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// Stations lists the live stations of the caller's project.
func (s *Store) Stations(ctx context.Context, token, zone string) ([]Station, error) {
	return transaction(ctx, s, func(tx *sql.Tx) ([]Station, error) {
		project, err := s.projectFor(ctx, tx, token)
		if err != nil {
			return nil, err
		}
		return s.stations(ctx, tx, zone, " AND n.project=?", project)
	})
}

// ZoneStations lists the live stations that hold a name in the center's DNS
// zone, across projects. It reports only the names the zone answers.
func (s *Store) ZoneStations(ctx context.Context, zone string) ([]Station, error) {
	all, err := s.stations(ctx, s.db, zone, "")
	if err != nil {
		return nil, err
	}
	listed := []Station{}
	for _, station := range all {
		answered := []StationRecord{}
		for _, record := range station.Domains {
			if record.Answered {
				answered = append(answered, record)
			}
		}
		if len(answered) > 0 {
			station.Domains = answered
			listed = append(listed, station)
		}
	}
	return listed, nil
}

func (s *Store) stations(ctx context.Context, db stationQueries, zone, filter string, args ...any) ([]Station, error) {
	type row struct {
		id, station, name, issued string
		seen                      int64
	}
	found, err := db.QueryContext(ctx, `SELECT n.id,n.name,n.seen,coalesce(c.name,''),coalesce(s.response,'')
		FROM nodes n LEFT JOIN station_certificate_names c ON c.node=n.id AND c.position IS NOT NULL
		LEFT JOIN station_certificates s ON s.node=n.id
		WHERE n.revoked=0`+filter+` ORDER BY n.name,n.id,c.position`, args...)
	rows, err := readRows(found, err, func(scan *sql.Rows) (row, error) {
		var value row
		err := scan.Scan(&value.id, &value.station, &value.seen, &value.name, &value.issued)
		return value, err
	})
	if err != nil {
		return nil, err
	}
	cutoff := s.cutoff()
	stations, last := []Station{}, ""
	var issued Certificate
	for _, value := range rows {
		if value.id != last {
			last = value.id
			issued = Certificate{}
			if value.issued != "" {
				if err := decodeJSON(value.issued, &issued); err != nil {
					return nil, err
				}
			}
			stations = append(stations, Station{Name: value.station, Online: value.seen > cutoff, LastSeen: value.seen,
				Domains: []StationRecord{}, Addresses: []string{}, CertificateExpires: issued.Expires})
		}
		if value.name == "" {
			continue
		}
		station := &stations[len(stations)-1]
		if !slices.Contains(issued.Names, value.name) {
			// A renamed station or a newly assigned name waits for the next certificate.
			station.CertificateExpires = 0
		}
		if _, err := netip.ParseAddr(value.name); err == nil {
			station.Addresses = append(station.Addresses, value.name)
			continue
		}
		station.Domains = append(station.Domains, StationRecord{Name: value.name,
			Answered: zone != "" && (value.name == zone || strings.HasSuffix(value.name, "."+zone))})
	}
	return stations, nil
}
