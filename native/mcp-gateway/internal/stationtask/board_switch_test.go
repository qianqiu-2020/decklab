//go:build decklab_registry_slice

package stationtask

import (
	"database/sql"
	"strings"
	"testing"
)

func TestBoardSwitchRetiresCurrentRoutingAndPreservesPriorTaskIdentity(t *testing.T) {
	conn, target := flashProbeFixture(t)
	ctx := t.Context()
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := conn.ExecContext(ctx, statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	connection := strings.Repeat("d", 24)
	history := strings.Repeat("e", 24)
	exec("ALTER TABLE boards ADD COLUMN last_seen REAL DEFAULT 1")
	exec("INSERT INTO connection_identities VALUES (?,?)", connection, target.Serial)
	exec("INSERT INTO tasks(id,kind,actor,state) VALUES (?,'flash','web','completed')", history)
	exec("INSERT INTO task_targets VALUES (?,?,?)", history, target.Serial, connection)
	exec("INSERT INTO task_flash_targets VALUES (?,?,?)", history, target.TargetID, target.Generation)
	exec("INSERT INTO events(serial,ts,actor,action,detail) VALUES(?,1,'collector','adb-usb-path','1-3')", target.Serial)

	req := boardSwitchRequest{Action: "apply", Serial: target.Serial, Connection: connection,
		Pending: strings.Repeat("f", 24), Path: "fixture-port"}
	_, err := boardSwitch(ctx, conn, req)
	checkDesktopFailure(t, err, 423) // Existing board execution lease.
	exec("UPDATE board_input_owners SET state='released'")
	exec("INSERT INTO flash_resource_holds VALUES(?,?,'recovery',1)", "flash-target:"+target.TargetID, history)
	_, err = boardSwitch(ctx, conn, req)
	checkDesktopFailure(t, err, 423)
	exec("DELETE FROM flash_resource_holds")

	exec(`CREATE TRIGGER fail_switch_audit BEFORE INSERT ON events WHEN NEW.action='switch-armed'
		BEGIN SELECT RAISE(ABORT,'fixture rollback'); END`)
	_, err = boardSwitch(ctx, conn, req)
	checkDesktopFailure(t, err, 503)
	var serial, generation string
	err = conn.QueryRowContext(ctx, "SELECT serial,generation FROM flash_targets WHERE id=?", target.TargetID).Scan(&serial, &generation)
	if err != nil || serial != target.Serial || generation != target.Generation {
		t.Fatalf("failed switch changed original USB association: %q %q %v", serial, generation, err)
	}
	exec("DROP TRIGGER fail_switch_audit")

	checked := req
	checked.Action = "check"
	approval, err := boardSwitch(ctx, conn, checked)
	if err != nil || !approval.Checked {
		t.Fatalf("valid prep: %+v %v", approval, err)
	}
	switched, err := boardSwitch(ctx, conn, req)
	if err != nil || switched.Pending != req.Pending || switched.Switched <= 0 {
		t.Fatalf("valid switch: %+v %v", switched, err)
	}
	_, err = boardSwitch(ctx, conn, req)
	checkDesktopFailure(t, err, 409)
	var current sql.NullString
	var before, originalBoard, path string
	err = conn.QueryRowContext(ctx, `SELECT generation,serial,
		(SELECT generation FROM task_flash_targets WHERE task_id=?),
		(SELECT serial FROM connection_identities WHERE connection_id=?),
		(SELECT detail FROM events WHERE serial=? AND action='adb-usb-path' ORDER BY id DESC LIMIT 1)
		FROM flash_targets WHERE id=?`, history, connection, target.Serial, target.TargetID).
		Scan(&generation, &current, &before, &originalBoard, &path)
	if err != nil || !taskReceiptID.MatchString(generation) || generation == target.Generation ||
		current.Valid || before != target.Generation || originalBoard != target.Serial || path != "" {
		t.Fatalf("switch did not preserve historical association or clear live routing: %q %v %q %q %q %v",
			generation, current, before, originalBoard, path, err)
	}
	when, err := readPendingBoardSwitch(ctx, conn, req.Path)
	if err != nil || when == nil || *when != switched.Switched {
		t.Fatalf("switch marker cannot be read on restart: %v %v", when, err)
	}
	_, err = desktopTransaction(ctx, conn, func(tx *sql.Tx) (bool, error) {
		return false, boardValidateTarget(ctx, tx, req.Serial, connection)
	})
	checkDesktopFailure(t, err, 409)
	if _, err := desktopTransaction(ctx, conn, func(tx *sql.Tx) (bool, error) {
		bound := boardIdentityRequest{Serial: req.Serial, Path: req.Path, ConnectionID: &req.Pending}
		return true, clearPendingBoardSwitch(ctx, tx, bound, switched.Switched+1)
	}); err != nil {
		t.Fatal(err)
	}
	if when, err := readPendingBoardSwitch(ctx, conn, req.Path); err != nil || when != nil {
		t.Fatalf("new binding did not end the durable pending marker: %v %v", when, err)
	}
}
