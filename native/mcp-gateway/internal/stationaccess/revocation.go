//go:build decklab_registry_slice

package stationaccess

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"time"
)

func (s *Store) Revoke(ctx context.Context, id string, activeOnly bool, issuer *string) (Grant, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Grant{}, err
	}
	defer tx.Rollback()
	var g Grant
	err = tx.QueryRowContext(ctx, "SELECT "+grantFields+" FROM grants WHERE id=?", id).Scan(g.destinations()...)
	if errors.Is(err, sql.ErrNoRows) {
		return Grant{}, ErrDenied
	}
	if err != nil {
		return Grant{}, err
	}
	if issuer != nil && g.Issuer != *issuer || activeOnly && g.Revoked != nil {
		return Grant{}, ErrDenied
	}
	if g.Revoked == nil {
		now := s.now().Unix()
		if _, err = tx.ExecContext(ctx, "UPDATE grants SET revoked=?,revocation_generation=revocation_generation+1 WHERE id=? AND revoked IS NULL", now, id); err != nil {
			return Grant{}, err
		}
		g.Revoked = &now
		g.Generation++
	}
	if err = tx.Commit(); err != nil {
		return Grant{}, err
	}
	return g, nil
}

func (s *Store) Pending(ctx context.Context) ([]Grant, error) {
	now := s.now().Unix()
	_, err := s.db.ExecContext(ctx, `UPDATE grants SET revoked=?,revocation_generation=revocation_generation+1
 WHERE revoked IS NULL AND expires IS NOT NULL AND expires<=?`, now, now)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, "SELECT "+grantFields+" FROM grants WHERE revoked IS NOT NULL AND backend_confirmed_generation<revocation_generation ORDER BY revoked,id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []Grant{}
	for rows.Next() {
		var g Grant
		if err = rows.Scan(g.destinations()...); err != nil {
			return nil, err
		}
		result = append(result, g)
	}
	return result, rows.Err()
}

type StopReceipt struct {
	Actor      string `json:"actor"`
	Generation int64  `json:"revocation_generation"`
	Stopped    bool   `json:"sessions_closed"`
}

func (s *Store) Confirm(ctx context.Context, g Grant, r StopReceipt) (bool, error) {
	if !r.Stopped || g.Actor != r.Actor || g.Generation != r.Generation || r.Generation <= 0 {
		return false, nil
	}
	x, err := s.db.ExecContext(ctx, `UPDATE grants SET backend_confirmed_generation=?
 WHERE id=? AND actor=? AND revoked IS NOT NULL AND revocation_generation=? AND backend_confirmed_generation<?`,
		r.Generation, g.ID, g.Actor, r.Generation, r.Generation)
	if err != nil {
		return false, err
	}
	n, err := x.RowsAffected()
	return n == 1, err
}

// Block persists a monotonic fence before any attempt to stop active work.
func (s *Store) Block(ctx context.Context, actor string, generation int64) (int64, error) {
	if !actorPattern.MatchString(actor) || generation < 1 {
		return 0, errors.New("invalid agent revocation")
	}
	s.gate.Lock()
	defer s.gate.Unlock()
	var actual int64
	err := s.db.QueryRowContext(ctx, `INSERT INTO actor_revocations VALUES(?,?,?)
 ON CONFLICT(actor) DO UPDATE SET generation=MAX(generation,excluded.generation),updated=excluded.updated RETURNING generation`,
		actor, generation, float64(s.now().UnixNano())/1e9).Scan(&actual)
	return actual, err
}

func (s *Store) CheckActor(ctx context.Context, actor string, generation int64) error {
	if !strings.HasPrefix(actor, "shared-agent/") {
		return nil
	}
	if generation != 0 || !actorPattern.MatchString(actor) {
		return ErrDenied
	}
	var blocked bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM actor_revocations WHERE actor=?)
 OR EXISTS(SELECT 1 FROM grants WHERE actor=? AND (revoked IS NOT NULL OR expires<=?))`, actor, actor, s.now().Unix()).Scan(&blocked)
	if err != nil {
		return err
	}
	if blocked {
		return ErrDenied
	}
	return nil
}

// Begin spans a synchronous collector request. The caller checks the returned
// function's error before publishing a response, even if the device succeeded.
func (s *Store) Begin(ctx context.Context, actor string, generation int64) (func() error, error) {
	s.gate.Lock()
	defer s.gate.Unlock()
	if err := s.CheckActor(ctx, actor, generation); err != nil {
		return nil, err
	}
	s.active[actor]++
	return sync.OnceValue(func() error {
		s.gate.Lock()
		defer s.gate.Unlock()
		s.active[actor]--
		if s.active[actor] == 0 {
			delete(s.active, actor)
		}
		return s.CheckActor(ctx, actor, generation)
	}), nil
}
func (s *Store) Idle(actor string) bool {
	s.gate.Lock()
	defer s.gate.Unlock()
	return s.active[actor] == 0
}

type StopFunc func(context.Context, Grant) (StopReceipt, error)

// Reconcile retries only a durable stop notification. Device commands never
// enter this loop. A missing or mismatched receipt leaves the record pending.
func (s *Store) Reconcile(ctx context.Context, stop StopFunc, wake <-chan struct{}) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	var sweep time.Time
	for ctx.Err() == nil {
		if now := s.now(); !now.Before(sweep) {
			if s.MCPTasks().Expire(ctx, now) == nil {
				sweep = now.Add(time.Minute)
			}
		}
		pending, err := s.Pending(ctx)
		if err == nil {
			for _, g := range pending {
				if ctx.Err() != nil {
					return
				}
				attempt, cancel := context.WithTimeout(ctx, 5*time.Second)
				r, err := stop(attempt, g)
				cancel()
				if err == nil {
					s.Confirm(ctx, g, r)
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case _, ok := <-wake:
			if !ok {
				wake = nil
			}
		}
	}
}
