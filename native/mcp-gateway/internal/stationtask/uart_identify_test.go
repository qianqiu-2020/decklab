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

func addUARTIdentityRegistryColumns(t *testing.T, conn *sql.Conn) {
	t.Helper()
	for _, stmt := range []string{
		"ALTER TABLE boards ADD COLUMN label TEXT DEFAULT 'saved-label'",
		"ALTER TABLE boards ADD COLUMN info TEXT DEFAULT '{\"serial\":\"mock-board\"}'",
		"ALTER TABLE boards ADD COLUMN first_seen REAL DEFAULT 1",
		"ALTER TABLE boards ADD COLUMN last_seen REAL DEFAULT 1",
		"ALTER TABLE boards ADD COLUMN last_path TEXT DEFAULT ''",
		"ALTER TABLE boards ADD COLUMN last_dev TEXT DEFAULT ''",
	} {
		if _, err := conn.ExecContext(t.Context(), stmt); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRegisteredUARTIdentifyChecksLeaseAndOriginalAttachmentBeforeRefresh(t *testing.T) {
	conn, admission := boardJournalFixture(t)
	ctx := t.Context()
	admission.Kind, admission.USBPort = uartIdentifyKind, ""
	admission.ConnectionID = strings.Repeat("b", 24)
	admission.Identify = &uartIdentifyAttachment{Path: "/fixture/by-path/u0", Device: "/fixture/tty0"}
	addUARTIdentityRegistryColumns(t, conn)
	if _, err := conn.ExecContext(ctx, "UPDATE connection_identities SET connection_id=?", admission.ConnectionID); err != nil {
		t.Fatal(err)
	}
	noLease := admission
	noLease.Proof = nil
	_, err := acceptBoard(ctx, conn, noLease)
	checkDesktopFailure(t, err, 423)
	id := claimBoardJournalTask(t, conn, admission)
	change := boardTransition{Identify: true, desktopTransition: desktopTransition{TaskID: id, Event: "update"},
		Progress: json.RawMessage(`{"phase":"checking-probe-settings","done":0,"total":1,
			"stages":[{"phase":"checking-probe-settings","at_ms":1}]}`)}
	if changed, err := changeBoard(ctx, conn, change); err != nil || !changed {
		t.Fatalf("could not record probe progress: %t %v", changed, err)
	}
	change.Event, change.Progress = "issue", nil
	_, err = changeBoard(ctx, conn, change)
	checkDesktopFailure(t, err, 423)
	change.Proof = admission.Proof
	if changed, err := changeBoard(ctx, conn, change); err != nil || !changed {
		t.Fatalf("could not issue the leased probe: %t %v", changed, err)
	}
	change.Event, change.Proof = "update", nil
	change.Progress = json.RawMessage(`{"phase":"applying-probe-result","done":0,"total":1,
		"stages":[{"phase":"reading-probe-result","at_ms":2},{"phase":"applying-probe-result","at_ms":3}]}`)
	if changed, err := changeBoard(ctx, conn, change); err != nil || !changed {
		t.Fatalf("could not record the original UART frame: %t %v", changed, err)
	}
	bind := boardIdentityRequest{Action: "bind-uart-identify", IdentifyTaskID: id, Serial: "mock-board",
		Info: json.RawMessage(`{"serial":"mock-board","hostname":"refreshed"}`), ConnectionID: &admission.ConnectionID,
		Path: admission.Identify.Path, Device: admission.Identify.Device}
	wrong := bind
	wrong.Device = "/fixture/tty-replacement"
	_, err = mutateBoardIdentity(ctx, conn, wrong)
	checkDesktopFailure(t, err, 409)
	wrong = bind
	wrong.Serial, wrong.Info = "other-board", json.RawMessage(`{"serial":"other-board"}`)
	_, err = mutateBoardIdentity(ctx, conn, wrong)
	checkDesktopFailure(t, err, 409)
	if _, err := conn.ExecContext(ctx, "UPDATE board_input_owners SET generation=generation+1"); err != nil {
		t.Fatal(err)
	}
	_, err = mutateBoardIdentity(ctx, conn, bind)
	checkDesktopFailure(t, err, 423)
	if _, err := conn.ExecContext(ctx, "UPDATE board_input_owners SET generation=generation-1"); err != nil {
		t.Fatal(err)
	}
	reply, err := mutateBoardIdentity(ctx, conn, bind)
	if err != nil || reply.Board == nil || reply.Board.Label != "saved-label" || reply.Board.FirstSeen != 1 {
		t.Fatalf("current proof did not refresh the saved identity: %+v %v", reply, err)
	}
	var serial, hostname, outcome string
	var boards, audits int
	err = conn.QueryRowContext(ctx, `SELECT serial,json_extract(info,'$.hostname'),
		(SELECT json_extract(result,'$._task_outcome') FROM tasks WHERE id=?),
		(SELECT count(*) FROM boards),(SELECT count(*) FROM events WHERE action='identified')
		FROM boards WHERE serial='mock-board'`, id).Scan(&serial, &hostname, &outcome, &boards, &audits)
	if err != nil || serial != "mock-board" || hostname != "refreshed" || outcome != "observed" || boards != 1 || audits != 1 {
		t.Fatalf("refresh changed the original identity or failed to record evidence: %s %s %s %d %d %v",
			serial, hostname, outcome, boards, audits, err)
	}
}
