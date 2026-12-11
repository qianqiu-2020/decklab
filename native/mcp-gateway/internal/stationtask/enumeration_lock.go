package stationtask

import (
	"context"
	"database/sql"
	"errors"
)

// Station-wide USB enumeration lock.
//
// Tasks that make USB devices re-enumerate share the station's enumeration
// domain and take a shared hold. Identification tasks that rely on "the only
// new enumeration after the controller acknowledged" take the exclusive hold.
//
// The lock has its own table instead of flash_resource_holds. Releases before
// this table existed count every flash_resource_holds row of a task during
// recovery, so a lock row there would make an older release refuse to recover
// after a rollback. Older releases never read this table.
//
// The Python schema owner creates the same statement at the current registry
// user_version, and a Go-owned station creates it at recovery, so either side
// may run first and a rollback can still open the registry.
const stationUSBEnumerationSchema = `CREATE TABLE IF NOT EXISTS station_usb_enumeration(task_id TEXT PRIMARY KEY, mode TEXT NOT NULL CHECK (mode IN ('shared','exclusive')), created REAL NOT NULL)`

const (
	usbEnumerationShared    = "shared"
	usbEnumerationExclusive = "exclusive"
	usbEnumerationConflict  = "station USB enumeration is in use by another identification or flash task"
)

func ensureUSBEnumeration(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, stationUSBEnumerationSchema)
	return err
}

// releaseUSBEnumeration ends a task's participation. It runs in the same
// transaction that makes the task terminal or releases its other holds.
func releaseUSBEnumeration(ctx context.Context, tx *sql.Tx, taskID string) error {
	if err := ensureUSBEnumeration(ctx, tx); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "DELETE FROM station_usb_enumeration WHERE task_id=?", taskID)
	return err
}

// sweepUSBEnumeration runs at startup recovery. It removes participation of
// any task that is no longer queued or running, including rows whose task an
// older release finished after a rollback. It also removes the lock rows that
// earlier development builds kept in flash_resource_holds, in any state, so
// they neither block admission nor change the hold counts recovery checks.
func sweepUSBEnumeration(ctx context.Context, tx *sql.Tx) error {
	if err := ensureUSBEnumeration(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM station_usb_enumeration
		WHERE task_id NOT IN (SELECT id FROM tasks WHERE state IN ('queued','running'))`); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "DELETE FROM flash_resource_holds WHERE resource LIKE 'usb-enum:%'")
	return err
}

func usbEnumerationFailure(blockingTask string) error {
	return &resourceTaskConflict{
		QueueFailure: &QueueFailure{Status: 423, Detail: usbEnumerationConflict},
		TaskID:       blockingTask,
	}
}

// usbEnumerationBlocker names the task whose hold conflicts with the requested
// participation. A shared participant only conflicts with the exclusive hold;
// an exclusive participant conflicts with any enumeration hold. A child task
// ignores its own parent's hold because the parent admitted it.
func usbEnumerationBlocker(ctx context.Context, tx *sql.Tx, taskID, parentTaskID string, exclusive bool) (string, error) {
	if err := ensureUSBEnumeration(ctx, tx); err != nil {
		return "", err
	}
	query := "SELECT task_id FROM station_usb_enumeration WHERE task_id<>?"
	args := []any{taskID}
	if !exclusive {
		query += " AND mode=?"
		args = append(args, usbEnumerationExclusive)
	}
	if parentTaskID != "" {
		query += " AND task_id<>?"
		args = append(args, parentTaskID)
	}
	query += " ORDER BY task_id LIMIT 1"
	var blocker string
	err := tx.QueryRowContext(ctx, query, args...).Scan(&blocker)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return blocker, err
}

// requireUSBEnumerationIdle checks one participation without taking a hold.
// Child tasks use it to stay blocked by an unrelated exclusive holder.
func requireUSBEnumerationIdle(ctx context.Context, tx *sql.Tx, taskID, parentTaskID string, exclusive bool) error {
	blocker, err := usbEnumerationBlocker(ctx, tx, taskID, parentTaskID, exclusive)
	if err != nil {
		return err
	}
	if blocker != "" {
		return usbEnumerationFailure(blocker)
	}
	return nil
}

// claimUSBEnumeration checks and records the task's participation in the same
// transaction that inserts its other holds. A child task (parentTaskID set)
// takes no hold of its own.
func claimUSBEnumeration(ctx context.Context, tx *sql.Tx, taskID, parentTaskID string, exclusive bool, now float64) error {
	if err := requireUSBEnumerationIdle(ctx, tx, taskID, parentTaskID, exclusive); err != nil {
		return err
	}
	if parentTaskID != "" {
		return nil
	}
	mode := usbEnumerationShared
	if exclusive {
		mode = usbEnumerationExclusive
	}
	_, err := tx.ExecContext(ctx, "INSERT INTO station_usb_enumeration(task_id,mode,created) VALUES(?,?,?)",
		taskID, mode, now)
	return err
}
