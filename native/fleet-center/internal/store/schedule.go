package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
)

type AllocationSpec struct {
	Capabilities []string `json:"capabilities"`
	Model        string   `json:"model"`
	TTL          int64    `json:"ttl"`
}

type AllocationRequest struct {
	RequestID    string   `json:"request_id"`
	Capabilities []string `json:"capabilities"`
	Model        string   `json:"model"`
	TTL          *int64   `json:"ttl"`
}

type Allocation struct {
	AllocationSpec
	ID                string  `json:"id"`
	Project           string  `json:"project"`
	State             string  `json:"state"`
	Node              *string `json:"node_id"`
	Resource          *string `json:"resource_id"`
	Serial            *string `json:"serial"`
	Created           int64   `json:"created"`
	Expires           int64   `json:"expires"`
	TaskSerialArchive bool    `json:"task_serial_archive"`
}

func validTTL(ttl int64) bool { return ttl >= 30 && ttl <= 3600 }

func (s *Store) Allocate(ctx context.Context, token string, request AllocationRequest) (Allocation, error) {
	return transaction(ctx, s, func(tx *sql.Tx) (Allocation, error) {
		var empty Allocation
		project, err := s.projectFor(ctx, tx, token)
		if err != nil {
			return empty, err
		}
		if !requestID.MatchString(request.RequestID) {
			return empty, invalid("invalid-request-id")
		}
		spec := AllocationSpec{Model: request.Model, TTL: 300}
		if request.Model != "" && !validText(request.Model, 128) {
			return empty, invalid("invalid-text")
		}
		if request.TTL != nil {
			spec.TTL = *request.TTL
		}
		if !validTTL(spec.TTL) {
			return empty, invalid("invalid-ttl")
		}
		spec.Capabilities, err = capabilities(append([]string{}, request.Capabilities...))
		if err != nil {
			return empty, err
		}
		payload, err := canonicalJSON(spec)
		if err != nil {
			return empty, err
		}
		var id, previous string
		err = tx.QueryRowContext(ctx, "SELECT id,spec FROM allocations WHERE project=? AND request_key=?", project, request.RequestID).Scan(&id, &previous)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			id = randomID()
			if _, err := tx.ExecContext(ctx, `INSERT INTO allocations(id,project,request_key,spec,state,created)
				VALUES(?,?,?,?,'queued',?)`, id, project, request.RequestID, payload, s.now().Unix()); err != nil {
				return empty, err
			}
		case err != nil:
			return empty, err
		case previous != payload:
			return empty, &Error{409, "request-conflict"}
		}
		if err := s.schedule(ctx, tx, project); err != nil {
			return empty, err
		}
		s.pendingProjects = append(s.pendingProjects, project)
		return allocation(ctx, tx, project, id)
	})
}

const allocationColumns = `SELECT a.id,a.project,a.state,a.node,a.resource,a.serial,a.created,a.expires,a.spec,COALESCE(r.caps,'[]')
	FROM allocations a LEFT JOIN resources r ON r.node=a.node AND r.id=a.resource`

type scanner interface {
	Scan(...any) error
}

func readAllocation(row scanner) (Allocation, error) {
	var out Allocation
	var spec, rawCaps string
	if err := row.Scan(&out.ID, &out.Project, &out.State, &out.Node, &out.Resource, &out.Serial, &out.Created,
		&out.Expires, &spec, &rawCaps); err != nil {
		return out, err
	}
	var caps []string
	if err := json.Unmarshal([]byte(rawCaps), &caps); err != nil {
		return out, err
	}
	out.TaskSerialArchive = slices.Contains(caps, "task-serial-log")
	err := json.Unmarshal([]byte(spec), &out.AllocationSpec)
	return out, err
}

func allocation(ctx context.Context, tx *sql.Tx, project, id string) (Allocation, error) {
	out, err := readAllocation(tx.QueryRowContext(ctx, allocationColumns+" WHERE a.project=? AND a.id=?", project, id))
	if errors.Is(err, sql.ErrNoRows) {
		err = &Error{404, "allocation-not-found"}
	}
	return out, err
}

func (s *Store) Allocation(ctx context.Context, token, id string) (Allocation, error) {
	return transaction(ctx, s, func(tx *sql.Tx) (Allocation, error) {
		project, err := s.projectFor(ctx, tx, token)
		if err != nil {
			return Allocation{}, err
		}
		if err := s.expire(ctx, tx); err != nil {
			return Allocation{}, err
		}
		return allocation(ctx, tx, project, id)
	})
}

func (s *Store) Allocations(ctx context.Context, token string) ([]Allocation, error) {
	return transaction(ctx, s, func(tx *sql.Tx) ([]Allocation, error) {
		project, err := s.projectFor(ctx, tx, token)
		if err != nil {
			return nil, err
		}
		if err := s.expire(ctx, tx); err != nil {
			return nil, err
		}
		rows, err := tx.QueryContext(ctx, allocationColumns+" WHERE a.project=? ORDER BY a.rowid DESC LIMIT 200", project)
		return readRows(rows, err, func(row *sql.Rows) (Allocation, error) { return readAllocation(row) })
	})
}

func (s *Store) expire(ctx context.Context, tx *sql.Tx) error {
	now := s.now().Unix()
	if _, err := tx.ExecContext(ctx, "UPDATE allocations SET state='recovery' WHERE state='active' AND expires<=?", now); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE commands SET status='failed',args='{}',result='{"error":"allocation-in-recovery"}'
		WHERE status='queued' AND kind NOT IN ('release','task-get','terminal-read','terminal-close')
		AND allocation IN (SELECT id FROM allocations WHERE state='recovery')`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE commands SET status='failed',args='{}',result='{"error":"allocation-expired"}'
		WHERE status='queued' AND kind='terminal-read' AND allocation IN (SELECT id FROM allocations WHERE expires<=?)`, now); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE commands SET result='{"expired":true}'
		WHERE kind IN ('terminal-read','task-serial-log') AND status='ok' AND created<? AND result!='{"expired":true}'`, now-900)
	return err
}

func (s *Store) schedule(ctx context.Context, tx *sql.Tx, project string) error {
	if err := s.expire(ctx, tx); err != nil {
		return err
	}
	type claim struct{ command, allocation, project, spec, node, resource, serial, connection string }
	rows, err := tx.QueryContext(ctx, `SELECT c.id,a.id,a.project,a.spec,a.node,a.resource,a.serial,a.connection
		FROM commands c JOIN allocations a ON a.id=c.allocation
		WHERE c.kind='claim' AND c.status='queued' AND (a.project=? OR EXISTS (
			SELECT 1 FROM resources r JOIN nodes n ON n.id=r.node WHERE r.serial=a.serial AND n.project=?))`, project, project)
	pending, err := readRows(rows, err, func(row *sql.Rows) (claim, error) {
		var c claim
		err := row.Scan(&c.command, &c.allocation, &c.project, &c.spec, &c.node, &c.resource, &c.serial, &c.connection)
		return c, err
	})
	if err != nil {
		return err
	}
	for _, c := range pending {
		var model, caps string
		err := tx.QueryRowContext(ctx, `SELECT r.model,r.caps FROM resources r JOIN nodes n ON n.id=r.node
			WHERE r.node=? AND r.id=? AND r.serial=? AND r.connection=? AND r.available=1 AND n.paused=0
			AND n.seen>?`,
			c.node, c.resource, c.serial, c.connection, s.cutoff()).Scan(&model, &caps)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		candidate := err == nil
		if candidate {
			identities, err := s.resourceIdentities(ctx, tx, []string{c.serial})
			if err != nil {
				return err
			}
			var spec AllocationSpec
			var provided []string
			if err := json.Unmarshal([]byte(c.spec), &spec); err != nil {
				return err
			}
			if err := json.Unmarshal([]byte(caps), &provided); err != nil {
				return err
			}
			candidate = identities.status(c.serial, c.node, c.resource) == identityCurrent && matches(spec, model, provided)
		}
		if !candidate {
			if err := unissued(ctx, tx, c.allocation, c.command); err != nil {
				return err
			}
			s.pendingProjects = append(s.pendingProjects, c.project)
		}
	}
	rows, err = tx.QueryContext(ctx, "SELECT id,spec FROM allocations WHERE project=? AND state='queued' ORDER BY rowid", project)
	type queued struct {
		id   string
		spec AllocationSpec
	}
	requests, err := readRows(rows, err, func(row *sql.Rows) (queued, error) {
		var request queued
		var raw string
		if err := row.Scan(&request.id, &raw); err != nil {
			return request, err
		}
		err := json.Unmarshal([]byte(raw), &request.spec)
		return request, err
	})
	if err != nil || len(requests) == 0 {
		return err
	}
	resources, err := s.inventory(ctx, tx, project)
	if err != nil {
		return err
	}
	for _, request := range requests {
		index := slices.IndexFunc(resources, func(r Resource) bool {
			return r.Available && matches(request.spec, r.Model, r.Capabilities)
		})
		if index < 0 {
			continue
		}
		r := resources[index]
		resources[index].Available = false
		if _, err := tx.ExecContext(ctx, `UPDATE allocations SET state='claiming',node=?,resource=?,serial=?,connection=? WHERE id=?`,
			r.NodeID, r.ID, r.Serial, r.Connection, request.id); err != nil {
			return err
		}
		if _, err := s.enqueue(ctx, tx, request.id, r.NodeID, "claim",
			map[string]any{"ttl": request.spec.TTL, "project": project, "capabilities": request.spec.Capabilities}, nil, "queued"); err != nil {
			return err
		}
	}
	return nil
}

func unissued(ctx context.Context, tx *sql.Tx, aid, cid string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE commands SET status='failed',result='{"error":"not-issued"}' WHERE id=?`, cid); err != nil {
		return err
	}
	return resolveUnclaimed(ctx, tx, aid)
}

func resolveUnclaimed(ctx context.Context, tx *sql.Tx, aid string) error {
	result, err := tx.ExecContext(ctx, "UPDATE commands SET status='ok' WHERE allocation=? AND kind='release' AND status='queued'", aid)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	state := "queued"
	if count > 0 {
		state = "released"
	}
	_, err = tx.ExecContext(ctx, "UPDATE allocations SET state=?,node=NULL,resource=NULL,connection=NULL,serial=NULL WHERE id=?", state, aid)
	return err
}
