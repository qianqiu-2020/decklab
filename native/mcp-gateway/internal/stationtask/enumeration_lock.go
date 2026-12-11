package stationtask

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// Station-wide USB enumeration lock.
//
// Tasks that make USB devices re-enumerate share the station's enumeration
// domain and take a shared hold. Identification tasks that rely on "the only
// new enumeration after the controller acknowledged" take the exclusive hold.
// The lock reuses flash_resource_holds, so a task's terminal path releases it
// together with its other holds and crash recovery sees the same resources.
const (
	usbEnumerationPrefix    = "usb-enum:"
	usbEnumerationExclusive = usbEnumerationPrefix + "exclusive"
	usbEnumerationConflict  = "station USB enumeration is in use by another identification or flash task"
)

func usbEnumerationShared(taskID string) string {
	return usbEnumerationPrefix + "shared:" + taskID
}

func enumerationHold(resource string) bool {
	return strings.HasPrefix(resource, usbEnumerationPrefix)
}

// withoutEnumerationHolds returns the task's other holds. The enumeration hold
// is bookkeeping for admission only, so terminal/resume checks that count a
// task's own physical holds must ignore it.
func withoutEnumerationHolds(holds []recoveryHold) []recoveryHold {
	kept := holds[:0]
	for _, hold := range holds {
		if !enumerationHold(hold.Resource) {
			kept = append(kept, hold)
		}
	}
	return kept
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
	query := "SELECT task_id FROM flash_resource_holds WHERE task_id<>?"
	args := []any{taskID}
	if exclusive {
		query += " AND resource LIKE 'usb-enum:%'"
	} else {
		query += " AND resource=?"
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
	resource := usbEnumerationShared(taskID)
	if exclusive {
		resource = usbEnumerationExclusive
	}
	_, err := tx.ExecContext(ctx, "INSERT INTO flash_resource_holds VALUES(?,?,'active',?)", resource, taskID, now)
	return err
}
