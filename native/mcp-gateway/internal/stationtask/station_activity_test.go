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
		if err != nil || len(got) != 2 || got["mock-board"].Busy != first || got["other"].Busy != other {
			t.Fatalf("board activity %v, want mock-board=%t other=%t: %v", got, first, other, err)
		}
	}
	exec("INSERT INTO boards VALUES ('other')")
	exec("INSERT INTO tasks(id,state) VALUES ('plan','queued'),('worker','running')")
	exec("INSERT INTO task_board_targets VALUES ('plan','other')")
	check(false, true)
	exec("UPDATE tasks SET kind='file-copy' WHERE id='plan'")
	if got, err := readBoardTaskActivity(t.Context(), db); err != nil || !got["other"].Exclusive || got["other"].Paths["transfer"] != "queued" || got["mock-board"].Paths != nil {
		t.Fatal(got, err)
	}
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
	if got, err := readBoardTaskActivity(t.Context(), db); err != nil || !got["mock-board"].Recovery || got["mock-board"].Paths["transfer"] != "recovery" || got["other"].Recovery {
		t.Fatal(got, err)
	}
	exec("UPDATE flash_resource_holds SET resource='board:other',state='active'")
	check(false, true)
	exec("UPDATE flash_resource_holds SET resource='flash-target:fixture'")
	exec("INSERT INTO flash_targets VALUES ('fixture','mock-board')")
	exec("INSERT INTO task_flash_targets VALUES ('plan','fixture')")
	check(true, false)
	exec("UPDATE tasks SET kind='flash' WHERE id='plan'")
	exec("UPDATE flash_targets SET serial=NULL")
	if got, err := readBoardTaskActivity(t.Context(), db); err != nil || got["mock-board"].Paths != nil || got["other"].Paths != nil {
		t.Fatal(got, err)
	}
	check(true, true)
	exec("DELETE FROM flash_resource_holds")
	check(false, false)
}
