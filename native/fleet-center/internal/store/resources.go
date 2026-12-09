package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
)

type ResourceInput struct {
	ID           string   `json:"id"`
	Serial       string   `json:"serial"`
	Model        *string  `json:"model"`
	Capabilities []string `json:"capabilities"`
	Available    *bool    `json:"available"`
	Present      *bool    `json:"present,omitempty"`
	Connection   *string  `json:"connection_id"`
}

type Resource struct {
	ID           string   `json:"id"`
	NodeID       string   `json:"node_id"`
	NodeName     string   `json:"node_name"`
	Pool         string   `json:"pool"`
	Serial       string   `json:"serial"`
	Model        string   `json:"model"`
	Connection   string   `json:"connection_id"`
	Capabilities []string `json:"capabilities"`
	Online       bool     `json:"online"`
	Conflict     bool     `json:"conflict"`
	Identity     string   `json:"identity_status"`
	Paused       bool     `json:"paused"`
	Available    bool     `json:"available"`
	Maintenance  string   `json:"maintenance"`
}

var capabilityName = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)
var requestID = regexp.MustCompile(`^[A-Za-z0-9_-]{8,100}$`)

func capabilities(values []string) ([]string, error) {
	if values == nil || len(values) > 64 {
		return nil, invalid("invalid-capabilities")
	}
	for _, value := range values {
		if !capabilityName.MatchString(value) {
			return nil, invalid("invalid-capabilities")
		}
	}
	sorted := append([]string{}, values...)
	slices.Sort(sorted)
	return slices.Compact(sorted), nil
}

func (r ResourceInput) normalize() (Resource, error) {
	if r.Available == nil {
		return Resource{}, invalid("invalid-available")
	}
	if r.Model == nil || r.Connection == nil {
		return Resource{}, invalid("invalid-resource")
	}
	if *r.Available && *r.Connection == "" {
		return Resource{}, invalid("missing-binding")
	}
	if *r.Available && r.Present != nil && !*r.Present {
		return Resource{}, invalid("invalid-resource-presence")
	}
	if !validText(r.ID, 128) || !validText(r.Serial, 128) ||
		*r.Model != "" && !validText(*r.Model, 128) || *r.Connection != "" && !validText(*r.Connection, 128) {
		return Resource{}, invalid("invalid-text")
	}
	caps, err := capabilities(r.Capabilities)
	if err != nil {
		return Resource{}, err
	}
	return Resource{ID: r.ID, Serial: r.Serial, Model: *r.Model, Connection: *r.Connection,
		Available: *r.Available, Capabilities: caps}, nil
}

func (s *Store) inventory(ctx context.Context, db *sql.Tx, project string) ([]Resource, error) {
	cutoff := s.cutoff()
	rows, err := db.QueryContext(ctx, `SELECT r.id,r.node,n.name,n.pool,r.serial,r.model,r.connection,r.caps,
		n.seen,n.paused,r.available,EXISTS(SELECT 1 FROM maintenance_origins m
		  JOIN station_certificate_names c ON c.node=m.node AND c.name=m.hostname AND c.position IS NOT NULL
		  WHERE m.node=n.id),
		EXISTS(SELECT 1 FROM allocations a WHERE a.state NOT IN ('queued','released')
		  AND ((a.node=r.node AND a.resource=r.id) OR a.serial=r.serial))
		FROM resources r JOIN nodes n ON r.node=n.id WHERE n.project=?
		ORDER BY CASE n.pool WHEN 'rack' THEN 0 ELSE 1 END,n.name,r.id`, project)
	inventory, err := readRows(rows, err, func(row *sql.Rows) (Resource, error) {
		var r Resource
		var seen int64
		var caps string
		var taken, maintenanceAddress bool
		if err := row.Scan(&r.ID, &r.NodeID, &r.NodeName, &r.Pool, &r.Serial, &r.Model, &r.Connection, &caps,
			&seen, &r.Paused, &r.Available, &maintenanceAddress, &taken); err != nil {
			return r, err
		}
		r.Online = seen > cutoff
		r.Available = r.Available && r.Online && !r.Paused && !taken
		err := json.Unmarshal([]byte(caps), &r.Capabilities)
		switch {
		case !r.Online:
			r.Maintenance = "offline"
		case r.Paused:
			r.Maintenance = "paused"
		case !slices.Contains(r.Capabilities, MaintainerCapability):
			r.Maintenance = "disabled"
		case !maintenanceAddress:
			r.Maintenance = "address-unavailable"
		case r.Connection == "":
			r.Maintenance = "binding-unavailable"
		default:
			r.Maintenance = "available"
		}
		return r, err
	})
	if err != nil {
		return nil, err
	}
	serials := make([]string, 0, len(inventory))
	for _, r := range inventory {
		serials = append(serials, r.Serial)
	}
	identities, err := s.resourceIdentities(ctx, db, serials)
	if err != nil {
		return nil, err
	}
	for i := range inventory {
		r := &inventory[i]
		r.Identity = identities.status(r.Serial, r.NodeID, r.ID)
		r.Conflict = r.Identity == identityDuplicate
		if r.Identity != identityCurrent {
			r.Available = false
			if r.Maintenance == "available" {
				r.Maintenance = "binding-unavailable"
			}
		}
	}
	return inventory, nil
}

func (s *Store) Resources(ctx context.Context, token string) ([]Resource, error) {
	return transaction(ctx, s, func(tx *sql.Tx) ([]Resource, error) {
		project, err := s.projectFor(ctx, tx, token)
		if err != nil {
			return nil, err
		}
		return s.inventory(ctx, tx, project)
	})
}

func matches(spec AllocationSpec, model string, caps []string) bool {
	if spec.Model != "" && !strings.EqualFold(spec.Model, model) {
		return false
	}
	for _, cap := range spec.Capabilities {
		if !slices.Contains(caps, cap) {
			return false
		}
	}
	return true
}
