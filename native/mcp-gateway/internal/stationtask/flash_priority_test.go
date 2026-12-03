//go:build decklab_registry_slice

package stationtask

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func flashPriorityCall(t *testing.T, db *sql.Conn, req flashPrepareRequest, action string) flashPrepareReply {
	t.Helper()
	req.Action = action
	result, err := flashPrepareJournal(t.Context(), db, req)
	if err != nil {
		t.Fatalf("%s: %v", action, err)
	}
	return result
}

func flashPriorityFixture(t *testing.T, prepared bool) (*sql.Conn, flashPrepareRequest) {
	t.Helper()
	db, read := flashPrepareFixture(t)
	mode, profile := "loader", `{"id":"auto-spacemit-gpt-v1","chip_family":"k3","ram_loader_protocol":"spacemit-ram-v1"}`
	read.Selector = `{"port_path":[1,2,3],"vendor_id":13852,"usb_address":7}`
	if prepared {
		mode, profile = "bootrom", `{"id":"auto-spacemit-gpt-v1","chip_family":"k3","bootrom_identity":{"version-brom":"fixture"}}`
	}
	if _, err := db.ExecContext(t.Context(), `UPDATE flash_targets SET
		document=json_set(document,'$.device',json(?),'$.mode',?,'$.profile',json(?)) WHERE id=?`,
		read.Selector, mode, profile, read.TargetID); err != nil {
		t.Fatal(err)
	}
	flashPriorityCall(t, db, read, "accept")
	flashPriorityCall(t, db, read, "issue")
	if prepared {
		read.Selector = `{"port_path":[1,2,3],"vendor_id":13852,"usb_address":8}`
		read.Generation = flashPriorityCall(t, db, read, "handoff").Generation
	}
	read.Cleanup = true
	read.Inventory = json.RawMessage(`{"read_only":true,"full_backup":false,"boot_priority_editable":true,
		"priority_source":"ram-policy","default_storage":"scsi:0","default_candidate":"scsi:0",
		"storages":[{"id":"scsi:0","size":1024},{"id":"nvme:0","size":8192},{"id":"nvme:1","size":0}]}`)
	flashPriorityCall(t, db, read, "finish")
	change := read
	change.ParentTaskID, change.TaskID = read.TaskID, strings.Repeat("d", 24)
	change.RequestID, change.InputDigest = "boot-priority-fixture", strings.Repeat("5", 64)
	change.Expected, change.Value, change.Cleanup, change.Inventory = "-", "SSD", false, nil
	change.Observation = json.RawMessage(fmt.Sprintf(`{"device":%s,"mode":"loader","supported":true,
		"profile":{"id":"auto-spacemit-gpt-v1","chip_family":"k3","ram_loader_protocol":"spacemit-ram-v1"},
		"identity":{"serialno":%q,"eeprom-serial":%q}}`, change.Selector, change.Serial, change.Serial))
	return db, change
}

func TestNativeBootPriorityBindsReviewedStorageAndWritesOnlyAfterVerifiedProbe(t *testing.T) {
	for _, prepared := range []bool{false, true} {
		t.Run(fmt.Sprintf("prepared=%t", prepared), func(t *testing.T) {
			db, req := flashPriorityFixture(t, prepared)
			ctx := t.Context()
			stale := req
			stale.Action, stale.Expected = "priority-accept", "UFS"
			_, err := flashPrepareJournal(ctx, db, stale)
			checkDesktopFailure(t, err, 409)
			initial := flashPriorityCall(t, db, req, "priority-accept")
			if initial.TaskID == nil || *initial.TaskID != req.TaskID || initial.Replayed == nil || *initial.Replayed {
				t.Fatal(initial)
			}
			snapshot := ReadReceipt(ctx, db, ReceiptQuery{Actor: req.Actor, TaskID: &req.TaskID})
			if snapshot.Task == nil || !strings.Contains(string(snapshot.Task.Flash), `"state":"running","verify_result":"not-started"`) {
				t.Fatal("missing boot priority change before dispatch")
			}
			stale = req
			stale.Action = "priority-issue"
			_, err = flashPrepareJournal(ctx, db, stale)
			checkDesktopFailure(t, err, 409)
			flashPriorityCall(t, db, req, "priority-check")
			stale.Observation = json.RawMessage(strings.ReplaceAll(string(req.Observation), "spacemit-ram-v1", "stock"))
			_, err = flashPrepareJournal(ctx, db, stale)
			checkDesktopFailure(t, err, 409)
			stale.Observation = json.RawMessage(strings.ReplaceAll(string(req.Observation), req.Serial, "another-board"))
			_, err = flashPrepareJournal(ctx, db, stale)
			checkDesktopFailure(t, err, 409)
			stale.Observation = json.RawMessage(strings.ReplaceAll(string(req.Observation), "[1,2,3]", "[3,2,1]"))
			_, err = flashPrepareJournal(ctx, db, stale)
			checkDesktopFailure(t, err, 409)
			issued := flashPriorityCall(t, db, req, "priority-issue")
			if issued.Generation != req.Generation || issued.Expected != "-" || issued.Value != "SSD" {
				t.Fatal(issued)
			}
			req.Action = "priority-issue"
			_, err = flashPrepareJournal(ctx, db, req)
			checkDesktopFailure(t, err, 409)
			if _, err := db.ExecContext(ctx, "UPDATE tasks SET cancel_requested=1 WHERE id=?", req.TaskID); err != nil {
				t.Fatal(err)
			}
			req.Cleanup = true
			req.Result = json.RawMessage(`{"ok":true,"priority_source":"eeprom:SSD","value":"SSD","verify_result":"verified","effective":"next-boot"}`)
			flashPriorityCall(t, db, req, "priority-finish")
			var state, partitionWrite, eepromWrite, defaultStorage, source string
			var holds int
			err = db.QueryRowContext(ctx, `SELECT t.state,json_extract(t.result,'$.write_result'),
				json_extract(t.result,'$.eeprom_write_result'),json_extract(t.result,'$.storage_inventory.default_storage'),
				json_extract(s.result,'$.storage_inventory.priority_source'),
				(SELECT count(*) FROM flash_resource_holds WHERE task_id=t.id)
				FROM tasks t,tasks s WHERE t.id=? AND s.id=?`, req.TaskID, req.ParentTaskID).
				Scan(&state, &partitionWrite, &eepromWrite, &defaultStorage, &source, &holds)
			if err != nil || state != "completed" || partitionWrite != "not-started" || eepromWrite != "verified" ||
				defaultStorage != "nvme:0" || source != "ram-policy" || holds != 0 {
				t.Fatalf("incorrect receipt: %s %s %s %s %s %d %v",
					state, partitionWrite, eepromWrite, defaultStorage, source, holds, err)
			}
			replayed := flashPriorityCall(t, db, req, "priority-accept")
			if replayed.TaskID == nil || *replayed.TaskID != req.TaskID || replayed.Replayed == nil || !*replayed.Replayed {
				t.Fatal(replayed)
			}
			req.TaskID, req.RequestID, req.Action = strings.Repeat("1", 24), "second-from-same-read", "priority-accept"
			_, err = flashPrepareJournal(ctx, db, req)
			checkDesktopFailure(t, err, 409)
		})
	}
}

func TestNativeBootPriorityRestartDoesNotReplayProbeOrWrite(t *testing.T) {
	for _, step := range []string{"pending", "probe", "issued", "failed-readback"} {
		t.Run(step, func(t *testing.T) {
			db, req := flashPriorityFixture(t, false)
			ctx := t.Context()
			held, stopped, expectedWrite := 0, true, "not-started"
			flashPriorityCall(t, db, req, "priority-accept")
			if step != "pending" {
				flashPriorityCall(t, db, req, "priority-check")
				held, stopped = 3, false
			}
			if step == "issued" || step == "failed-readback" {
				flashPriorityCall(t, db, req, "priority-issue")
				expectedWrite = "partial-or-unknown"
			}
			if step == "failed-readback" {
				req.Cleanup = true
				req.Result = json.RawMessage(`{"ok":true,"priority_source":"eeprom:MMC","value":"MMC","verify_result":"verified","effective":"next-boot"}`)
				flashPriorityCall(t, db, req, "priority-finish")
				stopped = true
			} else if count, err := RecoverBoard(ctx, db); err != nil || count != 1 {
				t.Fatalf("startup recovery: %d %v", count, err)
			}
			var actual int
			var cleanup bool
			var eepromWrite string
			err := db.QueryRowContext(ctx, `SELECT json_extract(t.result,'$.cleanup_confirmed'),
				json_extract(t.result,'$.eeprom_write_result'),
				(SELECT count(*) FROM flash_resource_holds WHERE task_id=t.id AND state='recovery')
				FROM tasks t WHERE id=?`, req.TaskID).Scan(&cleanup, &eepromWrite, &actual)
			if err != nil || actual != held || cleanup != stopped || eepromWrite != expectedWrite {
				t.Fatalf("incorrect recovery: %d %t %s %v", actual, cleanup, eepromWrite, err)
			}
			if held == 0 {
				return
			}
			req.Attempt, req.Stopped, req.Reason = req.TaskID, true, "confirmed original helper stopped"
			flashPriorityCall(t, db, req, "priority-recover")
			flashPriorityCall(t, db, req, "priority-recover")
			if step == "probe" {
				if _, err := mutateBoardLease(ctx, db, boardLeaseRequest{Action: "recover", Actor: "web",
					Serial: req.Serial, ExpectedGeneration: req.Proof.Generation, Stopped: true,
					Reason: "confirmed original owner stopped"}); err != nil {
					t.Fatal(err)
				}
				req.Proof = nil
			}
			req.TaskID, req.RequestID, req.Action = strings.Repeat("1", 24), "recover-and-submit", "priority-accept"
			_, err = flashPrepareJournal(ctx, db, req)
			if step == "probe" && err != nil {
				t.Fatalf("read-only interrupted check consumed the inventory: %v", err)
			}
			if step != "probe" {
				checkDesktopFailure(t, err, 409)
			}
		})
	}
}
