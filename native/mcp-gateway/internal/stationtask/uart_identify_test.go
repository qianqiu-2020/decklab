//go:build decklab_registry_slice

package stationtask

import (
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
)

func pendingUARTIdentifyFixture(t *testing.T) (*sql.Conn, boardAdmission, boardTransition) {
	t.Helper()
	conn, admission := boardJournalFixture(t)
	admission.Kind, admission.Serial, admission.USBPort, admission.Proof = uartIdentifyKind, "", "", nil
	admission.ConnectionID = strings.Repeat("a", 24)
	admission.Identify = &uartIdentifyAttachment{Path: "/fixture/by-path/u0", Device: "/fixture/tty0"}
	id := claimBoardJournalTask(t, conn, admission)
	change := boardTransition{Identify: true, desktopTransition: desktopTransition{TaskID: id, Event: "update"},
		Progress: json.RawMessage(`{"phase":"checking-probe-settings","done":0,"total":1,
			"stages":[{"phase":"checking-probe-settings","at_ms":1}]}`)}
	if changed, err := changeBoard(t.Context(), conn, change); err != nil || !changed {
		t.Fatalf("could not record the pending UART stage: %t %v", changed, err)
	}
	change.Event, change.Progress = "issue", nil
	if changed, err := changeBoard(t.Context(), conn, change); err != nil || !changed {
		t.Fatalf("could not dispatch the original request: %t %v", changed, err)
	}
	return conn, admission, change
}

func TestPendingUARTIdentifyRetainsReservationAfterUnknownResult(t *testing.T) {
	conn, admission, change := pendingUARTIdentifyFixture(t)
	ctx := t.Context()
	_, err := changeBoard(ctx, conn, change)
	checkDesktopFailure(t, err, 409)
	replacement := admission
	replacement.RequestID = "fixture-replacement-uart"
	replacement.ConnectionID = strings.Repeat("b", 24)
	_, err = acceptBoard(ctx, conn, replacement)
	checkDesktopFailure(t, err, 423)

	if count, err := RecoverBoard(ctx, conn); err != nil || count != 1 {
		t.Fatalf("could not recover the original UART task: %d %v", count, err)
	}
	var state, outcome string
	var recoveryHolds int
	err = conn.QueryRowContext(ctx, `SELECT state,json_extract(result,'$._task_outcome'),
		(SELECT count(*) FROM flash_resource_holds WHERE task_id=? AND state='recovery')
		FROM tasks WHERE id=?`, change.TaskID, change.TaskID).Scan(&state, &outcome, &recoveryHolds)
	if err != nil || state != "interrupted" || outcome != "unknown" || recoveryHolds != 2 {
		t.Fatalf("restart discarded the original attempt: %s %s %d %v", state, outcome, recoveryHolds, err)
	}
	replay, err := acceptBoard(ctx, conn, admission)
	if err != nil || !replay.Replayed || replay.TaskID != change.TaskID {
		t.Fatalf("original request did not replay after restart: %+v %v", replay, err)
	}
	_, err = acceptBoard(ctx, conn, replacement)
	checkDesktopFailure(t, err, 423)
}

func TestPendingUARTIdentifyCannotCompleteWithoutTheOriginalFrame(t *testing.T) {
	conn, _, change := pendingUARTIdentifyFixture(t)
	ctx := t.Context()
	change.Event = "update"
	change.Progress = json.RawMessage(`{"phase":"probe-finished","done":1,"total":1,
		"stages":[{"phase":"waiting-probe-response","at_ms":2},{"phase":"probe-finished","at_ms":4}]}`)
	if changed, err := changeBoard(ctx, conn, change); err != nil || !changed {
		t.Fatalf("could not record pending UART progress: %t %v", changed, err)
	}
	complete := change
	complete.Event, complete.Progress, complete.Result = "complete", nil, json.RawMessage(`{"identified":false}`)
	_, err := changeBoard(ctx, conn, complete)
	checkDesktopFailure(t, err, 409)

	change.Progress = json.RawMessage(`{"phase":"probe-finished","done":1,"total":1,
		"stages":[{"phase":"waiting-probe-response","at_ms":2},{"phase":"reading-probe-result","at_ms":3},
			{"phase":"probe-finished","at_ms":4}]}`)
	if changed, err := changeBoard(ctx, conn, change); err != nil || !changed {
		t.Fatalf("could not record the received frame: %t %v", changed, err)
	}
	if changed, err := changeBoard(ctx, conn, complete); err != nil || !changed {
		t.Fatalf("metadata-only probe did not complete: %t %v", changed, err)
	}
	var state, outcome string
	var identified, targets, holds int
	err = conn.QueryRowContext(ctx, `SELECT state,json_extract(result,'$._task_outcome'),
		json_extract(result,'$.identified'),
		(SELECT count(*) FROM task_board_targets WHERE task_id=?),
		(SELECT count(*) FROM flash_resource_holds WHERE task_id=?) FROM tasks WHERE id=?`,
		change.TaskID, change.TaskID, change.TaskID).Scan(&state, &outcome, &identified, &targets, &holds)
	if err != nil || state != "completed" || outcome != "observed" || identified != 0 || targets != 0 || holds != 0 {
		t.Fatalf("metadata-only probe created a board link or retained its holds: %s %s %d %d %d %v",
			state, outcome, identified, targets, holds, err)
	}
}
