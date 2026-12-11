//go:build decklab_registry_slice

package stationtask

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func enumerationFixtureTask(t *testing.T, conn *sql.Conn, id, kind, state string) {
	t.Helper()
	if _, err := conn.ExecContext(t.Context(),
		"INSERT INTO tasks(id,kind,actor,state,result) VALUES(?,?,'web',?,'{}')", id, kind, state); err != nil {
		t.Fatal(err)
	}
}

func claimEnumeration(t *testing.T, conn *sql.Conn, taskID, parent string, exclusive bool) error {
	t.Helper()
	var err error
	if _, txErr := desktopTransaction(t.Context(), conn, func(tx *sql.Tx) (bool, error) {
		err = claimUSBEnumeration(t.Context(), tx, taskID, parent, exclusive, 1)
		return true, nil
	}); txErr != nil {
		t.Fatal(txErr)
	}
	return err
}

func enumerationHoldsOf(t *testing.T, conn *sql.Conn, taskID string) []string {
	t.Helper()
	rows, err := conn.QueryContext(t.Context(),
		"SELECT resource FROM flash_resource_holds WHERE task_id=? AND resource LIKE 'usb-enum:%' ORDER BY resource", taskID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var resources []string
	for rows.Next() {
		var resource string
		if err := rows.Scan(&resource); err != nil {
			t.Fatal(err)
		}
		resources = append(resources, resource)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return resources
}

func checkEnumerationConflict(t *testing.T, err error, blocker string) {
	t.Helper()
	var conflict *resourceTaskConflict
	if !errors.As(err, &conflict) || conflict.Status != 423 || conflict.TaskID != blocker ||
		conflict.Detail != usbEnumerationConflict {
		t.Fatalf("expected 423 naming %s: %+v %v", blocker, conflict, err)
	}
}

func TestUSBEnumerationAllowsConcurrentSharedParticipants(t *testing.T) {
	conn, _ := desktopFixture(t)
	first, second := strings.Repeat("1", 24), strings.Repeat("2", 24)
	enumerationFixtureTask(t, conn, first, "flash", "running")
	enumerationFixtureTask(t, conn, second, "flash", "running")
	if err := claimEnumeration(t, conn, first, "", false); err != nil {
		t.Fatal(err)
	}
	if err := claimEnumeration(t, conn, second, "", false); err != nil {
		t.Fatalf("a second enumeration participant was blocked: %v", err)
	}
	if got := enumerationHoldsOf(t, conn, first); len(got) != 1 || got[0] != usbEnumerationShared(first) {
		t.Fatalf("unexpected first hold: %v", got)
	}
	if got := enumerationHoldsOf(t, conn, second); len(got) != 1 || got[0] != usbEnumerationShared(second) {
		t.Fatalf("unexpected second hold: %v", got)
	}
}

func TestUSBEnumerationRejectsMismatchedParticipationAndNamesBlocker(t *testing.T) {
	for _, tc := range []struct {
		name            string
		holderExclusive bool
		claimExclusive  bool
	}{
		{"shared blocks exclusive", false, true},
		{"exclusive blocks shared", true, false},
		{"exclusive blocks exclusive", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, _ := desktopFixture(t)
			holder, claimant := strings.Repeat("3", 24), strings.Repeat("4", 24)
			enumerationFixtureTask(t, conn, holder, "flash", "running")
			enumerationFixtureTask(t, conn, claimant, "flash", "running")
			if err := claimEnumeration(t, conn, holder, "", tc.holderExclusive); err != nil {
				t.Fatal(err)
			}
			err := claimEnumeration(t, conn, claimant, "", tc.claimExclusive)
			checkEnumerationConflict(t, err, holder)
			if got := enumerationHoldsOf(t, conn, claimant); len(got) != 0 {
				t.Fatalf("denied claimant left a hold: %v", got)
			}
			var state string
			if err := conn.QueryRowContext(t.Context(), "SELECT state FROM tasks WHERE id=?", holder).Scan(&state); err != nil ||
				state != "running" {
				t.Fatalf("blocking task lost: %q %v", state, err)
			}
		})
	}
}

func TestUSBEnumerationChildOfHolderIsAllowedButUnrelatedChildIsBlocked(t *testing.T) {
	conn, _ := desktopFixture(t)
	parent, unrelated := strings.Repeat("5", 24), strings.Repeat("6", 24)
	child, stranger, otherBoard := strings.Repeat("7", 24), strings.Repeat("8", 24), strings.Repeat("9", 24)
	for _, id := range []string{parent, unrelated, child, stranger, otherBoard} {
		enumerationFixtureTask(t, conn, id, "flash", "running")
	}
	if err := claimEnumeration(t, conn, parent, "", true); err != nil {
		t.Fatal(err)
	}
	if err := claimEnumeration(t, conn, child, parent, false); err != nil {
		t.Fatalf("a child of the holder was blocked: %v", err)
	}
	if got := enumerationHoldsOf(t, conn, child); len(got) != 0 {
		t.Fatalf("a child must not take its own hold: %v", got)
	}
	// A child of an unrelated task is still blocked by the exclusive holder,
	// even when that child's own parent only holds the shared lock.
	err := claimEnumeration(t, conn, stranger, unrelated, false)
	checkEnumerationConflict(t, err, parent)

	// Without the exclusive holder the shared parent's child is admitted.
	clean, _ := desktopFixture(t)
	enumerationFixtureTask(t, clean, otherBoard, "flash", "running")
	enumerationFixtureTask(t, clean, stranger, "flash", "running")
	if err := claimEnumeration(t, clean, otherBoard, "", false); err != nil {
		t.Fatal(err)
	}
	if err := claimEnumeration(t, clean, stranger, otherBoard, false); err != nil {
		t.Fatalf("a shared parent's child was blocked: %v", err)
	}
}

func TestUSBEnumerationTerminalPathsReleaseEveryParticipantKind(t *testing.T) {
	kinds := []struct {
		name      string
		exclusive bool
	}{
		{"download", false},
		{"board-control", false},
		{"fastboot-sequence", false},
		{"ram-boot", false},
		{"flash-reset", false},
		{"flash-loader", false},
		{"eeprom-loader", false},
		{"identify-slot", true},
		{"identify-uart", false},
	}
	for _, kind := range kinds {
		for _, release := range []bool{true, false} {
			name := kind.name + "/release"
			if !release {
				name = kind.name + "/retain-physical-holds"
			}
			t.Run(name, func(t *testing.T) {
				conn, _ := desktopFixture(t)
				id := strings.Repeat("a", 24)
				enumerationFixtureTask(t, conn, id, "flash", "running")
				if err := claimEnumeration(t, conn, id, "", kind.exclusive); err != nil {
					t.Fatal(err)
				}
				if got := enumerationHoldsOf(t, conn, id); len(got) != 1 {
					t.Fatalf("%s did not take its hold: %v", kind.name, got)
				}
				if _, err := desktopTransaction(t.Context(), conn, func(tx *sql.Tx) (bool, error) {
					return true, finishBoardHolds(t.Context(), tx, id, 2, release)
				}); err != nil {
					t.Fatal(err)
				}
				if got := enumerationHoldsOf(t, conn, id); len(got) != 0 {
					t.Fatalf("%s leaked its enumeration hold: %v", kind.name, got)
				}
			})
		}
	}
}

func TestUSBEnumerationCancelledBeforeStartReleasesItsHold(t *testing.T) {
	conn, req := boardJournalFixture(t)
	req.Kind, req.USBPort = "hardware-reset", ""
	accepted, err := acceptBoard(t.Context(), conn, req)
	if err != nil {
		t.Fatal(err)
	}
	if got := enumerationHoldsOf(t, conn, accepted.TaskID); len(got) != 1 ||
		got[0] != usbEnumerationShared(accepted.TaskID) {
		t.Fatalf("board control task did not take the shared hold: %v", got)
	}
	if changed, err := Schedule(t.Context(), conn, QueueRequest{TaskID: accepted.TaskID,
		Operation: "cancel", Requester: "web", TracksOutcome: true}); err != nil || !changed {
		t.Fatalf("cancel before start: %t %v", changed, err)
	}
	if got := enumerationHoldsOf(t, conn, accepted.TaskID); len(got) != 0 {
		t.Fatalf("cancelled task leaked its enumeration hold: %v", got)
	}
}

// A queued task whose cleanup is unconfirmed becomes terminal when it is
// cancelled, but its physical holds stay behind for manual recovery. The
// enumeration hold has no such use: no worker remains to release it, so a
// leaked shared hold would block every later identification.
func TestUSBEnumerationCancelWithUnknownOutcomeReleasesItsHold(t *testing.T) {
	conn, _ := desktopFixture(t)
	id := strings.Repeat("c", 24)
	enumerationFixtureTask(t, conn, id, "hardware-reset", "queued")
	if _, err := conn.ExecContext(t.Context(),
		`UPDATE tasks SET cancel_requested=1,result='{"cleanup_confirmed":false}' WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(t.Context(),
		"INSERT INTO flash_resource_holds VALUES('board:fixture-board',?,'active',0)", id); err != nil {
		t.Fatal(err)
	}
	if err := claimEnumeration(t, conn, id, "", false); err != nil {
		t.Fatal(err)
	}
	if _, err := Schedule(t.Context(), conn, QueueRequest{TaskID: id, Operation: "claim",
		Requester: "web", TracksOutcome: true}); err != nil {
		t.Fatalf("claim of a cancelled queued task: %v", err)
	}
	var state, outcome string
	if err := conn.QueryRowContext(t.Context(),
		`SELECT state,json_extract(result,'$._task_outcome') FROM tasks WHERE id=?`, id).
		Scan(&state, &outcome); err != nil || state != "cancelled" || outcome != "unknown" {
		t.Fatalf("task did not become a terminal unknown outcome: %q %q %v", state, outcome, err)
	}
	if got := enumerationHoldsOf(t, conn, id); len(got) != 0 {
		t.Fatalf("cancelled task leaked its enumeration hold: %v", got)
	}
	var physical int
	if err := conn.QueryRowContext(t.Context(),
		`SELECT count(*) FROM flash_resource_holds WHERE task_id=? AND resource='board:fixture-board'`, id).
		Scan(&physical); err != nil || physical != 1 {
		t.Fatalf("physical recovery hold was dropped: %d %v", physical, err)
	}
}

func TestUSBEnumerationRecoveryDeletesEnumerationHoldsAndKeepsPhysicalOnes(t *testing.T) {
	t.Run("interrupted board control", func(t *testing.T) {
		conn, req := boardJournalFixture(t)
		req.Kind, req.USBPort = "hardware-reset", ""
		id := claimBoardJournalTask(t, conn, req)
		if _, err := RecoverBoard(t.Context(), conn); err != nil {
			t.Fatal(err)
		}
		var state string
		if err := conn.QueryRowContext(t.Context(), "SELECT state FROM tasks WHERE id=?", id).Scan(&state); err != nil ||
			state != "interrupted" {
			t.Fatalf("task was not interrupted: %q %v", state, err)
		}
		if got := enumerationHoldsOf(t, conn, id); len(got) != 0 {
			t.Fatalf("interrupted task leaked its enumeration hold: %v", got)
		}
	})
	t.Run("restarted ram boot", func(t *testing.T) {
		db, req := ramBootFixture(t)
		runRamBootRequest(t, db, req, "accept")
		runRamBootRequest(t, db, req, "issue")
		if got := enumerationHoldsOf(t, db, req.TaskID); len(got) != 1 {
			t.Fatalf("ram boot did not take the shared hold: %v", got)
		}
		if _, err := RecoverBoard(t.Context(), db); err != nil {
			t.Fatal(err)
		}
		var state string
		var physicalHolds int
		if err := db.QueryRowContext(t.Context(), `SELECT state,
			(SELECT count(*) FROM flash_resource_holds WHERE task_id=? AND resource NOT LIKE 'usb-enum:%')
			FROM tasks WHERE id=?`, req.TaskID, req.TaskID).Scan(&state, &physicalHolds); err != nil ||
			state != "interrupted" || physicalHolds == 0 {
			t.Fatalf("restart did not keep the physical recovery holds: %q %d %v", state, physicalHolds, err)
		}
		if got := enumerationHoldsOf(t, db, req.TaskID); len(got) != 0 {
			t.Fatalf("restarted task leaked its enumeration hold: %v", got)
		}
	})
}

func TestUSBEnumerationIdentificationTakesTheExclusiveHold(t *testing.T) {
	conn, req, _ := setupPendingSlot(t)
	id := claimBoardJournalTask(t, conn, req)
	if got := enumerationHoldsOf(t, conn, id); len(got) != 1 || got[0] != usbEnumerationExclusive {
		t.Fatalf("slot identification did not take the exclusive hold: %v", got)
	}
	shared := strings.Repeat("b", 24)
	enumerationFixtureTask(t, conn, shared, "flash", "running")
	err := claimEnumeration(t, conn, shared, "", false)
	checkEnumerationConflict(t, err, id)
}

func TestUSBEnumerationFlashParticipantsTakeASharedHold(t *testing.T) {
	t.Run("ram boot", func(t *testing.T) {
		db, req := ramBootFixture(t)
		runRamBootRequest(t, db, req, "accept")
		if got := enumerationHoldsOf(t, db, req.TaskID); len(got) != 1 || got[0] != usbEnumerationShared(req.TaskID) {
			t.Fatalf("ram boot hold: %v", got)
		}
	})
	t.Run("url flash reset", func(t *testing.T) {
		db, req := flashStreamFixture(t)
		if _, err := flashPrepareJournal(t.Context(), db, req); err != nil {
			t.Fatal(err)
		}
		if got := enumerationHoldsOf(t, db, req.TaskID); len(got) != 1 || got[0] != usbEnumerationShared(req.TaskID) {
			t.Fatalf("stream reset hold: %v", got)
		}
	})
	t.Run("bootrom workspace", func(t *testing.T) {
		db, req, _ := flashWorkspaceBootROMFixture(t)
		req.Action = "execute-accept-workspace"
		if _, err := flashPrepareJournal(t.Context(), db, req); err != nil {
			t.Fatal(err)
		}
		if got := enumerationHoldsOf(t, db, req.TaskID); len(got) != 1 || got[0] != usbEnumerationShared(req.TaskID) {
			t.Fatalf("workspace loader hold: %v", got)
		}
	})
	t.Run("bootrom preview", func(t *testing.T) {
		db, req, _ := flashPreviewFixture(t)
		if _, err := db.ExecContext(t.Context(), `UPDATE flash_targets SET document=json_set(document,
			'$.mode','bootrom','$.supported',json('true'),'$.preparable',json('true'),
			'$.profile.id','auto-spacemit-gpt-v1','$.profile.chip_family','k3',
			'$.profile.bootrom_identity',json('{"version-brom":"fixture"}')) WHERE id=?`, req.TargetID); err != nil {
			t.Fatal(err)
		}
		req.Action = "accept"
		if _, err := flashPreviewJournal(t.Context(), db, req); err != nil {
			t.Fatal(err)
		}
		if got := enumerationHoldsOf(t, db, req.TaskID); len(got) != 1 || got[0] != usbEnumerationShared(req.TaskID) {
			t.Fatalf("preview loader hold: %v", got)
		}
	})
	t.Run("standalone bootrom eeprom", func(t *testing.T) {
		db, req := flashEEPROMFixture(t)
		if _, err := db.ExecContext(t.Context(),
			`UPDATE flash_targets SET document=json_set(document,'$.mode','bootrom') WHERE id=?`, req.TargetID); err != nil {
			t.Fatal(err)
		}
		req.EEPROMOperation, req.Action = flashEEPROMRead, "accept"
		if _, err := flashEEPROMJournal(t.Context(), db, req); err != nil {
			t.Fatal(err)
		}
		if got := enumerationHoldsOf(t, db, req.TaskID); len(got) != 1 || got[0] != usbEnumerationShared(req.TaskID) {
			t.Fatalf("eeprom loader hold: %v", got)
		}
	})
}

// A BootROM disk inventory and a BootROM calibration both boot a temporary RAM
// loader from the admission, so they must join the shared participants.
// Loader-target inventory does not re-enumerate and must stay out.
func TestUSBEnumerationBootromInventoryAndCalibrationTakeTheSharedHold(t *testing.T) {
	bootrom := func(t *testing.T, db *sql.Conn, targetID string) {
		t.Helper()
		if _, err := db.ExecContext(t.Context(), `UPDATE flash_targets SET document=json_set(document,
			'$.mode','bootrom','$.supported',json('true'),'$.preparable',json('true'),
			'$.profile.id','auto-spacemit-gpt-v1','$.profile.chip_family','k3',
			'$.profile.bootrom_identity',json('{"version-brom":"fixture"}')) WHERE id=?`, targetID); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("bootrom inventory", func(t *testing.T) {
		db, req := flashPrepareFixture(t)
		bootrom(t, db, req.TargetID)
		if _, err := flashPrepareJournal(t.Context(), db, req); err != nil {
			t.Fatal(err)
		}
		if got := enumerationHoldsOf(t, db, req.TaskID); len(got) != 1 || got[0] != usbEnumerationShared(req.TaskID) {
			t.Fatalf("inventory loader hold: %v", got)
		}
	})
	t.Run("loader inventory does not participate", func(t *testing.T) {
		db, req := flashPrepareFixture(t)
		if _, err := db.ExecContext(t.Context(),
			`UPDATE flash_targets SET document=json_set(document,'$.mode','loader') WHERE id=?`, req.TargetID); err != nil {
			t.Fatal(err)
		}
		if _, err := flashPrepareJournal(t.Context(), db, req); err != nil {
			t.Fatal(err)
		}
		if got := enumerationHoldsOf(t, db, req.TaskID); len(got) != 0 {
			t.Fatalf("loader inventory took a hold: %v", got)
		}
	})
	t.Run("bootrom calibration", func(t *testing.T) {
		db, req := flashStreamFixture(t)
		bootrom(t, db, req.TargetID)
		req.Action, req.RequestID = "calibrate-accept", "calibration-enumeration-fixture"
		req.Details = json.RawMessage(`{"system_storage":"nvme:0","measure_write":false,"forget":false}`)
		if _, err := flashPrepareJournal(t.Context(), db, req); err != nil {
			t.Fatal(err)
		}
		if got := enumerationHoldsOf(t, db, req.TaskID); len(got) != 1 || got[0] != usbEnumerationShared(req.TaskID) {
			t.Fatalf("calibration loader hold: %v", got)
		}
	})
	t.Run("exclusive identification blocks bootrom inventory and calibration", func(t *testing.T) {
		for _, kind := range []string{"inventory", "calibration"} {
			t.Run(kind, func(t *testing.T) {
				var db *sql.Conn
				var req flashPrepareRequest
				if kind == "inventory" {
					db, req = flashPrepareFixture(t)
					bootrom(t, db, req.TargetID)
				} else {
					db, req = flashStreamFixture(t)
					bootrom(t, db, req.TargetID)
					req.Action, req.RequestID = "calibrate-accept", "calibration-blocked-fixture"
					req.Details = json.RawMessage(`{"system_storage":"nvme:0","measure_write":false,"forget":false}`)
				}
				blocker := strings.Repeat("f", 24)
				enumerationFixtureTask(t, db, blocker, "hardware-enter-download", "running")
				if err := claimEnumeration(t, db, blocker, "", true); err != nil {
					t.Fatal(err)
				}
				_, err := flashPrepareJournal(t.Context(), db, req)
				checkEnumerationConflict(t, err, blocker)
				if got := enumerationHoldsOf(t, db, req.TaskID); len(got) != 0 {
					t.Fatalf("denied %s left a hold: %v", kind, got)
				}
			})
		}
	})
}

// A completed hardware-reset must not leave a hold that blocks the immediate
// release. A different task that observed the new enumeration can still block
// it; that blocker must be named in the 423.
func TestReleaseBoardLeaseAfterCompletedHardwareResetNamesTheBlocker(t *testing.T) {
	ctx := t.Context()
	conn, req := boardJournalFixture(t)
	req.Kind, req.USBPort = "hardware-reset", ""
	id, change := prepareControlTask(t, conn, req)
	for _, step := range [][3]string{
		{"issue", "", ""},
		{"update", mockControlAck, "acknowledged"},
		{"complete", mockControlComplete, ""},
	} {
		if changed, err := change(step[0], step[1], step[2]); err != nil || !changed {
			t.Fatalf("control transition %q not recorded: %t %v", step[0], changed, err)
		}
	}
	var state string
	var holds int
	if err := conn.QueryRowContext(ctx, `SELECT state,(SELECT count(*) FROM flash_resource_holds WHERE task_id=?) FROM tasks WHERE id=?`,
		id, id).Scan(&state, &holds); err != nil || state != "completed" || holds != 0 {
		t.Fatalf("completed hardware reset kept a hold: %s %d %v", state, holds, err)
	}
	release := boardLeaseRequest{Action: "release", Serial: req.Serial, Actor: req.Actor, ClientID: req.ClientID, Proof: req.Proof}
	if _, err := mutateBoardLease(ctx, conn, release); err != nil {
		t.Fatalf("release after a completed hardware reset was refused: %v", err)
	}

	// Another task observing the newly enumerated download device is the
	// blocker: its target is not yet bound to a serial, so the board cannot
	// rule out that the device belongs to it.
	claim, err := mutateBoardLease(ctx, conn, boardLeaseRequest{Action: "claim", Serial: req.Serial,
		ConnectionID: req.ConnectionID, Actor: req.Actor, ClientID: req.ClientID, TTL: 30})
	if err != nil || claim.ExecutionLease == nil {
		t.Fatalf("could not re-claim the lease: %+v %v", claim, err)
	}
	probe, target := strings.Repeat("d", 24), strings.Repeat("e", 24)
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{"INSERT INTO tasks(id,kind,actor,state,result) VALUES(?,'flash-inspect','web','running','{}')", []any{probe}},
		{"INSERT INTO flash_targets(id,serial) VALUES(?,NULL)", []any{target}},
		{"INSERT INTO task_flash_targets(task_id,target_id) VALUES(?,?)", []any{probe, target}},
		{"INSERT INTO flash_resource_holds VALUES(?,?,'active',0)", []any{"flash-target:" + target, probe}},
	} {
		if _, err := conn.ExecContext(ctx, statement.query, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
	release = boardLeaseRequest{Action: "release", Serial: req.Serial, Actor: req.Actor, ClientID: req.ClientID,
		Proof: claim.ExecutionLease}
	_, err = mutateBoardLease(ctx, conn, release)
	var conflict *resourceTaskConflict
	if !errors.As(err, &conflict) || conflict.Status != 423 || conflict.TaskID != probe ||
		conflict.Detail != "board operation or recovery hold is active" {
		t.Fatalf("release did not name the observing task: %+v %v", conflict, err)
	}
	if _, err := conn.ExecContext(ctx, "DELETE FROM flash_resource_holds WHERE task_id=?", probe); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, "UPDATE tasks SET state='interrupted' WHERE id=?", probe); err != nil {
		t.Fatal(err)
	}
	if _, err := mutateBoardLease(ctx, conn, release); err != nil {
		t.Fatalf("release did not recover after the blocker was cleared: %v", err)
	}
}

func TestUSBEnumerationFlashExecuteClaimsOnlyWhenThePlanResets(t *testing.T) {
	for _, reset := range []bool{false, true} {
		name := "without reset"
		if reset {
			name = "with reset"
		}
		t.Run(name, func(t *testing.T) {
			db, req, _ := flashExecuteFixture(t)
			var document string
			if err := db.QueryRowContext(t.Context(), "SELECT document FROM flash_plans WHERE id=?", req.PlanID).
				Scan(&document); err != nil {
				t.Fatal(err)
			}
			var plan map[string]any
			if err := json.Unmarshal([]byte(document), &plan); err != nil {
				t.Fatal(err)
			}
			intent, ok := plan["intent"].(map[string]any)
			if !ok {
				t.Fatalf("plan has no intent: %s", document)
			}
			intent["reset_after"] = reset
			raw, err := json.Marshal(plan)
			if err != nil {
				t.Fatal(err)
			}
			digest := sha256.Sum256(raw)
			req.PlanDigest = hex.EncodeToString(digest[:])
			if _, err := db.ExecContext(t.Context(), "UPDATE flash_plans SET document=?,digest=? WHERE id=?",
				string(raw), req.PlanDigest, req.PlanID); err != nil {
				t.Fatal(err)
			}
			req.Action = "execute-accept"
			if _, err := flashPrepareJournal(t.Context(), db, req); err != nil {
				t.Fatal(err)
			}
			got := enumerationHoldsOf(t, db, req.TaskID)
			if reset && (len(got) != 1 || got[0] != usbEnumerationShared(req.TaskID)) {
				t.Fatalf("reset plan did not take the shared hold: %v", got)
			}
			if !reset && len(got) != 0 {
				t.Fatalf("plain plan took an enumeration hold: %v", got)
			}
		})
	}
}

func TestRecoveryPlanAcceptsTheEnumerationHold(t *testing.T) {
	updated := 5.0
	snapshot := recoverySnapshot{
		Kind: "hardware-reset", State: "interrupted",
		Holds: []recoveryHold{
			{Resource: "board:fixture-board", State: "recovery"},
			{Resource: usbEnumerationExclusive, State: "recovery"},
		},
		Operation: &operationRecovery{Updated: updated, ExpectedUpdated: &updated, NeedsCleanup: true},
	}
	plan := planRecovery(snapshot)
	if plan.Action != "release" {
		t.Fatalf("enumeration hold made recovery unready: %+v", plan)
	}
	var found bool
	for _, resource := range plan.Resources {
		if resource == usbEnumerationExclusive {
			found = true
		}
	}
	if !found {
		t.Fatalf("recovery plan dropped the enumeration hold: %+v", plan)
	}
}

// A UART identification that resets its slot reads its own serial boot output,
// so it shares the lock with flashing instead of excluding every other board.
func TestUSBEnumerationUARTIdentificationWithResetSlotSharesTheLock(t *testing.T) {
	conn, _, change := pendingUARTIdentifyFixture(t, strings.Repeat("d", 64))
	if got := enumerationHoldsOf(t, conn, change.TaskID); len(got) != 1 ||
		got[0] != usbEnumerationShared(change.TaskID) {
		t.Fatalf("UART identification with a reset slot did not take the shared hold: %v", got)
	}
	// A slot identification still waits for it to finish.
	identify := strings.Repeat("f", 24)
	enumerationFixtureTask(t, conn, identify, "flash", "running")
	checkEnumerationConflict(t, claimEnumeration(t, conn, identify, "", true), change.TaskID)
	other := strings.Repeat("e", 24)
	enumerationFixtureTask(t, conn, other, "flash", "running")
	if err := claimEnumeration(t, conn, other, "", false); err != nil {
		t.Fatalf("a flash task on another board was blocked by UART identification: %v", err)
	}
}
