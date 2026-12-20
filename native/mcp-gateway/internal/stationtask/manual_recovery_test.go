//go:build decklab_registry_slice

package stationtask

import (
	"database/sql"
	"encoding/json"
	"errors"
	"testing"
)

func manualRecoveryBoardFixture(t *testing.T) (*sql.Conn, manualRecoveryRequest) {
	t.Helper()
	conn, admission := boardJournalFixture(t)
	id := claimBoardJournalTask(t, conn, admission)
	return conn, loseBoardExitReceipt(t, conn, admission, id)
}

func loseBoardExitReceipt(t *testing.T, conn *sql.Conn, admission boardAdmission, id string) manualRecoveryRequest {
	t.Helper()
	change := boardTransition{desktopTransition: desktopTransition{TaskID: id, Event: "issue",
		Result: json.RawMessage(runningBoardResult)}, Proof: admission.Proof}
	if changed, err := changeBoard(t.Context(), conn, change); err != nil || !changed {
		t.Fatalf("issue failed: %v", err)
	}
	change.Event, change.Result, change.Proof = "fail", nil, nil
	change.Error, change.Entered = "ADB 未收到退出回执，请从串口核对原命令", true
	if changed, err := changeBoard(t.Context(), conn, change); err != nil || !changed {
		t.Fatalf("could not keep unknown result: %v", err)
	}
	var revision float64
	if err := conn.QueryRowContext(t.Context(), "SELECT updated FROM tasks WHERE id=?", id).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	return manualRecoveryRequest{TaskID: id, Actor: "web", ExpectedUpdated: &revision,
		Stopped: true, Reason: "  confirmed from shared serial history  "}
}

func TestBoardReleaseReadinessTracksOriginalRecovery(t *testing.T) {
	ctx := t.Context()
	conn, a := boardJournalFixture(t)
	status := boardLeaseRequest{Action: "status", Serial: a.Serial, Actor: a.Actor, ClientID: a.ClientID, CheckRelease: true}
	check := func(want bool) {
		t.Helper()
		result, err := mutateBoardLease(ctx, conn, status)
		owner := result.InputOwner
		if err != nil || owner == nil || owner.ID != a.Proof.ID || owner.Generation != a.Proof.Generation ||
			owner.ReleaseReady == nil || *owner.ReleaseReady != want || result.ExecutionLease != nil || result.ReleasedLease != nil {
			t.Fatalf("expected release readiness %t for the original owner, got %+v, %v", want, owner, err)
		}
	}
	release := boardLeaseRequest{Action: "release", Serial: a.Serial, Actor: a.Actor, ClientID: a.ClientID, Proof: a.Proof}
	check(true)
	id := claimBoardJournalTask(t, conn, a)
	check(false)
	recovery := loseBoardExitReceipt(t, conn, a, id)
	check(false)
	_, err := mutateBoardLease(ctx, conn, release)
	checkDesktopFailure(t, err, 423)
	renew := release
	renew.Action, renew.TTL = "renew", 300
	if _, err := mutateBoardLease(ctx, conn, renew); err != nil {
		t.Fatal(err)
	}
	check(false)
	if changed, err := recoverSupportedOperation(ctx, conn, recovery, false, true); err != nil || !changed {
		t.Fatalf("operator confirmation failed: %v", err)
	}
	check(true)
	if _, err := mutateBoardLease(ctx, conn, release); err != nil {
		t.Fatal(err)
	}
	confirmed, err := mutateBoardLease(ctx, conn, status)
	if err != nil || confirmed.InputOwner != nil || confirmed.ReleasedLease == nil ||
		confirmed.ReleasedLease.ID != a.Proof.ID || confirmed.ReleasedLease.Generation != a.Proof.Generation {
		t.Fatal("missing confirmation for original client", err)
	}
	other := status
	other.Actor = "another-client"
	if reply, err := mutateBoardLease(ctx, conn, other); err != nil || reply.ReleasedLease != nil {
		t.Fatal("release confirmation escaped its actor", err)
	}
	next, err := mutateBoardLease(ctx, conn, boardLeaseRequest{Action: "claim", Serial: a.Serial, Actor: a.Actor,
		ClientID: a.ClientID, ConnectionID: a.ConnectionID, TTL: 300})
	if err != nil || next.ExecutionLease == nil || next.ExecutionLease.Generation <= a.Proof.Generation {
		t.Fatalf("next job could not claim a new generation: %v", err)
	}
	if reply, err := mutateBoardLease(ctx, conn, status); err != nil || reply.ReleasedLease != nil || reply.InputOwner == nil {
		t.Fatal("previous generation reported after replacement", err)
	}
	_, err = mutateBoardLease(ctx, conn, release)
	checkDesktopFailure(t, err, 423)
	var state, outcome string
	if err := conn.QueryRowContext(ctx, "SELECT state,json_extract(result,'$._task_outcome') FROM tasks WHERE id=?", id).
		Scan(&state, &outcome); err != nil || state != "failed" || outcome != "unknown" {
		t.Fatalf("original failure was changed: %s %s %v", state, outcome, err)
	}
}

func TestReleasedLeaseWithheldDuringLaterFlash(t *testing.T) {
	ctx := t.Context()
	conn, a := boardJournalFixture(t)
	release := boardLeaseRequest{Action: "release", Serial: a.Serial, Actor: a.Actor, ClientID: a.ClientID, Proof: a.Proof}
	if _, err := mutateBoardLease(ctx, conn, release); err != nil {
		t.Fatal(err)
	}
	status := boardLeaseRequest{Action: "status", Serial: a.Serial, Actor: a.Actor, ClientID: a.ClientID, CheckRelease: true}
	for _, stmt := range []string{
		"INSERT INTO tasks(id,kind,state) VALUES('later','hardware-flash','running')",
		"INSERT INTO flash_targets(id,serial) VALUES('target',NULL)",
		"INSERT INTO task_flash_targets(task_id,target_id) VALUES('later','target')",
	} {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	checkHidden := func() {
		t.Helper()
		reply, err := mutateBoardLease(ctx, conn, status)
		if err != nil || reply.InputOwner != nil || reply.ReleasedLease != nil {
			t.Fatal("reported release while an unbound flash still needs protection", err)
		}
	}
	checkHidden()
	if _, err := conn.ExecContext(ctx, "UPDATE tasks SET state='interrupted' WHERE id='later'"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, "INSERT INTO flash_resource_holds VALUES('usb:sample','later','recovery',1)"); err != nil {
		t.Fatal(err)
	}
	checkHidden()
}

func checkManualRecoveryFailure(t *testing.T, err error, status int, detail string) {
	t.Helper()
	var failure *QueueFailure
	if !errors.As(err, &failure) || failure.Status != status || failure.Detail != detail {
		t.Fatalf("want %d %q, got %v", status, detail, err)
	}
}

func TestManualADBRecoveryAppendsConfirmationAndReplaysOriginalRevision(t *testing.T) {
	conn, req := manualRecoveryBoardFixture(t)
	ctx := t.Context()

	if changed, err := recoverSupportedOperation(ctx, conn, req, true, true); err != nil || !changed {
		t.Fatalf("original confirmation failed: %v", err)
	}
	var state, outcome, command, reason, actor, eventDetail, leaseState string
	var cleanup, confirmed, holds, events int
	var prior, updated, confirmedAt float64
	err := conn.QueryRowContext(ctx, `SELECT state,updated,
		json_extract(result,'$._task_outcome'),json_extract(result,'$.cleanup_confirmed'),
		json_extract(result,'$.adb_receipt.command'),json_extract(result,'$.recovery_confirmation.reason'),
		json_extract(result,'$.recovery_confirmation.actor'),json_extract(result,'$.recovery_confirmation.confirmed_stopped'),
		json_extract(result,'$.recovery_confirmation.previous_updated'),json_extract(result,'$.recovery_confirmation.confirmed_at'),
		(SELECT count(*) FROM flash_resource_holds WHERE task_id=?),
		(SELECT count(*) FROM events WHERE action='operation-recovery-confirmed'),
		(SELECT detail FROM events WHERE action='operation-recovery-confirmed'),
		(SELECT state FROM board_input_owners WHERE serial='mock-board')
		FROM tasks WHERE id=?`, req.TaskID, req.TaskID).
		Scan(&state, &updated, &outcome, &cleanup, &command, &reason, &actor, &confirmed, &prior, &confirmedAt,
			&holds, &events, &eventDetail, &leaseState)
	if err != nil {
		t.Fatal(err)
	}
	if state != "failed" || outcome != "unknown" || cleanup != 0 || command != "printf fixture" || actor != "web" ||
		confirmed != 1 || prior != *req.ExpectedUpdated || updated == prior || updated != confirmedAt || holds != 0 || events != 1 ||
		reason != "confirmed from shared serial history" || eventDetail != req.TaskID+": "+reason || leaseState != "active" {
		t.Fatal("confirmation changed original outcome/lease or failed to release and audit the exact holds")
	}
	if changed, err := recoverSupportedOperation(ctx, conn, req, false, true); err != nil || changed {
		t.Fatalf("original request did not replay: %v", err)
	}
	req.Reason = "a different observation"
	_, err = recoverSupportedOperation(ctx, conn, req, false, true)
	checkManualRecoveryFailure(t, err, 409, "operation changed or its worker has not stopped")
	if err := conn.QueryRowContext(ctx, "SELECT count(*) FROM events WHERE action='operation-recovery-confirmed'").
		Scan(&events); err != nil || events != 1 {
		t.Fatalf("replay created a second audit: %d %v", events, err)
	}
}

func TestManualRecoveryFencesExactWorkerAndResources(t *testing.T) {
	conn, req := manualRecoveryBoardFixture(t)
	ctx := t.Context()
	invalid := req
	invalid.Actor = "fixture-read-only"
	_, err := recoverSupportedOperation(ctx, conn, invalid, false, true)
	checkManualRecoveryFailure(t, err, 403, "only the human owner may confirm operation recovery")
	invalid = req
	invalid.Stopped = false
	_, err = recoverSupportedOperation(ctx, conn, invalid, false, true)
	checkManualRecoveryFailure(t, err, 400, "recovery requires the observed task revision, stopped confirmation and reason")
	invalid = req
	invalid.Reason = "reason\nwith line break"
	_, err = recoverSupportedOperation(ctx, conn, invalid, false, true)
	checkManualRecoveryFailure(t, err, 400, "recovery requires the observed task revision, stopped confirmation and reason")
	invalid = req
	invalid.WorkerActive = true
	_, err = recoverSupportedOperation(ctx, conn, invalid, false, true)
	checkManualRecoveryFailure(t, err, 409, "operation changed or its worker has not stopped")
	invalid = req
	stale := *req.ExpectedUpdated - 1
	invalid.ExpectedUpdated = &stale
	_, err = recoverSupportedOperation(ctx, conn, invalid, false, true)
	checkManualRecoveryFailure(t, err, 409, "operation changed or its worker has not stopped")

	exec := func(statement string) {
		t.Helper()
		if _, err := conn.ExecContext(ctx, statement, req.TaskID); err != nil {
			t.Fatal(err)
		}
	}
	exec("UPDATE flash_resource_holds SET state='active' WHERE task_id=? AND resource='board:mock-board'")
	_, err = recoverSupportedOperation(ctx, conn, req, false, true)
	checkManualRecoveryFailure(t, err, 409, "operation recovery resources changed")
	exec("UPDATE flash_resource_holds SET state='recovery',resource='board:other-board' WHERE task_id=? AND resource='board:mock-board'")
	_, err = recoverSupportedOperation(ctx, conn, req, false, true)
	checkManualRecoveryFailure(t, err, 409, "operation recovery resources changed")
	exec("UPDATE flash_resource_holds SET resource='board:mock-board' WHERE task_id=? AND resource='board:other-board'")

	if _, err := conn.ExecContext(ctx, `CREATE TRIGGER reject_manual_audit BEFORE INSERT ON events
		WHEN new.action='operation-recovery-confirmed'
		BEGIN SELECT RAISE(ABORT, 'fixture refused audit'); END`); err != nil {
		t.Fatal(err)
	}
	if changed, err := recoverSupportedOperation(ctx, conn, req, false, true); err == nil || changed {
		t.Fatal("mutation committed without its audit")
	}
	var prior float64
	var confirmation sql.NullString
	var holds int
	err = conn.QueryRowContext(ctx, `SELECT updated,json_extract(result,'$.recovery_confirmation'),
		(SELECT count(*) FROM flash_resource_holds WHERE task_id=tasks.id AND state='recovery')
		FROM tasks WHERE id=?`, req.TaskID).Scan(&prior, &confirmation, &holds)
	if err != nil || prior != *req.ExpectedUpdated || confirmation.Valid || holds != 2 {
		t.Fatalf("audit failure did not roll back all writes: holds=%d err=%v", holds, err)
	}
}

func TestManualRecoveryDoesNotRewriteDesktopOrUnboundHistory(t *testing.T) {
	conn, req := manualRecoveryBoardFixture(t)
	ctx := t.Context()
	if _, err := conn.ExecContext(ctx, "UPDATE flash_details SET document='{}' WHERE task_id=?", req.TaskID); err != nil {
		t.Fatal(err)
	}
	_, err := recoverSupportedOperation(ctx, conn, req, true, true)
	checkManualRecoveryFailure(t, err, 409, "task has no operation cleanup recovery")
	if _, err := conn.ExecContext(ctx, "UPDATE tasks SET kind='desktop-input' WHERE id=?", req.TaskID); err != nil {
		t.Fatal(err)
	}
	_, err = recoverSupportedOperation(ctx, conn, req, true, true)
	checkManualRecoveryFailure(t, err, 409, "task has no operation cleanup recovery")
	var holds int
	if err := conn.QueryRowContext(ctx, "SELECT count(*) FROM flash_resource_holds WHERE task_id=?", req.TaskID).
		Scan(&holds); err != nil || holds != 2 {
		t.Fatalf("unbound or desktop history changed: holds=%d err=%v", holds, err)
	}
}

// A worker can stop without writing its final receipt. The operator may end
// that record, but only after the collector confirms no worker holds it.
func TestForceTerminationEndsAnIssuedTaskAndKeepsItsHoldsForRecovery(t *testing.T) {
	conn, admission := boardJournalFixture(t)
	ctx := t.Context()
	id := claimBoardJournalTask(t, conn, admission)
	change := boardTransition{desktopTransition: desktopTransition{TaskID: id, Event: "issue",
		Result: json.RawMessage(runningBoardResult)}, Proof: admission.Proof}
	if changed, err := changeBoard(ctx, conn, change); err != nil || !changed {
		t.Fatalf("issue failed: %v", err)
	}
	var revision float64
	if err := conn.QueryRowContext(ctx, "SELECT updated FROM tasks WHERE id=?", id).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	req := manualRecoveryRequest{TaskID: id, Actor: "web", ExpectedUpdated: &revision, Stopped: true,
		Reason: "worker exited without a receipt", Force: true}

	live := req
	live.WorkerActive = true
	_, err := recoverSupportedOperation(ctx, conn, live, true, true)
	checkManualRecoveryFailure(t, err, 409, "task worker is still active; cancel it first")
	stale := req
	staleRevision := revision - 1
	stale.ExpectedUpdated = &staleRevision
	_, err = recoverSupportedOperation(ctx, conn, stale, true, true)
	checkManualRecoveryFailure(t, err, 409, "operation changed or its worker has not stopped")
	if changed, err := recoverSupportedOperation(ctx, conn, req, true, true); err != nil || !changed {
		t.Fatalf("force termination failed: %v", err)
	}

	var state, outcome, message, confirmation, audit string
	var cleanup, holds, events int
	err = conn.QueryRowContext(ctx, `SELECT state,json_extract(result,'$._task_outcome'),
		json_extract(result,'$.cleanup_confirmed'),error,json_extract(result,'$.force_termination.reason'),
		(SELECT count(*) FROM flash_resource_holds WHERE task_id=tasks.id AND state='recovery'),
		(SELECT count(*) FROM events WHERE action='operation-force-terminated'),
		(SELECT detail FROM events WHERE action='operation-force-terminated')
		FROM tasks WHERE id=?`, id).Scan(&state, &outcome, &cleanup, &message, &confirmation, &holds, &events, &audit)
	if err != nil {
		t.Fatal(err)
	}
	if state != "interrupted" || outcome != "unknown" || cleanup != 0 || message != terminationMessage ||
		confirmation != req.Reason || holds != 2 || events != 1 || audit != id+": "+req.Reason {
		t.Fatalf("forced task kept its live state: %s %s cleanup=%d holds=%d events=%d audit=%q",
			state, outcome, cleanup, holds, events, audit)
	}
	// The confirmation step stays the operator's second decision.
	recovered := req
	recovered.Force = false
	if err := conn.QueryRowContext(ctx, "SELECT updated FROM tasks WHERE id=?", id).Scan(&recovered.ExpectedUpdated); err != nil {
		t.Fatal(err)
	}
	if changed, err := recoverSupportedOperation(ctx, conn, recovered, true, true); err != nil || !changed {
		t.Fatalf("recovery after forced termination failed: %v", err)
	}
	if err := conn.QueryRowContext(ctx, "SELECT count(*) FROM flash_resource_holds WHERE task_id=?", id).
		Scan(&holds); err != nil || holds != 0 {
		t.Fatalf("holds survived confirmation: %d %v", holds, err)
	}
}

func TestForceTerminationCancelsAnUndispatchedTaskAndReleasesItsHolds(t *testing.T) {
	conn, admission := boardJournalFixture(t)
	ctx := t.Context()
	id := claimBoardJournalTask(t, conn, admission)
	var revision float64
	if err := conn.QueryRowContext(ctx, "SELECT updated FROM tasks WHERE id=?", id).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	req := manualRecoveryRequest{TaskID: id, Actor: "web", ExpectedUpdated: &revision, Stopped: true,
		Reason: "worker never issued the command", Force: true}
	if changed, err := recoverSupportedOperation(ctx, conn, req, true, true); err != nil || !changed {
		t.Fatalf("force termination failed: %v", err)
	}
	var state, outcome string
	var holds int
	err := conn.QueryRowContext(ctx, `SELECT state,json_extract(result,'$._task_outcome'),
		(SELECT count(*) FROM flash_resource_holds WHERE task_id=tasks.id) FROM tasks WHERE id=?`, id).
		Scan(&state, &outcome, &holds)
	if err != nil || state != "cancelled" || outcome != "not-issued" || holds != 0 {
		t.Fatalf("undispatched task was not cancelled cleanly: %s %s holds=%d err=%v", state, outcome, holds, err)
	}
	// A finished task is no longer a zombie; recovery owns that path.
	if changed, err := recoverSupportedOperation(ctx, conn, req, true, true); err == nil || changed {
		t.Fatal("force termination rewrote a finished task")
	}
}
