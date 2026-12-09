package store

import (
	"context"
	"database/sql"
	"time"
)

func projectRevision(ctx context.Context, tx *sql.Tx, project string) (int64, error) {
	var revision int64
	err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT revision FROM project_revisions WHERE project=?),0)`, project).Scan(&revision)
	return revision, err
}

// WaitForProject returns the durable cursor for the project's allocation and
// receipt view. A reconnect can request the current view with its previous
// cursor; the allocation, command IDs and results remain in their own tables.
func (s *Store) WaitForProject(ctx context.Context, token string, after *int64, wait time.Duration) (int64, error) {
	var changed <-chan struct{}
	var unsubscribe func()
	read := func(tx *sql.Tx) (int64, error) {
		project, err := s.projectFor(ctx, tx, token)
		if err != nil {
			return 0, err
		}
		return projectRevision(ctx, tx, project)
	}
	initial, err := transaction(ctx, s, func(tx *sql.Tx) (int64, error) {
		project, err := s.projectFor(ctx, tx, token)
		if err != nil {
			return 0, err
		}
		revision, err := projectRevision(ctx, tx, project)
		if err == nil && after != nil && revision == *after {
			changed, unsubscribe = s.projects.subscribe(project)
		}
		return revision, err
	})
	if unsubscribe != nil {
		defer unsubscribe()
	}
	if err != nil || changed == nil {
		return initial, err
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-changed:
	case <-timer.C:
	case <-ctx.Done():
		return 0, ctx.Err()
	}
	return transaction(ctx, s, read)
}
