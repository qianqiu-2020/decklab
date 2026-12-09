package store

import (
	"context"
	"database/sql"
	"sync"
	"time"
)

type workWaiter struct {
	changed chan struct{}
	readers int
}

// Only waiting stations have entries. SQLite retains the durable mailbox.
type workSignals struct {
	sync.Mutex
	waiters map[string]*workWaiter
}

func (s *workSignals) subscribe(node string) (<-chan struct{}, func()) {
	s.Lock()
	defer s.Unlock()
	if s.waiters == nil {
		s.waiters = make(map[string]*workWaiter)
	}
	waiter := s.waiters[node]
	if waiter == nil {
		waiter = &workWaiter{changed: make(chan struct{})}
		s.waiters[node] = waiter
	}
	waiter.readers++
	return waiter.changed, func() {
		s.Lock()
		defer s.Unlock()
		if current := s.waiters[node]; current == waiter {
			current.readers--
			if current.readers == 0 {
				delete(s.waiters, node)
			}
		}
	}
}

func (s *workSignals) notify(node string) {
	s.Lock()
	defer s.Unlock()
	if waiter := s.waiters[node]; waiter != nil {
		delete(s.waiters, node)
		close(waiter.changed)
	}
}

// WaitForWork observes a station mailbox without taking delivery or changing
// command ownership. Checking and subscribing while the write gate is held
// closes the race with a command committed just before the station waits.
func (s *Store) WaitForWork(ctx context.Context, token string, maxWait time.Duration) (bool, error) {
	var changed <-chan struct{}
	var unsubscribe func()
	ready, err := transaction(ctx, s, func(tx *sql.Tx) (bool, error) {
		node, _, err := stationFor(ctx, tx, token, false)
		if err != nil {
			return false, err
		}
		var queued bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM commands
			WHERE node=? AND status IN ('queued','sent'))`, node).Scan(&queued)
		if err == nil && !queued {
			changed, unsubscribe = s.work.subscribe(node)
		}
		return queued, err
	})
	if unsubscribe != nil {
		defer unsubscribe()
	}
	if err != nil || ready {
		return ready, err
	}
	timer := time.NewTimer(maxWait)
	defer timer.Stop()
	select {
	case <-changed:
		return true, nil
	case <-timer.C:
		return false, nil
	case <-ctx.Done():
		return false, ctx.Err()
	}
}
