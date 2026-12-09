package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

type SyncRequest struct {
	Resources         []ResourceInput `json:"resources"`
	Paused            *bool           `json:"paused"`
	Receipts          []Receipt       `json:"receipts"`
	MaintenanceOrigin string          `json:"maintenance_origin,omitempty"`
}

type Receipt struct {
	CommandID string         `json:"command_id"`
	Status    string         `json:"status"`
	Result    map[string]any `json:"result"`
}

type Delivery struct {
	CommandID    string         `json:"command_id"`
	AllocationID string         `json:"allocation_id"`
	ResourceID   *string        `json:"resource_id"`
	Serial       *string        `json:"serial"`
	ConnectionID *string        `json:"connection_id"`
	Kind         string         `json:"kind"`
	ValidUntil   int64          `json:"valid_until"`
	Args         map[string]any `json:"args"`
}

func (s *Store) Sync(ctx context.Context, token, version string, request SyncRequest) ([]Delivery, error) {
	return transaction(ctx, s, func(tx *sql.Tx) ([]Delivery, error) {
		node, project, err := stationFor(ctx, tx, token, false)
		if err != nil {
			return nil, err
		}
		before, err := projectRevision(ctx, tx, project)
		if err != nil {
			return nil, err
		}
		if request.Paused == nil || request.Resources == nil || len(request.Resources) > 5000 ||
			request.Receipts == nil || len(request.Receipts) > 100 {
			return nil, invalid("invalid-sync")
		}
		resources := make([]Resource, 0, len(request.Resources))
		ids := make(map[string]bool, len(request.Resources))
		seen := make([]string, 0, len(request.Resources))
		for _, raw := range request.Resources {
			resource, err := raw.normalize()
			if err != nil {
				return nil, err
			}
			if ids[resource.ID] {
				return nil, invalid("duplicate-resource")
			}
			ids[resource.ID] = true
			seen = append(seen, resource.ID)
			resources = append(resources, resource)
		}
		reportedAt := s.now()
		now := reportedAt.Unix()
		if _, err := tx.ExecContext(ctx, "UPDATE nodes SET seen=?,paused=? WHERE id=? AND (seen<>? OR paused<>?)",
			now, *request.Paused, node, now, *request.Paused); err != nil {
			return nil, err
		}
		if stationVersion.MatchString(version) {
			_, err = tx.ExecContext(ctx, `INSERT INTO node_versions(node,version,seen) VALUES (?,?,?)
				ON CONFLICT(node) DO UPDATE SET version=excluded.version,seen=excluded.seen
				WHERE version<>excluded.version OR seen<>excluded.seen`, node, version, now)
		} else {
			_, err = tx.ExecContext(ctx, "DELETE FROM node_versions WHERE node=?", node)
		}
		if err != nil {
			return nil, err
		}
		inventory, err := json.Marshal(seen)
		if err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM resources WHERE node=? AND id NOT IN (SELECT value FROM json_each(?))",
			node, string(inventory)); err != nil {
			return nil, err
		}
		if len(resources) > 0 {
			write, err := tx.PrepareContext(ctx, `INSERT INTO resources VALUES (?,?,?,?,?,?,?)
				ON CONFLICT(node,id) DO UPDATE SET serial=excluded.serial,model=excluded.model,caps=excluded.caps,
					available=excluded.available,connection=excluded.connection
				WHERE serial<>excluded.serial OR model<>excluded.model OR caps<>excluded.caps
					OR available<>excluded.available OR connection<>excluded.connection`)
			if err != nil {
				return nil, err
			}
			defer write.Close()
			presence, err := tx.PrepareContext(ctx, `INSERT INTO resource_presence(node,id,serial,connection,present,first_seen,last_seen)
				VALUES (?,?,?,?,?,?,?) ON CONFLICT(node,id) DO UPDATE SET serial=excluded.serial,
				connection=excluded.connection,present=excluded.present,
				last_seen=CASE WHEN resource_presence.serial=excluded.serial AND resource_presence.connection=excluded.connection
					AND excluded.present IS NULL AND excluded.last_seen=0 THEN resource_presence.last_seen ELSE excluded.last_seen END,
				first_seen=CASE WHEN resource_presence.serial=excluded.serial AND resource_presence.connection=excluded.connection
					AND (excluded.present IS NULL AND excluded.last_seen=0 OR excluded.last_seen>0 AND resource_presence.last_seen>?)
					THEN resource_presence.first_seen ELSE excluded.first_seen END
				WHERE resource_presence.serial<>excluded.serial OR resource_presence.connection<>excluded.connection
					OR resource_presence.present IS NOT excluded.present
					OR ((excluded.last_seen>0 OR excluded.present IS NOT NULL) AND resource_presence.last_seen<>excluded.last_seen)`)
			if err != nil {
				return nil, err
			}
			defer presence.Close()
			for i, r := range resources {
				caps, err := canonicalJSON(r.Capabilities)
				if err != nil {
					return nil, err
				}
				if _, err := write.ExecContext(ctx, node, r.ID, r.Serial, r.Model, caps, r.Available, r.Connection); err != nil {
					return nil, err
				}
				var observation int64
				reported := request.Resources[i].Present
				// Older stations omit presence. Their serial capability is
				// advertised only while the collector has a live UART.
				if reported == nil && slices.Contains(r.Capabilities, "serial") {
					present := true
					reported = &present
				}
				if r.Connection != "" && (r.Available || reported != nil && *reported) {
					observation = reportedAt.UnixNano()
				}
				if _, err := presence.ExecContext(ctx, node, r.ID, r.Serial, r.Connection, reported, observation,
					observation, reportedAt.Add(-identityOverlap).UnixNano()); err != nil {
					return nil, err
				}
			}
		}
		if err := setMaintenanceOrigin(ctx, tx, node, request.MaintenanceOrigin); err != nil {
			return nil, err
		}
		for _, receipt := range request.Receipts {
			if err := s.receive(ctx, tx, node, receipt); err != nil {
				return nil, err
			}
		}
		if err := s.schedule(ctx, tx, project); err != nil {
			return nil, err
		}
		deliveries, err := s.deliver(ctx, tx, node, now)
		if err != nil {
			return nil, err
		}
		after, err := projectRevision(ctx, tx, project)
		if err == nil && after != before {
			s.pendingProjects = append(s.pendingProjects, project)
		}
		return deliveries, err
	})
}

func (s *Store) deliver(ctx context.Context, tx *sql.Tx, node string, now int64) ([]Delivery, error) {
	var delivery Delivery
	var status, payload string
	var created int64
	err := tx.QueryRowContext(ctx, `SELECT c.id,c.allocation,a.resource,a.serial,a.connection,c.kind,a.expires,c.status,c.created,c.args
		FROM commands c JOIN allocations a ON c.allocation=a.id WHERE c.node=? AND c.status IN ('queued','sent')
		ORDER BY c.rowid LIMIT 1`, node).Scan(&delivery.CommandID, &delivery.AllocationID, &delivery.ResourceID, &delivery.Serial,
		&delivery.ConnectionID, &delivery.Kind, &delivery.ValidUntil, &status, &created, &payload)
	if errors.Is(err, sql.ErrNoRows) {
		return []Delivery{}, nil
	}
	if err != nil {
		return nil, err
	}
	if err := decodeJSON(payload, &delivery.Args); err != nil {
		return nil, err
	}
	if status == "queued" {
		if _, err := tx.ExecContext(ctx, "UPDATE commands SET status='sent',created=? WHERE id=? AND status='queued'", now, delivery.CommandID); err != nil {
			return nil, err
		}
		created = now
	}
	switch delivery.Kind {
	case "claim":
		ttl, err := number(delivery.Args["ttl"])
		if err != nil {
			return nil, err
		}
		delivery.ValidUntil = created + ttl
	case "release", "task-get", "terminal-close":
		delivery.ValidUntil = 0
	}
	return []Delivery{delivery}, nil
}

func number(raw any) (int64, error) {
	if value, ok := raw.(json.Number); ok {
		return value.Int64()
	}
	if value, ok := raw.(int64); ok {
		return value, nil
	}
	return 0, invalid("invalid-number")
}

func (s *Store) enqueue(ctx context.Context, tx *sql.Tx, aid string, node any, kind string, args map[string]any, key any, status string) (string, error) {
	payload, err := canonicalJSON(args)
	if err != nil {
		return "", err
	}
	id := randomID()
	_, err = tx.ExecContext(ctx, "INSERT INTO commands VALUES (?,?,?,?,?,?,?,?,?,?)",
		id, aid, node, key, kind, payload, digest(payload), status, "{}", s.now().Unix())
	if err == nil && status == "queued" {
		switch station := node.(type) {
		case string:
			s.pendingWork = append(s.pendingWork, station)
		case *string:
			if station != nil {
				s.pendingWork = append(s.pendingWork, *station)
			}
		}
	}
	return id, err
}

func publicReceipt(value any) any {
	switch value := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(value))
		for key, item := range value {
			switch strings.ReplaceAll(strings.ToLower(key), "-", "_") {
			case "execution_lease", "token", "password", "ssh_password", "authorization", "cookie", "client_secret", "private_key", "api_key":
				continue
			}
			out[key] = publicReceipt(item)
		}
		return out
	case []any:
		out := make([]any, len(value))
		for i, item := range value {
			out[i] = publicReceipt(item)
		}
		return out
	default:
		return value
	}
}

func (s *Store) receive(ctx context.Context, tx *sql.Tx, node string, receipt Receipt) error {
	if !slices.Contains([]string{"ok", "busy", "failed", "unknown"}, receipt.Status) || receipt.Result == nil {
		return invalid("invalid-receipt")
	}
	if !validText(receipt.CommandID, 128) {
		return invalid("invalid-text")
	}
	var aid, kind, status, payload string
	var created int64
	err := tx.QueryRowContext(ctx, "SELECT allocation,kind,status,args,created FROM commands WHERE node=? AND id=?",
		node, receipt.CommandID).Scan(&aid, &kind, &status, &payload, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return &Error{404, "unknown-command"}
	}
	if err != nil {
		return err
	}
	switch status {
	case "queued":
		return &Error{409, "undelivered-command"}
	case "sent":
		// A retry after the original receipt committed leaves that receipt intact.
	default:
		return nil
	}
	result, err := canonicalJSON(publicReceipt(receipt.Result))
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE commands SET status=?,result=?,args='{}' WHERE id=?",
		receipt.Status, result, receipt.CommandID); err != nil {
		return err
	}
	if receipt.Status == "ok" {
		handle := map[string]string{"terminal-open": "session_id", "task-start": "task_id"}[kind]
		if value, ok := receipt.Result[handle].(string); handle != "" && ok && value != "" {
			if _, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO handles VALUES (?,?,?)", aid, handle, value); err != nil {
				return err
			}
		}
	}
	switch {
	case kind == "claim" && (receipt.Status == "failed" || receipt.Status == "busy"):
		if _, err := tx.ExecContext(ctx, `UPDATE resources SET available=0 WHERE node=? AND id=(
			SELECT resource FROM allocations WHERE id=?)`, node, aid); err != nil {
			return err
		}
		return resolveUnclaimed(ctx, tx, aid)
	case (kind == "claim" || kind == "renew") && receipt.Status == "ok":
		var args struct{ TTL int64 }
		if err := json.Unmarshal([]byte(payload), &args); err != nil {
			return err
		}
		end := created + args.TTL
		if limit, ok := receipt.Result["expires"].(json.Number); ok {
			if seconds, err := limit.Float64(); err == nil && seconds < float64(end) {
				end = max(0, int64(seconds))
			}
		}
		state := "active"
		if end <= s.now().Unix() {
			state = "recovery"
		}
		var releasing bool
		if err := tx.QueryRowContext(ctx,
			"SELECT EXISTS(SELECT 1 FROM commands WHERE allocation=? AND kind='release' AND status='queued')", aid).Scan(&releasing); err != nil {
			return err
		}
		if releasing {
			state = "releasing"
		}
		_, err := tx.ExecContext(ctx, "UPDATE allocations SET state=?,expires=? WHERE id=?", state, end, aid)
		return err
	case kind == "release":
		state := "recovery"
		if receipt.Status == "ok" {
			state = "released"
		}
		_, err := tx.ExecContext(ctx, "UPDATE allocations SET state=? WHERE id=?", state, aid)
		return err
	case receipt.Status == "unknown" || kind == "renew":
		_, err := tx.ExecContext(ctx, "UPDATE allocations SET state='recovery' WHERE id=?", aid)
		return err
	}
	return nil
}
