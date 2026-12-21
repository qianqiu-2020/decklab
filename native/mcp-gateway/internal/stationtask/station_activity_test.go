//go:build decklab_registry_slice

package stationtask

import "testing"

func TestBoardTaskActivityResolvesOnlyAffectedBoards(t *testing.T) {
	db, _ := boardLeaseFixture(t)
	exec := func(q string) {
		t.Helper()
		if _, err := db.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	check := func(first, other bool) {
		t.Helper()
		got, err := readBoardTaskActivity(t.Context(), db)
		if err != nil || len(got) != 2 || got["mock-board"] != first || got["other"] != other {
			t.Fatalf("board activity %v, want mock-board=%t other=%t: %v", got, first, other, err)
		}
	}
	exec("INSERT INTO boards VALUES ('other')")
	exec("INSERT INTO tasks(id,state) VALUES ('plan','queued'),('worker','running')")
	exec("INSERT INTO task_board_targets VALUES ('plan','other')")
	check(false, true)
	exec("INSERT INTO task_targets VALUES ('worker','','mock-connection')")
	check(true, true)
	exec("UPDATE tasks SET state='cancelled' WHERE id='plan'")
	check(true, false)
	exec("UPDATE task_targets SET serial='other',connection_id=''")
	check(false, true)
	exec("UPDATE tasks SET state='interrupted' WHERE id='worker'")
	check(false, false)
	exec("DELETE FROM task_board_targets")
	exec("INSERT INTO flash_resource_holds VALUES ('team-plan:mock-board','plan','recovery',1)")
	check(true, false)
	exec("UPDATE flash_resource_holds SET resource='board:other',state='active'")
	check(false, true)
	exec("UPDATE flash_resource_holds SET resource='flash-target:fixture'")
	exec("INSERT INTO flash_targets VALUES ('fixture','mock-board')")
	exec("INSERT INTO task_flash_targets VALUES ('plan','fixture')")
	check(true, false)
	exec("UPDATE flash_targets SET serial=NULL")
	check(true, true)
	exec("DELETE FROM flash_resource_holds")
	check(false, false)
}
