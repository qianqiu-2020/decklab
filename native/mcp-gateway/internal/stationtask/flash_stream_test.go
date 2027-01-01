//go:build decklab_registry_slice

package stationtask

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

const streamFixtureSource = "https://images.example.test/Buildroot-fixture.tar.gz"

func flashStreamFixture(t *testing.T) (*sql.Conn, flashPrepareRequest) {
	t.Helper()
	db, req := flashPrepareFixture(t)
	if _, err := db.ExecContext(t.Context(), `UPDATE flash_targets SET document=json_set(document,'$.mode','loader') WHERE id=?`, req.TargetID); err != nil {
		t.Fatal(err)
	}
	req.Action, req.RequestID = "stream-accept", "stream-fixture"
	req.BindingRevision, req.Selector = 1, `{"usb_address":7,"port_path":[1,2,3]}`
	req.Details = flashStreamFixtureOptions(streamFixtureSource, "nvme:0", "", "")
	return db, req
}

func flashStreamFixtureOptions(source, storage, checksum, original string) json.RawMessage {
	options, _ := json.Marshal(flashStreamOptions{Source: source, Checksum: checksum, Storage: storage,
		Media: []string{"system", "nor"}, Reset: true, Memory: 256 << 20, Verify: true, OriginalID: original})
	return options
}

func TestFlashStreamReadyTargetHoldsOriginalAttemptAndHistory(t *testing.T) {
	db, req := flashStreamFixture(t)
	ctx := t.Context()
	call := func(action string) flashPrepareReply {
		t.Helper()
		req.Action = action
		reply, err := flashPrepareJournal(ctx, db, req)
		if err != nil {
			t.Fatalf("%s: %v", action, err)
		}
		return reply
	}
	req.Details = flashStreamFixtureOptions(streamFixtureSource+"?key=example", "nvme:0", "", "")
	reply := call("stream-accept")
	if reply.TaskID == nil || *reply.TaskID != req.TaskID || reply.Replayed == nil || *reply.Replayed {
		t.Fatalf("incorrect admission: %+v", reply)
	}
	other := req
	other.TaskID, other.RequestID = strings.Repeat("d", 24), "another-stream-fixture"
	_, err := flashPrepareJournal(ctx, db, other)
	checkDesktopFailure(t, err, 423)
	other.RequestID = req.RequestID
	replayed, err := flashPrepareJournal(ctx, db, other)
	if err != nil || replayed.TaskID == nil || *replayed.TaskID != req.TaskID || replayed.Replayed == nil || !*replayed.Replayed {
		t.Fatalf("incorrect replay: %+v %v", replayed, err)
	}
	req.Result = json.RawMessage(`{"ok":true,"write_result":"completed","verify_result":"archive-sha256","archive_sha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","archive_bytes":80,"system_disk":"nvme:0",
		"media_written":{"system":{"target":"nvme:0","partition_table":"partition_universal.json"},
		"nor":{"target":"nor0","partition_table":"partition_4M.json","writes":[{"partition":"uboot","payload":"uboot.bin","extents":[{"offset":0,"size":100}]}]}},
		"payload_bytes":290,"nor_partitions":5,"device_timing":{"total_ns":100},"digest_checked":["rootfs.img"]}`)
	req.Action, req.Cleanup = "stream-finish", true
	_, err = flashPrepareJournal(ctx, db, req)
	checkManualRecoveryFailure(t, err, 409, flashStreamStale.Detail)
	call("stream-issue")
	_, err = flashPrepareJournal(ctx, db, req)
	checkManualRecoveryFailure(t, err, 409, flashStreamStale.Detail)
	req.Event = json.RawMessage(`{"event":"command","command":"UCmd:nvme write 140000000 0 100","status":"OKAY"}`)
	call("stream-event")
	req.Progress = json.RawMessage(`{"phase":"writing-nor","done":100,"total":100,"partition":"uboot",
		"stream":{"read":{"phase":"streaming-image","done":80,"total":80},
		"write":{"phase":"writing-nor","partition":"uboot","done":100,"total":100,"step_started_ms":42}}}`)
	call("stream-progress")
	incorrect := req
	incorrect.Action, incorrect.Result = "stream-finish", json.RawMessage(`{"ok":true,"write_result":"completed","system_disk":"usb:0"}`)
	_, err = flashPrepareJournal(ctx, db, incorrect)
	checkManualRecoveryFailure(t, err, 409, flashStreamStale.Detail)
	call("stream-finish")
	image, e := latestPlanImage(ctx, db, req.Serial)
	if e != nil || image == nil || image.TaskID != req.TaskID || image.SystemDisk != "nvme:0" || image.SHA256 != strings.Repeat("a", 64) || image.CaseID != "" || strings.ContainsAny(image.Name, "?/:") {
		t.Fatalf("did not bind stream by archive digest: %v %+v", e, image)
	}
	after := int64(0)
	read := ReadReceipt(ctx, db, ReceiptQuery{Actor: req.Actor, TaskID: &req.TaskID, TargetID: &req.TargetID, FlashEventsAfter: &after})
	if read.Status != 200 || read.Task == nil || read.Task.State != "completed" || string(read.Task.Outcome) != `"verified"` ||
		!strings.Contains(string(read.Task.Result), `"archive_bytes":80`) || !strings.Contains(string(read.Task.Progress), `"step_started_ms":42`) ||
		read.FlashEvents == nil || len(read.FlashEvents.Events) != 1 || !strings.Contains(string(read.Task.Flash), `"operation":"stream"`) {
		t.Fatalf("wrong persisted receipt: %+v", read)
	}
	var receipt struct {
		MediaWritten map[string]json.RawMessage `json:"media_written"`
	}
	if err := json.Unmarshal(read.Task.Result, &receipt); err != nil || len(receipt.MediaWritten) != 2 ||
		!strings.Contains(string(receipt.MediaWritten["system"]), `"target":"nvme:0"`) ||
		!strings.Contains(string(receipt.MediaWritten["nor"]), `"partition_table":"partition_4M.json"`) ||
		!strings.Contains(string(receipt.MediaWritten["nor"]), `"extents":[{"offset":0,"size":100}]`) {
		t.Fatalf("written media evidence was lost from the saved receipt: %s", read.Task.Result)
	}
	if reply := call("stream-match"); reply.TaskID == nil || *reply.TaskID != req.TaskID {
		t.Fatalf("request was not preserved: %+v", reply)
	}
	var holds int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM flash_resource_holds WHERE task_id=?", req.TaskID).Scan(&holds); err != nil || holds != 0 {
		t.Fatalf("completed stream retained %d holds: %v", holds, err)
	}
}

func TestFlashStreamLayoutOfferRequiresVerifiedNoWriteAndPinsRetryOptions(t *testing.T) {
	for _, writing := range []bool{false, true} {
		t.Run(fmt.Sprintf("write evidence=%t", writing), func(t *testing.T) {
			db, req := flashStreamFixture(t)
			ctx := t.Context()
			call := func(action string) error {
				t.Helper()
				req.Action = action
				_, err := flashPrepareJournal(ctx, db, req)
				return err
			}
			for _, action := range []string{"stream-accept", "stream-issue"} {
				if err := call(action); err != nil {
					t.Fatalf("%s: %v", action, err)
				}
			}
			if writing {
				req.Event = json.RawMessage(`{"event":"progress","phase":"writing-gpt","done":0,"total":10}`)
				if err := call("stream-event"); err != nil {
					t.Fatal(err)
				}
			}
			digest := strings.Repeat("9", 64)
			req.Cleanup, req.Error, req.FailureCode = true, "layout available: "+flashStreamLayoutError, flashStreamLayoutError
			req.Result = json.RawMessage(fmt.Sprintf(`{"builtin_layout":{"system_disk":"nvme:0",
				"choices":[{"family":"buildroot","name":"fixture.tar.gz","archive_sha256":%q}],"recommended_sha256":%q}}`, digest, digest))
			err := call("stream-finish")
			if writing {
				checkManualRecoveryFailure(t, err, 409, flashStreamStale.Detail)
				req.Result = json.RawMessage(`{"write_result":"not-started"}`)
				if err := call("stream-finish"); err != nil {
					t.Fatal(err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			var write string
			var choice bool
			if err := db.QueryRowContext(ctx, `SELECT json_extract(document,'$.write_result'),json_type(document,'$.builtin_layout') IS NOT NULL
				FROM flash_details WHERE task_id=?`, req.TaskID).Scan(&write, &choice); err != nil || choice == writing ||
				writing && write != "partial-or-unknown" || !writing && write != "not-started" {
				t.Fatalf("incorrect failure evidence %s %t %v", write, choice, err)
			}
			retry := req
			retry.Action, retry.TaskID, retry.RequestID = "stream-accept", strings.Repeat("d", 24), "layout-retry-fixture"
			retry.Details = flashStreamFixtureOptions(streamFixtureSource, "nvme:0", digest, req.TaskID)
			if writing {
				_, err := flashPrepareJournal(ctx, db, retry)
				checkManualRecoveryFailure(t, err, 409, flashStreamStale.Detail)
				return
			}
			for _, changed := range []json.RawMessage{
				flashStreamFixtureOptions(streamFixtureSource, "usb:0", digest, req.TaskID),
				flashStreamFixtureOptions(streamFixtureSource, "nvme:0", strings.Repeat("f", 64), req.TaskID),
				flashStreamFixtureOptions(streamFixtureSource+"?build=other", "nvme:0", digest, req.TaskID),
			} {
				altered := retry
				altered.Details = changed
				_, err := flashPrepareJournal(ctx, db, altered)
				checkManualRecoveryFailure(t, err, 409, flashStreamStale.Detail)
			}
			accepted, err := flashPrepareJournal(ctx, db, retry)
			if err != nil || accepted.TaskID == nil || *accepted.TaskID != retry.TaskID {
				t.Fatalf("exact layout retry not accepted: %+v %v", accepted, err)
			}
		})
	}
}

func TestFlashStreamRestartAndCancelFenceTheOriginalWrite(t *testing.T) {
	for _, scenario := range []string{"waiting", "cancel before write", "dispatch issued"} {
		t.Run(scenario, func(t *testing.T) {
			db, req := flashStreamFixture(t)
			ctx := t.Context()
			if _, err := flashPrepareJournal(ctx, db, req); err != nil {
				t.Fatal(err)
			}
			req.Action = "stream-issue"
			wantState, wantOutcome, wantWrite, wantHolds := "interrupted", "not-issued", "not-started", 0
			switch scenario {
			case "dispatch issued":
				if _, err := flashPrepareJournal(ctx, db, req); err != nil {
					t.Fatal(err)
				}
				wantOutcome, wantWrite, wantHolds = "unknown", "partial-or-unknown", 3
			case "cancel before write":
				if _, err := Schedule(ctx, db, QueueRequest{TaskID: req.TaskID, Requester: req.Actor, Operation: "cancel"}); err != nil {
					t.Fatal(err)
				}
				_, err := flashPrepareJournal(ctx, db, req)
				checkManualRecoveryFailure(t, err, 409, "task cancelled")
				req.Action, req.Cancelled, req.Cleanup, req.Error = "stream-finish", true, true, "task cancelled"
				if _, err := flashPrepareJournal(ctx, db, req); err != nil {
					t.Fatal(err)
				}
				wantState = "cancelled"
			}
			if scenario != "cancel before write" {
				if count, err := RecoverBoard(ctx, db); err != nil || count != 1 {
					t.Fatalf("restart: %d %v", count, err)
				}
			}
			var state, outcome, write string
			var holds int
			if err := db.QueryRowContext(ctx, `SELECT state,json_extract(result,'$._task_outcome'),json_extract(result,'$.write_result'),
				(SELECT count(*) FROM flash_resource_holds WHERE task_id=? AND state='recovery') FROM tasks WHERE id=?`, req.TaskID, req.TaskID).
				Scan(&state, &outcome, &write, &holds); err != nil || state != wantState || outcome != wantOutcome || write != wantWrite || holds != wantHolds {
				t.Fatalf("incorrect terminal evidence %s %s %s %d %v", state, outcome, write, holds, err)
			}
			if holds > 0 {
				req.Action, req.Attempt, req.Stopped, req.Reason = "stream-recover", req.TaskID, true, "confirmed stopped"
				if _, err := flashPrepareJournal(ctx, db, req); err != nil {
					t.Fatal(err)
				}
				if err := db.QueryRowContext(ctx, "SELECT count(*) FROM flash_resource_holds WHERE task_id=?", req.TaskID).Scan(&holds); err != nil || holds != 0 {
					t.Fatalf("manual recovery retained %d holds: %v", holds, err)
				}
			}
		})
	}
}
