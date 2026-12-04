//go:build decklab_registry_slice

package stationtask

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

const expectedTestBootMarker = "boot-09876543-4321-4321-8321-0123456789ab"
const retainedTestBootMarker = "boot-12345678-1234-4321-9321-0123456789ab"

func bootMarkerFixture(t *testing.T, serial, source string) (*sql.Conn, boardAdmission) {
	t.Helper()
	conn, admission := boardJournalFixture(t)
	addUARTIdentityRegistryColumns(t, conn)
	for _, stmt := range []string{
		"CREATE TABLE attachment_labels(port TEXT PRIMARY KEY,label TEXT NOT NULL)",
		"CREATE TABLE transfer_artifacts(id TEXT PRIMARY KEY,serial TEXT,task_id TEXT)",
		"ALTER TABLE connection_identities ADD COLUMN identified REAL DEFAULT 1",
	} {
		if _, err := conn.ExecContext(t.Context(), stmt); err != nil {
			t.Fatal(err)
		}
	}
	admission.Kind, admission.Serial, admission.USBPort, admission.Proof = uartIdentifyKind, serial, "", nil
	admission.ConnectionID = strings.Repeat("b", 24)
	admission.Identify = &uartIdentifyAttachment{Path: "fixture-usb-uart", Device: "/dev/ttyUSB0",
		BootMarker: expectedTestBootMarker}
	if serial != "" {
		facts := fmt.Sprintf(`{"serial":%q,"serial_source":%q}`, serial, source)
		if _, err := conn.ExecContext(t.Context(), `INSERT INTO boards(serial,info) VALUES(?,?)`, serial, facts); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.ExecContext(t.Context(), `INSERT INTO connection_identities(connection_id,serial) VALUES(?,?)`, admission.ConnectionID, serial); err != nil {
			t.Fatal(err)
		}
		admission.Identify.BootMarker = serial
	}
	return conn, admission
}

func bootMarkerStep(t *testing.T, conn *sql.Conn, taskID, event string, result, progress json.RawMessage, want int) {
	t.Helper()
	changed, err := changeBoard(t.Context(), conn, boardTransition{Identify: true, Progress: progress,
		desktopTransition: desktopTransition{TaskID: taskID, Event: event, Result: result, Entered: event == "fail"}})
	if want != 200 {
		checkDesktopFailure(t, err, want)
	} else if err != nil || !changed {
		t.Fatalf("boot marker %s: changed=%v error=%v", event, changed, err)
	}
}

func bootMarkerPhase(t *testing.T, conn *sql.Conn, taskID string, phases ...string) {
	t.Helper()
	progress := terminalOpenProgress{Total: 1, Phase: phases[len(phases)-1]}
	if progress.Phase == "probe-finished" {
		progress.Done = 1
	}
	for i, phase := range phases {
		progress.Stages = append(progress.Stages, terminalOpenStep{Phase: phase, At: int64(i + 1)})
	}
	raw, err := json.Marshal(progress)
	if err != nil {
		t.Fatal(err)
	}
	bootMarkerStep(t, conn, taskID, "update", nil, raw, 200)
}

func bootMarkerIssue(t *testing.T, conn *sql.Conn, taskID string) {
	t.Helper()
	bootMarkerPhase(t, conn, taskID, "checking-probe-settings")
	bootMarkerStep(t, conn, taskID, "issue", nil, nil, 409)
	bootMarkerPhase(t, conn, taskID, "checking-probe-settings", "acquiring-console", "checking-shell", "sending-probe")
	bootMarkerStep(t, conn, taskID, "issue", nil, nil, 200)
	bootMarkerStep(t, conn, taskID, "issue", nil, nil, 409)
}

func bootMarkerAuditCount(t *testing.T, conn *sql.Conn, serial string, expected int) {
	t.Helper()
	var count int
	err := conn.QueryRowContext(t.Context(), "SELECT count(*) FROM events WHERE serial=? AND action='boot-marker-initialized' AND detail=?",
		serial, bootMarkerPath).Scan(&count)
	if err != nil || count != expected {
		t.Fatalf("old reader audit rows: %d %v", count, err)
	}
}

func TestBootMarkerResultMustMatchTheOriginalWriteAndBinding(t *testing.T) {
	for _, tc := range []struct{ name, serial, status, marker string }{
		{"new pending marker", "", "created", expectedTestBootMarker},
		{"retained pending marker", "", "retained", retainedTestBootMarker},
		{"registered marker", expectedTestBootMarker, "retained", expectedTestBootMarker},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, admission := bootMarkerFixture(t, tc.serial, "boot-marker")
			ctx := t.Context()
			bad := admission
			bad.Actor = "shared-agent/fixture"
			_, err := acceptBoard(ctx, conn, bad)
			checkDesktopFailure(t, err, 400)
			if tc.serial == "" {
				bad = admission
				bad.Association = &uartAssociationRequest{}
				_, err = acceptBoard(ctx, conn, bad)
				checkDesktopFailure(t, err, 400)
			}
			id := claimBoardJournalTask(t, conn, admission)
			bootMarkerIssue(t, conn, id)
			if tc.serial != "" {
				otherConnection := strings.Repeat("c", 24)
				if _, err := conn.ExecContext(ctx, `INSERT INTO connection_identities(connection_id,serial) VALUES(?,?)`, otherConnection, tc.serial); err != nil {
					t.Fatal(err)
				}
				access := boardLeaseRequest{Action: "serial-access", Actor: "service", Serial: tc.serial,
					ConnectionID: otherConnection, UARTPath: "other-uart", TaskID: id}
				_, err := mutateBoardLease(ctx, conn, access)
				checkDesktopFailure(t, err, 423)
				access.ConnectionID, access.UARTPath = admission.ConnectionID, admission.Identify.Path
				if _, err := mutateBoardLease(ctx, conn, access); err != nil {
					t.Fatalf("original UART cannot use its own reservation: %v", err)
				}
			}
			bootMarkerPhase(t, conn, id, "waiting-probe-response", "reading-probe-result")
			if tc.status == "created" || tc.serial != "" {
				bad := json.RawMessage(fmt.Sprintf(`{"status":%q,"marker":%q}`, tc.status, retainedTestBootMarker))
				bootMarkerStep(t, conn, id, "boot-marker-observed", bad, nil, 409)
			}
			receipt := json.RawMessage(fmt.Sprintf(`{"status":%q,"marker":%q}`, tc.status, tc.marker))
			bootMarkerStep(t, conn, id, "boot-marker-observed", receipt, nil, 200)
			bootMarkerStep(t, conn, id, "boot-marker-observed", receipt, nil, 409)
			bootMarkerAuditCount(t, conn, tc.marker, 0)
			bootMarkerPhase(t, conn, id, "reading-probe-result", "applying-probe-result")
			identity := boardIdentityRequest{Action: "bind-uart-identify", IdentifyTaskID: id, ConnectionID: &admission.ConnectionID,
				Serial: tc.marker, Device: admission.Identify.Device, Path: admission.Identify.Path}
			identity.Info = json.RawMessage(fmt.Sprintf(`{"serial":%q,"serial_source":"boot-marker","boot_marker":"replacement"}`, tc.marker))
			_, err = mutateBoardIdentity(ctx, conn, identity)
			checkDesktopFailure(t, err, 409)
			identity.Info = json.RawMessage(fmt.Sprintf(`{"serial":%q,"serial_source":"boot-marker","boot_marker":%q}`, tc.marker, tc.marker))
			if changed, err := mutateBoardIdentity(ctx, conn, identity); err != nil || changed.Board == nil {
				t.Fatalf("bind marker: %+v %v", changed, err)
			}
			bootMarkerPhase(t, conn, id, "reading-probe-result", "applying-probe-result", "probe-finished")
			bootMarkerStep(t, conn, id, "complete", nil, nil, 200)
			bootMarkerAuditCount(t, conn, tc.marker, 1)
			var state, outcome, marker string
			var holds int
			err = conn.QueryRowContext(ctx, `SELECT state,json_extract(result,'$._task_outcome'),
				json_extract(result,'$.boot_marker_receipt.marker'),
				(SELECT count(*) FROM flash_resource_holds WHERE task_id=?) FROM tasks WHERE id=?`, id, id).
				Scan(&state, &outcome, &marker, &holds)
			if err != nil || state != "completed" || outcome != "observed" || marker != tc.marker || holds != 0 {
				t.Fatalf("unexpected boot marker result: %s %s %s %d %v", state, outcome, marker, holds, err)
			}
			if tc.serial == "" {
				target := *admission.Identify
				target.BootMarker = retainedTestBootMarker
				admission.Identify = &target
			}
			replay, err := acceptBoard(ctx, conn, admission)
			if err != nil || !replay.Replayed || replay.TaskID != id {
				t.Fatalf("old request not replayed: %+v %v", replay, err)
			}
			readOnly := *admission.Identify
			readOnly.BootMarker = ""
			admission.Identify = &readOnly
			_, err = acceptBoard(ctx, conn, admission)
			checkDesktopFailure(t, err, 409)
		})
	}
}

func TestBootMarkerRefusalOrUnknownKeepTheCorrectReservation(t *testing.T) {
	for _, tc := range []struct {
		name, serial, reason, state, outcome string
		issue, mismatch, restart             bool
		holds                                int
	}{
		{"recognized closed no-write", expectedTestBootMarker, "registered-marker-missing", "failed", "not-issued", true, false, false, 0},
		{"invalid retained file", expectedTestBootMarker, "invalid-existing-marker", "failed", "not-issued", true, false, false, 0},
		{"pending no-write after restart", "", "not-a-regular-file", "interrupted", "not-issued", true, false, true, 0},
		{"pending just before write", "", "", "interrupted", "not-issued", false, false, true, 0},
		{"pending no acknowledged response", "", "", "interrupted", "unknown", true, false, true, 2},
		{"known marker returned but wrong identity", expectedTestBootMarker, "", "failed", "unknown", true, true, false, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, admission := bootMarkerFixture(t, tc.serial, "boot-marker")
			ctx := t.Context()
			id := claimBoardJournalTask(t, conn, admission)
			if tc.issue {
				bootMarkerIssue(t, conn, id)
			}
			if tc.reason != "" || tc.mismatch {
				bootMarkerPhase(t, conn, id, "waiting-probe-response", "reading-probe-result")
			}
			if tc.reason != "" {
				bootMarkerStep(t, conn, id, "boot-marker-refused", json.RawMessage(`{"reason":"sync-failed"}`), nil, 400)
				refusal := json.RawMessage(fmt.Sprintf(`{"reason":%q}`, tc.reason))
				bootMarkerStep(t, conn, id, "boot-marker-refused", refusal, nil, 200)
			}
			if tc.mismatch {
				receipt := json.RawMessage(fmt.Sprintf(`{"status":"retained","marker":%q}`, tc.serial))
				bootMarkerStep(t, conn, id, "boot-marker-observed", receipt, nil, 200)
				bootMarkerPhase(t, conn, id, "reading-probe-result", "applying-probe-result")
				bootMarkerStep(t, conn, id, "mismatch", nil, nil, 409)
				bootMarkerAuditCount(t, conn, tc.serial, 0)
			}
			if tc.restart {
				if count, err := RecoverBoard(ctx, conn); err != nil || count != 1 {
					t.Fatalf("restart: count=%d err=%v", count, err)
				}
			} else {
				bootMarkerStep(t, conn, id, "fail", nil, nil, 200)
			}
			var state, outcome string
			var holds int
			var updated float64
			err := conn.QueryRowContext(ctx, `SELECT state,json_extract(result,'$._task_outcome'),updated,
				(SELECT count(*) FROM flash_resource_holds WHERE task_id=? AND state='recovery')
				FROM tasks WHERE id=?`, id, id).Scan(&state, &outcome, &updated, &holds)
			if err != nil || state != tc.state || outcome != tc.outcome || holds != tc.holds {
				t.Fatalf("wrong original task: %s %s %d %v", state, outcome, holds, err)
			}
			if tc.outcome == "unknown" {
				access := boardLeaseRequest{Action: "serial-access", Actor: "service", ConnectionID: strings.Repeat("c", 24),
					UARTPath: admission.Identify.Path}
				_, err := mutateBoardLease(ctx, conn, access)
				checkDesktopFailure(t, err, 423)
				recovery := manualRecoveryRequest{TaskID: id, Actor: "web", ExpectedUpdated: &updated,
					Stopped: true, Reason: "checked original UART"}
				if changed, err := recoverSupportedOperation(ctx, conn, recovery, false, true); err != nil || !changed {
					t.Fatalf("recovery audit: changed=%v err=%v", changed, err)
				}
				if _, err := mutateBoardLease(ctx, conn, access); err != nil {
					t.Fatalf("path remains blocked after recovery: %v", err)
				}
			}
		})
	}
}

func TestBootMarkerRejectsKnownBoardHardwareSerialSource(t *testing.T) {
	conn, admission := bootMarkerFixture(t, expectedTestBootMarker, "eeprom-onie")
	_, err := acceptBoard(t.Context(), conn, admission)
	checkDesktopFailure(t, err, 409)
}
