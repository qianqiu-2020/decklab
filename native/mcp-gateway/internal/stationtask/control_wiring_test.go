//go:build decklab_registry_slice

package stationtask

import "testing"

func TestControlWiringChecksKnownAssignmentsAndDurableOccupancy(t *testing.T) {
	conn, board := boardLeaseFixture(t)
	ctx := t.Context()
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := conn.ExecContext(ctx, statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	target := map[string]bool{board.Serial: true}
	check := func(status int, targets map[string]bool) {
		t.Helper()
		err := checkControlWiring(ctx, conn, targets, nil, "")
		if status == 200 {
			if err != nil {
				t.Fatal(err)
			}
			return
		}
		checkDesktopFailure(t, err, status)
	}
	check(400, nil)
	check(200, map[string]bool{})
	check(409, map[string]bool{"missing": true})
	check(200, map[string]bool{"missing": false})
	check(200, target)
	exec("INSERT INTO identity_conflicts(serial) VALUES (?)", board.Serial)
	check(409, target)
	check(200, map[string]bool{board.Serial: false})
	exec("DELETE FROM identity_conflicts")

	exec("INSERT INTO tasks(id,kind,state) VALUES ('task','file-transfer','running')")
	exec("INSERT INTO task_targets VALUES ('task','',?)", board.ConnectionID)
	check(423, target)
	exec("UPDATE tasks SET state='failed' WHERE id='task'")
	check(200, target)
	exec("INSERT INTO flash_resource_holds VALUES (?,'task','recovery',0)", "board:"+board.Serial)
	check(423, target)
	exec("DELETE FROM flash_resource_holds")
	check(200, target)

	lease, err := mutateBoardLease(ctx, conn, board)
	if err != nil || lease.ExecutionLease == nil {
		t.Fatalf("claim fixture board: %+v %v", lease, err)
	}
	check(423, map[string]bool{board.Serial: false})
	exec("UPDATE board_input_owners SET expires=0")
	check(423, target)
	var state string
	if err := conn.QueryRowContext(ctx, "SELECT state FROM board_input_owners").Scan(&state); err != nil || state != "active" {
		t.Fatalf("wiring check must not renew or otherwise change the lease: %v %q", err, state)
	}
	exec("UPDATE board_input_owners SET state='released'")
	check(200, target)
}
