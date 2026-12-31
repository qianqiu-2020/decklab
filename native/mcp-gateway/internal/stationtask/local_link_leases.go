//go:build decklab_registry_slice

package stationtask

import (
	"context"
	"database/sql"
	"errors"
)

// These calls are collector-only. The collector checks the caller, the
// driver's reported generation and its live handles before using a session.
// The registry serializes decisions against existing task/lease admissions.
func (r *LocalRegistry) linkTransaction(ctx context.Context, name string, run func(context.Context, *sql.Tx, float64) error) error {
	_, err := useLocalOp(ctx, r, true, name, func(ctx context.Context, c *sql.Conn) (bool, error) {
		return desktopTransaction(ctx, c, func(tx *sql.Tx) (bool, error) {
			return true, run(ctx, tx, desktopJournalTime())
		})
	})
	return err
}

func (r *LocalRegistry) AcquireLink(ctx context.Context, l LinkLease) error {
	return r.linkTransaction(ctx, "acquire-link", func(ctx context.Context, tx *sql.Tx, now float64) error {
		return acquireLink(ctx, tx, l, now)
	})
}

// Both the passive directory and explicit lists use a single read snapshot,
// without queueing one writer per driver. Admission repeats every check
// inside the transaction that reserves the resource.
func (r *LocalRegistry) LinkAvailability(ctx context.Context, links []LinkLease) (map[string]error, error) {
	return readLocal(ctx, r, "link-availability", func(ctx context.Context, db journalReader) (map[string]error, error) {
		held, err := occupiedLinks(ctx, db)
		if err != nil {
			return nil, err
		}
		now := desktopJournalTime()
		blocked := map[string]error{}
		for _, l := range links {
			if err := linkAvailability(ctx, db, l, held, now); err != nil {
				var q *QueueFailure
				if !errors.As(err, &q) {
					return nil, err
				}
				blocked[l.Channel] = err
			}
		}
		return blocked, nil
	})
}

func (r *LocalRegistry) CheckLinkAvailable(ctx context.Context, l LinkLease) error {
	blocked, err := r.LinkAvailability(ctx, []LinkLease{l})
	if err != nil {
		return err
	}
	return blocked[l.Channel]
}

// CheckLinkConflicts rechecks a transient operation after the collector
// locks its actual transport. It grants no board or channel authorization.
func (r *LocalRegistry) CheckLinkConflicts(ctx context.Context, serial string, paths ...string) error {
	if serial == "" || len(paths) == 0 {
		return linkInvalid
	}
	_, err := readLocal(ctx, r, "link-conflicts", func(ctx context.Context, db journalReader) (bool, error) {
		return true, checkLinkPaths(ctx, db, serial, paths...)
	})
	return err
}

func (r *LocalRegistry) CheckLink(ctx context.Context, id string) error {
	return r.checkOrRenewLink(ctx, id, nil)
}

func (r *LocalRegistry) RenewLink(ctx context.Context, id string, expires float64) error {
	return r.checkOrRenewLink(ctx, id, &expires)
}

func (r *LocalRegistry) checkOrRenewLink(ctx context.Context, id string, expires *float64) error {
	var denied *QueueFailure
	err := r.linkTransaction(ctx, "check-link", func(ctx context.Context, tx *sql.Tx, now float64) error {
		if err := checkActiveLink(ctx, tx, id, now); err != nil {
			if !errors.As(err, &denied) {
				return err
			}
			// Commit the fence even when input is denied. The owner of the
			// actual handle must still confirm closure before release.
			return changeLinkState(ctx, tx, id, now, "recovery")
		}
		if expires == nil {
			return nil
		}
		if !validLinkDeadline(*expires, now) {
			return linkInvalid
		}
		_, err := tx.ExecContext(ctx, "UPDATE link_leases SET expires=?,updated=? WHERE id=? AND state='active'", *expires, now, id)
		return err
	})
	if err == nil && denied != nil {
		return denied
	}
	return err
}

// FenceLink and ReleaseLink are idempotent on the original session ID.
// The ID is never reused. Only call ReleaseLink after confirmed closure.
func (r *LocalRegistry) FenceLink(ctx context.Context, id string) error {
	return r.linkTransaction(ctx, "fence-link", func(ctx context.Context, tx *sql.Tx, now float64) error {
		return changeLinkState(ctx, tx, id, now, "recovery")
	})
}

func (r *LocalRegistry) ReleaseLink(ctx context.Context, id string) error {
	return r.linkTransaction(ctx, "release-link", func(ctx context.Context, tx *sql.Tx, now float64) error {
		return changeLinkState(ctx, tx, id, now, "released")
	})
}

func changeLinkState(ctx context.Context, tx *sql.Tx, id string, now float64, state string) error {
	if !taskReceiptID.MatchString(id) {
		return linkInvalid
	}
	_, err := tx.ExecContext(ctx, `UPDATE link_leases SET state=?,updated=?
		WHERE id=? AND (state='active' OR state='recovery' AND ?='released')`, state, now, id, state)
	return err
}

func (r *LocalRegistry) LinkLeases(ctx context.Context) ([]LinkLease, error) {
	return readLocal(ctx, r, "link-leases", occupiedLinks)
}
