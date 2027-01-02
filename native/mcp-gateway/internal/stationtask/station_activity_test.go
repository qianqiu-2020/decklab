//go:build decklab_registry_slice

package stationtask

import (
	"strings"
	"testing"
)

func TestImageCacheScopeDoesNotOccupyBoard(t *testing.T) {
	ctx := t.Context()
	db, claim := boardLeaseFixture(t)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	id := strings.Repeat("1", 24)
	exec("INSERT INTO tasks(id,kind,state) VALUES (?,'image-download','queued')", id)
	exec("INSERT INTO task_targets VALUES (?,?,?)", id, claim.Serial, imageDownloadTarget)
	check := func(stage string) {
		t.Helper()
		got, err := readBoardTaskActivity(ctx, db)
		if a, ok := got[claim.Serial]; err != nil || !ok || a.Busy || a.Recovery || a.Exclusive || len(a.Paths) > 0 {
			t.Errorf("%s: host task reported as board activity: %v, %v", stage, got, err)
		}
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err := pendingBoardTasks(ctx, tx, claim.Serial, "", ""); err != nil {
			t.Errorf("%s: image cache blocked board: %v", stage, err)
		}
		if err := requireTeamBoardIdle(ctx, tx, claim.Serial, ""); err != nil {
			t.Errorf("%s: image cache blocked a current-system test plan: %v", stage, err)
		}
	}
	check("downloading")
	exec("UPDATE tasks SET kind='image-prepare',state='running'")
	exec("UPDATE task_targets SET connection_id=?", imagePrepareTarget+id)
	exec("INSERT INTO flash_resource_holds VALUES (?,?,'active',1)", imageCacheResource+strings.Repeat("a", 64), id)
	check("preparing")
	// A serial migration may have indexed even the synthetic image target.
	exec("INSERT INTO connection_identities(connection_id,serial) VALUES (?,?)", imagePrepareTarget+id, claim.Serial)
	check("after serial migration")
	exec("UPDATE tasks SET state='interrupted'")
	exec("UPDATE flash_resource_holds SET state='recovery'")
	check("interrupted")
	if got, err := stationActivityWithOwners(ctx, db, "board_input_owners"); err != nil || !got.ResourceHolds || got.BlockingTaskID != id {
		t.Fatalf("lost the station hold: %+v, %v", got, err)
	}
	exec("INSERT INTO flash_resource_holds VALUES (?,?,'recovery',1)", "board:"+claim.Serial, id)
	if got, err := readBoardTaskActivity(ctx, db); err != nil || !got[claim.Serial].Recovery || !got[claim.Serial].Busy {
		t.Fatalf("explicit board hold must still block: %+v, %v", got, err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := requireTeamBoardIdle(ctx, tx, claim.Serial, ""); err != busyTeamRun {
		t.Fatalf("test plan ignored an explicit board hold: %v", err)
	}
}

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
