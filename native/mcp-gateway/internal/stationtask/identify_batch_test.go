//go:build decklab_registry_slice

package stationtask

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// identifyBatchFixture builds a database with all tables the batch path needs
// and returns a ready accept request. The fixture board already has an active
// execution lease from boardJournalFixture.
func identifyBatchFixture(t *testing.T) (*sql.Conn, identifyBatchRequest) {
	t.Helper()
	conn, board := boardJournalFixture(t)
	ctx := t.Context()
	for _, statement := range []string{
		"ALTER TABLE boards ADD COLUMN label TEXT",
		"ALTER TABLE boards ADD COLUMN info TEXT",
		"ALTER TABLE boards ADD COLUMN first_seen REAL",
		"ALTER TABLE boards ADD COLUMN last_seen REAL",
		"ALTER TABLE boards ADD COLUMN last_path TEXT",
		"ALTER TABLE boards ADD COLUMN last_dev TEXT",
		"ALTER TABLE connection_identities ADD COLUMN identified REAL",
		"ALTER TABLE flash_targets ADD COLUMN generation TEXT",
		"ALTER TABLE flash_targets ADD COLUMN document TEXT",
		"ALTER TABLE flash_targets ADD COLUMN seen REAL",
		"ALTER TABLE flash_targets ADD COLUMN present INTEGER",
		"ALTER TABLE task_flash_targets ADD COLUMN generation TEXT",
		"CREATE TABLE attachment_labels(port TEXT PRIMARY KEY,label TEXT)",
		"CREATE TABLE transfer_artifacts(id TEXT PRIMARY KEY,serial,task_id)",
		"ALTER TABLE identity_conflicts ADD COLUMN detected REAL",
		`CREATE TABLE fleet_claims(id TEXT PRIMARY KEY, serial TEXT NOT NULL, connection_id TEXT NOT NULL,
			actor TEXT NOT NULL, generation INTEGER NOT NULL)`,
	} {
		if _, err := conn.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	// ensurePortIntervals runs inside a Tx; use boardTransaction as a wrapper.
	_, err := boardTransaction(ctx, conn, func(tx *sql.Tx) (bool, error) {
		return false, ensurePortIntervals(ctx, tx)
	})
	if err != nil {
		t.Fatal(err)
	}
	req := identifyBatchRequest{
		Action:      "accept",
		Actor:       "web",
		ClientID:    board.ClientID,
		RequestID:   "batch-fixture-1",
		InputDigest: strings.Repeat("b", 64),
		Capacity:    &workerCapacity{Active: 0, Limit: 4},
		Controller:  "FixtureController",
		Slots: []identifyBatchSlotRequest{
			{Slot: 0, SlotDigest: strings.Repeat("0", 64), PriorSerial: ""},
			{Slot: 1, SlotDigest: strings.Repeat("1", 64), PriorSerial: board.Serial},
		},
	}
	return conn, req
}

// acceptAndClaimBatch accepts and claims the batch task, returning its ID.
func acceptAndClaimBatch(t *testing.T, conn *sql.Conn, req identifyBatchRequest) string {
	t.Helper()
	reply, err := identifyBatchJournal(t.Context(), conn, req)
	if err != nil || reply.TaskID == nil {
		t.Fatalf("batch accept: %+v %v", reply, err)
	}
	id := *reply.TaskID
	if changed, err := Schedule(t.Context(), conn, QueueRequest{TaskID: id, Operation: "claim", TracksOutcome: true}); err != nil || !changed {
		t.Fatalf("claim batch: %v", err)
	}
	return id
}

// setBatchState reads the running batch, calls modify, then saves.
func setBatchState(t *testing.T, conn *sql.Conn, id string, modify func(*identifyBatchTask)) {
	t.Helper()
	_, err := boardTransaction(t.Context(), conn, func(tx *sql.Tx) (bool, error) {
		task, err := readRunningIdentifyBatch(t.Context(), tx, id, true)
		if err != nil {
			return false, err
		}
		modify(&task)
		return true, saveIdentifyBatch(t.Context(), tx, &task, desktopJournalTime())
	})
	if err != nil {
		t.Fatalf("setBatchState: %v", err)
	}
}

func batchJournalOK(t *testing.T, conn *sql.Conn, req identifyBatchRequest) identifyBatchReply {
	t.Helper()
	reply, err := identifyBatchJournal(t.Context(), conn, req)
	if err != nil {
		t.Fatalf("batch journal %s: %v", req.Action, err)
	}
	return reply
}

func TestIdentifyBatchHistoryScope(t *testing.T) {
	conn, req := identifyBatchFixture(t)
	ctx := t.Context()
	id := acceptAndClaimBatch(t, conn, req)
	for i := 1; i <= 2; i++ {
		_, err := conn.ExecContext(ctx, `INSERT INTO tasks(id,kind,actor,client_id,state,progress,result,error,created,updated,cancel_requested)
			VALUES(?,?,'web','','completed','{}','{}','',?,?,0)`, fmt.Sprintf("%024x", i), controlDownloadKind, i, i)
		if err != nil {
			t.Fatal(err)
		}
	}
	check := func(hidden bool, offset int64, want string) {
		t.Helper()
		reply := ReadReceipt(ctx, conn, ReceiptQuery{Actor: "web", HideBatches: hidden, Limit: 1, Offset: offset})
		var row TaskReceipt
		if reply.Status != 200 || reply.Tasks == nil || len(*reply.Tasks) != 1 ||
			json.Unmarshal((*reply.Tasks)[0], &row) != nil || row.ID != want {
			t.Fatalf("hidden=%t offset=%d: got %+v, id=%s, want %s", hidden, offset, reply, row.ID, want)
		}
	}
	checkOne := func(task, request string, batch, events bool) {
		t.Helper()
		all := []ReceiptQuery{{TaskID: &task}, {RequestID: &request}}
		if events {
			var cursor int64
			all = append(all, ReceiptQuery{TaskID: &task, FlashEventsAfter: &cursor})
		}
		for i, query := range all {
			for _, hidden := range []bool{false, true} {
				query.Actor = "web"
				query.HideBatches = hidden
				reply := ReadReceipt(ctx, conn, query)
				if hidden && batch {
					if reply.Status != 404 || reply.Task != nil || reply.FlashEvents != nil {
						t.Errorf("batch %s query %d: restricted status=%d, want 404 without data", task, i, reply.Status)
					}
				} else if reply.Status != 200 || reply.Task == nil || reply.Task.ID != task || (i == 2 && reply.FlashEvents == nil) {
					t.Errorf("task %s query %d hidden=%t: status=%d, want matching receipt", task, i, hidden, reply.Status)
				}
			}
		}
	}
	check(false, 0, id)
	checkOne(id, req.RequestID, true, false)
	check(true, 0, fmt.Sprintf("%024x", 2))
	check(true, 1, fmt.Sprintf("%024x", 1))
	// The per-slot reader carries both the parent ID and the slot number.
	// An ordinary single-board reader also has a parent, but no slot suffix.
	batchExec(t, conn, "CREATE TABLE IF NOT EXISTS flash_events(task_id TEXT,cursor INTEGER,document TEXT,PRIMARY KEY(task_id,cursor))")
	for i, request := range []string{"identify-usb-" + fmt.Sprintf("%024x", 2), batchReaderRequest(id, 3)} {
		reader := fmt.Sprintf("%024x", i+10)
		parent := []string{fmt.Sprintf("%024x", 2), id}[i]
		batchExec(t, conn, "INSERT INTO tasks(id,kind,actor,client_id,state,progress,result,error,created,updated,cancel_requested) "+
			"VALUES(?,'flash-inspect','web','','completed','{}','{}','',?,?,0)", reader, 3+i, 3+i)
		batchExec(t, conn, "INSERT INTO flash_requests VALUES('web',?,?,?)", request, strings.Repeat("0", 64), reader)
		batchExec(t, conn, "INSERT INTO flash_details VALUES(?,?,0)", reader,
			fmt.Sprintf("{\"operation\":\"eeprom-read\",\"parent_task_id\":%q}", parent))
		checkOne(reader, request, i == 1, true)
	}
	check(true, 0, fmt.Sprintf("%024x", 10))
	check(true, 1, fmt.Sprintf("%024x", 2))
	// An interrupted batch can still be recognized by its stored plan alone.
	if _, err := conn.ExecContext(ctx, "UPDATE tasks SET result='{}',state='interrupted' WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	check(true, 0, fmt.Sprintf("%024x", 10))
	checkOne(id, req.RequestID, true, false)
}

func TestIdentifyBatchAdmissionAndReplay(t *testing.T) {
	conn, req := identifyBatchFixture(t)
	ctx := t.Context()

	reply, err := identifyBatchJournal(ctx, conn, req)
	if err != nil || reply.TaskID == nil || *reply.TaskID == "" {
		t.Fatalf("accept: %+v %v", reply, err)
	}
	id := *reply.TaskID
	if reply.Replayed != nil && *reply.Replayed {
		t.Fatal("first accept must not be replayed")
	}

	var kind, state string
	var connID sql.NullString
	err = conn.QueryRowContext(ctx, "SELECT kind,state FROM tasks WHERE id=?", id).Scan(&kind, &state)
	if err != nil || kind != controlDownloadKind || state != "queued" {
		t.Fatalf("tasks row: %s %s %v", kind, state, err)
	}
	err = conn.QueryRowContext(ctx, "SELECT connection_id FROM task_targets WHERE task_id=? AND serial=''", id).Scan(&connID)
	if err != nil || connID.String != id {
		t.Fatalf("task_targets connection_id must equal task ID: %s %v", connID.String, err)
	}
	var lockMode string
	err = conn.QueryRowContext(ctx, "SELECT mode FROM station_usb_enumeration WHERE task_id=?", id).Scan(&lockMode)
	if err != nil || lockMode != "exclusive" {
		t.Fatalf("exclusive lock: %s %v", lockMode, err)
	}

	replay, err := identifyBatchJournal(ctx, conn, req)
	if err != nil || replay.TaskID == nil || *replay.TaskID != id || replay.Replayed == nil || !*replay.Replayed {
		t.Fatalf("replay must return original task: %+v %v", replay, err)
	}
	req.InputDigest = strings.Repeat("c", 64)
	_, err = identifyBatchJournal(ctx, conn, req)
	checkDesktopFailure(t, err, 409)

	// A second batch is held off by the exclusive enumeration lock.
	req.RequestID, req.InputDigest = "batch-fixture-2", strings.Repeat("b", 64)
	_, err = identifyBatchJournal(ctx, conn, req)
	var blocking *resourceTaskConflict
	if !errors.As(err, &blocking) || blocking.Status != 423 || blocking.TaskID != id {
		t.Fatalf("second batch must report the first: %v", err)
	}

	invalid := []struct {
		name   string
		change func(*identifyBatchRequest)
		status int
	}{
		{"agent actor", func(r *identifyBatchRequest) { r.Actor = "shared-agent/" + strings.Repeat("a", 16) }, 403},
		{"no slots", func(r *identifyBatchRequest) { r.Slots = nil }, 400},
		{"too many slots", func(r *identifyBatchRequest) {
			r.Slots = nil
			for i := 0; i < 5; i++ {
				r.Slots = append(r.Slots, identifyBatchSlotRequest{Slot: i % 4, SlotDigest: strings.Repeat(fmt.Sprint(i), 64)})
			}
		}, 400},
		{"duplicate slot", func(r *identifyBatchRequest) { r.Slots[1].Slot = r.Slots[0].Slot }, 400},
		{"duplicate digest", func(r *identifyBatchRequest) { r.Slots[1].SlotDigest = r.Slots[0].SlotDigest }, 400},
		{"slot out of range", func(r *identifyBatchRequest) { r.Slots[0].Slot = 4 }, 400},
		{"bad controller", func(r *identifyBatchRequest) { r.Controller = "bad controller/../x" }, 400},
		{"missing capacity", func(r *identifyBatchRequest) { r.Capacity = nil }, 400},
		{"worker busy", func(r *identifyBatchRequest) { r.Capacity = &workerCapacity{Active: 4, Limit: 4} }, 429},
		{"worker stopping", func(r *identifyBatchRequest) { r.Capacity = &workerCapacity{Limit: 4, Closing: true} }, 503},
	}
	for _, test := range invalid {
		bad := req
		bad.Slots = append([]identifyBatchSlotRequest(nil), req.Slots...)
		bad.RequestID = "batch-invalid"
		test.change(&bad)
		_, err := identifyBatchJournal(ctx, conn, bad)
		checkDesktopFailure(t, err, test.status)
	}
	var tasks int
	if err := conn.QueryRowContext(ctx, "SELECT count(*) FROM tasks").Scan(&tasks); err != nil || tasks != 1 {
		t.Fatalf("refused admissions must not create tasks: %d %v", tasks, err)
	}
}

// batchProbeSpec drives one slot through pass 1.
type batchProbeSpec struct {
	slot           int
	target, reader string
	serial, echo   string
	port           int
}

func (p batchProbeSpec) selector() string {
	return fmt.Sprintf(`{"port_path":[1,4,%d],"usb_address":%d,"vendor_id":13852}`, p.port, 10+p.port)
}

func batchGeneration(port int) string {
	return strings.Repeat(fmt.Sprint(port%10), 24)
}

func probeBatchSlot(t *testing.T, conn *sql.Conn, id, client string, p batchProbeSpec) identifyBatchReceipt {
	t.Helper()
	ctx := t.Context()
	reply := batchJournalOK(t, conn, identifyBatchRequest{Action: "prepare-slot", Actor: "web", TaskID: id, Slot: p.slot})
	if reply.Proceed == nil || !*reply.Proceed {
		t.Fatalf("slot %d was not prepared: %+v", p.slot, reply.Receipt)
	}
	for _, result := range []string{"issued", "acknowledged"} {
		batchJournalOK(t, conn, identifyBatchRequest{Action: "controller", Actor: "web", TaskID: id, Slot: p.slot, Result: result})
	}
	generation := batchGeneration(p.port)
	document := fmt.Sprintf(`{"device":%s,"endpoint":"1.4.%d"}`, p.selector(), p.port)
	now := desktopJournalTime()
	if _, err := conn.ExecContext(ctx, `INSERT INTO flash_targets(id,serial,generation,document,seen,present) VALUES(?,NULL,?,?,?,1)`,
		p.target, generation, document, now); err != nil {
		t.Fatal(err)
	}
	reader := flashPrepareRequest{Action: "accept", Actor: "web", ClientID: client, TaskID: p.reader,
		TargetID: p.target, Generation: generation, RequestID: batchReaderRequest(id, p.slot),
		InputDigest: strings.Repeat("e", 64), Selector: p.selector(), ParentTaskID: id, EEPROMOperation: flashEEPROMRead}
	flashEEPROMCall(t, conn, reader, "accept")
	issue := flashPrepareRequest{Actor: "web", TaskID: p.reader, Generation: generation}
	flashEEPROMCall(t, conn, issue, "issue")
	finish := flashPrepareRequest{Actor: "web", TaskID: p.reader, Generation: generation, Cleanup: true,
		Result: json.RawMessage(fmt.Sprintf(`{"ok":true,"serial":%q,"mac":"02:11:22:33:44:%02d","digest":%q}`,
			p.serial, p.port, strings.Repeat("a", 64))),
		Observation: json.RawMessage(fmt.Sprintf(`{"connection_id":%q,"serial":%q,"device":%s}`,
			p.echo, p.serial, p.selector()))}
	flashEEPROMCall(t, conn, finish, "finish")
	e := identityEvidence()
	e.AnyUART, e.UART, e.Identity.Serial, e.Binding = true, nil, p.serial, nil
	e.Echo.Consoles[0].ConnectionID = p.echo
	first, err := classifyWiringDiagnosis(e)
	if err != nil || first.Code != "unknown" || first.Checks[len(first.Checks)-1].Status != "pending" {
		t.Fatalf("probed diagnosis: %+v %v", first, err)
	}
	raw, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	done := batchJournalOK(t, conn, identifyBatchRequest{Action: "finish-slot", Actor: "web", TaskID: id, Slot: p.slot,
		Status: "probed", Diagnosis: raw})
	if done.Receipt == nil {
		t.Fatalf("finish-slot returned no receipt for slot %d", p.slot)
	}
	return *done.Receipt
}

func batchCountRows(t *testing.T, conn *sql.Conn, query string, args ...any) int {
	t.Helper()
	var count int
	if err := conn.QueryRowContext(t.Context(), query, args...).Scan(&count); err != nil {
		t.Fatalf("batchCountRows %s: %v", query, err)
	}
	return count
}

func readBatchResult(t *testing.T, conn *sql.Conn, id string) (string, identifyBatchResult) {
	t.Helper()
	var state, raw string
	if err := conn.QueryRowContext(t.Context(), "SELECT state,result FROM tasks WHERE id=?", id).Scan(&state, &raw); err != nil {
		t.Fatal(err)
	}
	var result identifyBatchResult
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatalf("result parse: %s %v", raw, err)
	}
	return state, result
}

func releaseFixtureLease(t *testing.T, conn *sql.Conn) {
	t.Helper()
	if _, err := conn.ExecContext(t.Context(), "UPDATE board_input_owners SET state='released'"); err != nil {
		t.Fatal(err)
	}
}

const batchEchoA = "a1a1a1a1a1a1a1a1a1a1a1a1"
const batchEchoB = "b2b2b2b2b2b2b2b2b2b2b2b2"
const batchPending = "c3c3c3c3c3c3c3c3c3c3c3c3"
const batchPortPath = "/dev/serial/by-path/fixture-port-0"

func twoSlotProbes() []batchProbeSpec {
	return []batchProbeSpec{
		{slot: 0, target: strings.Repeat("7", 24), reader: strings.Repeat("5", 24),
			serial: "SN-EXAMPLE-1", echo: batchEchoA, port: 1},
		{slot: 1, target: strings.Repeat("8", 24), reader: strings.Repeat("6", 24),
			serial: "SN-EXAMPLE-2", echo: batchEchoB, port: 2},
	}
}

func TestIdentifyBatchAllowAgentDefaultsToTrue(t *testing.T) {
	yes, no := true, false
	for _, test := range []struct {
		name  string
		value *bool
		want  bool
	}{
		{name: "omitted", want: true},
		{name: "explicit no", value: &no, want: false},
		{name: "explicit yes", value: &yes, want: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			conn, req := identifyBatchFixture(t)
			req.AllowAgent = test.value
			id := acceptAndClaimBatch(t, conn, req)
			_, result := readBatchResult(t, conn, id)
			if result.AllowAgent != test.want {
				t.Fatalf("allow_agent = %t, want %t", result.AllowAgent, test.want)
			}
		})
	}
}

func TestIdentifyBatchPassOneWritesNoIdentity(t *testing.T) {
	conn, req := identifyBatchFixture(t)
	releaseFixtureLease(t, conn)
	id := acceptAndClaimBatch(t, conn, req)
	beforeIdents := batchCountRows(t, conn, "SELECT count(*) FROM connection_identities")
	for _, probe := range twoSlotProbes() {
		receipt := probeBatchSlot(t, conn, id, req.ClientID, probe)
		if receipt.Status != "probed" || receipt.Serial != probe.serial || receipt.UARTConnection != probe.echo ||
			receipt.IdentityTaskID != probe.reader || receipt.USB == nil || receipt.USB.TargetID != probe.target {
			t.Fatalf("slot %d unexpected receipt: %+v", probe.slot, receipt)
		}
		// Slot holds are released when the slot finishes.
		if batchCountRows(t, conn, "SELECT count(*) FROM flash_resource_holds WHERE task_id=?", id) != 0 {
			t.Fatal("finished slot still holds resources on the batch task")
		}
	}
	if batchCountRows(t, conn, "SELECT count(*) FROM boards WHERE serial LIKE 'SN-EXAMPLE-%'") != 0 ||
		batchCountRows(t, conn, "SELECT count(*) FROM connection_identities") != beforeIdents ||
		batchCountRows(t, conn, "SELECT count(*) FROM port_intervals") != 0 ||
		batchCountRows(t, conn, "SELECT count(*) FROM flash_targets WHERE serial IS NOT NULL") != 0 ||
		batchCountRows(t, conn, "SELECT count(*) FROM task_board_targets WHERE task_id=?", id) != 0 {
		t.Fatal("pass 1 wrote identity data before commit")
	}
	if batchCountRows(t, conn, "SELECT count(*) FROM station_usb_enumeration WHERE task_id=? AND mode='exclusive'", id) != 1 {
		t.Fatal("exclusive lock was lost during pass 1")
	}
}

func TestIdentifyBatchExclusiveLockBlocksSharedParticipants(t *testing.T) {
	conn, req := identifyBatchFixture(t)
	ctx := t.Context()
	releaseFixtureLease(t, conn)
	id := acceptAndClaimBatch(t, conn, req)
	probe := batchProbeSpec{slot: 0, target: strings.Repeat("7", 24), reader: strings.Repeat("5", 24),
		serial: "SN-PROBE", echo: batchEchoA, port: 1}

	// Every shared participant calls claimUSBEnumeration in shared mode; it must name the batch.
	claimShared := func(taskID string) error {
		_, err := boardTransaction(ctx, conn, func(tx *sql.Tx) (bool, error) {
			return true, claimUSBEnumeration(ctx, tx, taskID, "", false, desktopJournalTime())
		})
		return err
	}
	err := claimShared(strings.Repeat("9", 24))
	var conflict *resourceTaskConflict
	if !errors.As(err, &conflict) || conflict.Status != 423 || conflict.TaskID != id {
		t.Fatalf("shared participant must be blocked by batch exclusive: %v", err)
	}
	// A child naming another parent stays blocked by the batch.
	_, err = boardTransaction(ctx, conn, func(tx *sql.Tx) (bool, error) {
		return true, requireUSBEnumerationIdle(ctx, tx, strings.Repeat("9", 24), strings.Repeat("4", 24), false)
	})
	if !errors.As(err, &conflict) || conflict.TaskID != id {
		t.Fatalf("child of another parent must be blocked: %v", err)
	}

	// The batch's own child is passed through despite the exclusive lock, but
	// only with the request ID the batch expects for the current slot.
	batchJournalOK(t, conn, identifyBatchRequest{Action: "prepare-slot", Actor: "web", TaskID: id, Slot: 0})
	for _, result := range []string{"issued", "acknowledged"} {
		batchJournalOK(t, conn, identifyBatchRequest{Action: "controller", Actor: "web", TaskID: id, Slot: 0, Result: result})
	}
	generation := batchGeneration(probe.port)
	document := fmt.Sprintf(`{"device":%s,"endpoint":"1.4.%d"}`, probe.selector(), probe.port)
	if _, err := conn.ExecContext(ctx, `INSERT INTO flash_targets(id,serial,generation,document,seen,present) VALUES(?,NULL,?,?,?,1)`,
		probe.target, generation, document, desktopJournalTime()); err != nil {
		t.Fatal(err)
	}
	child := flashPrepareRequest{Action: "accept", Actor: "web", ClientID: req.ClientID,
		TaskID: probe.reader, TargetID: probe.target, Generation: generation,
		RequestID: "identify-usb-wrong", InputDigest: strings.Repeat("e", 64),
		Selector: probe.selector(), ParentTaskID: id, EEPROMOperation: flashEEPROMRead}
	_, err = flashEEPROMJournal(ctx, conn, child)
	checkDesktopFailure(t, err, 409)
	child.RequestID = batchReaderRequest(id, 0)
	if _, err := flashEEPROMJournal(ctx, conn, child); err != nil {
		t.Fatalf("batch EEPROM child must be let through the exclusive lock: %v", err)
	}
	if batchCountRows(t, conn, "SELECT count(*) FROM station_usb_enumeration") != 1 {
		t.Fatal("the child must not take its own enumeration hold")
	}
}

func TestIdentifyBatchWaitsForSharedParticipant(t *testing.T) {
	conn, req := identifyBatchFixture(t)
	ctx := t.Context()
	shared := strings.Repeat("9", 24)
	if _, err := boardTransaction(ctx, conn, func(tx *sql.Tx) (bool, error) {
		return true, claimUSBEnumeration(ctx, tx, shared, "", false, desktopJournalTime())
	}); err != nil {
		t.Fatal(err)
	}
	_, err := identifyBatchJournal(ctx, conn, req)
	var conflict *resourceTaskConflict
	if !errors.As(err, &conflict) || conflict.Status != 423 || conflict.TaskID != shared {
		t.Fatalf("batch must wait for a shared participant: %v", err)
	}
	if batchCountRows(t, conn, "SELECT count(*) FROM tasks") != 0 {
		t.Fatal("refused batch left a task row")
	}
}

func TestIdentifyBatchBusyOriginalBoardSkipped(t *testing.T) {
	conn, req := identifyBatchFixture(t)
	ctx := t.Context()
	// boardJournalFixture has an active lease on mock-board, which is PriorSerial of slot 1.
	// Slot 1 must be skipped; slot 0 (no prior) must proceed.
	id := acceptAndClaimBatch(t, conn, req)

	reply0 := batchJournalOK(t, conn, identifyBatchRequest{Action: "prepare-slot", Actor: "web", TaskID: id, Slot: 0})
	if reply0.Proceed == nil || !*reply0.Proceed {
		t.Fatalf("slot 0 (no prior) should proceed: %+v", reply0)
	}
	// Finish slot 0 cleanly so we can check slot 1.
	batchJournalOK(t, conn, identifyBatchRequest{Action: "controller", Actor: "web", TaskID: id, Slot: 0, Result: "acknowledged"})
	batchJournalOK(t, conn, identifyBatchRequest{Action: "finish-slot", Actor: "web", TaskID: id, Slot: 0, Status: "failed", Code: "no-echo"})

	reply1 := batchJournalOK(t, conn, identifyBatchRequest{Action: "prepare-slot", Actor: "web", TaskID: id, Slot: 1})
	if reply1.Proceed == nil || *reply1.Proceed || reply1.Receipt == nil ||
		reply1.Receipt.Status != "skipped" || reply1.Receipt.Code != "prior-board-busy" {
		t.Fatalf("slot 1 with active lease should be skipped: %+v", reply1)
	}
	_ = ctx
}

func TestIdentifyBatchDuplicateSerialsMarkedConflict(t *testing.T) {
	conn, req := identifyBatchFixture(t)
	releaseFixtureLease(t, conn)
	id := acceptAndClaimBatch(t, conn, req)
	probes := twoSlotProbes()
	probes[1].serial = probes[0].serial // Both report SN-EXAMPLE-1
	for _, probe := range probes {
		probeBatchSlot(t, conn, id, req.ClientID, probe)
	}
	commit := batchJournalOK(t, conn, identifyBatchRequest{Action: "commit", Actor: "web", TaskID: id})
	if len(commit.Conflicts) != 1 || commit.Conflicts[0] != probes[0].serial {
		t.Fatalf("commit must report duplicate serial: %v", commit.Conflicts)
	}
	if batchCountRows(t, conn, "SELECT count(*) FROM identity_conflicts WHERE serial=?", probes[0].serial) != 1 {
		t.Fatal("commit must insert identity_conflicts row")
	}
	state, result := readBatchResult(t, conn, id)
	if state != "running" || len(result.Slots) != 2 {
		t.Fatalf("unexpected state after commit: %s %d slots", state, len(result.Slots))
	}
	for _, receipt := range result.Slots {
		if receipt.Status != "conflict" || receipt.Code != "duplicate-serial-in-batch" {
			t.Fatalf("duplicate slot must be marked conflict: %+v", receipt)
		}
	}
}

func TestIdentifyBatchBindRefusesChangedConsole(t *testing.T) {
	t.Run("console absent from live list", func(t *testing.T) {
		conn, req := identifyBatchFixture(t)
		ctx := t.Context()
		releaseFixtureLease(t, conn)
		id := acceptAndClaimBatch(t, conn, req)
		probe := twoSlotProbes()[0]
		probeBatchSlot(t, conn, id, req.ClientID, probe)
		batchJournalOK(t, conn, identifyBatchRequest{Action: "commit", Actor: "web", TaskID: id})
		bind := identifyBatchRequest{Action: "bind-slot", Actor: "web", TaskID: id, Slot: 0,
			LiveConsoles: []string{}, Path: batchPortPath, Device: "/dev/fixture-uart-0",
			PortAlias: "PORT_A", Pending: batchPending}
		reply, err := identifyBatchJournal(ctx, conn, bind)
		if err != nil || reply.Receipt == nil || reply.Receipt.Status != "failed" || reply.Receipt.Code != "console-changed" {
			t.Fatalf("bind without live echo must fail console-changed: %+v %v", reply, err)
		}
	})
	t.Run("bind succeeds with live echo", func(t *testing.T) {
		conn, req := identifyBatchFixture(t)
		ctx := t.Context()
		releaseFixtureLease(t, conn)
		id := acceptAndClaimBatch(t, conn, req)
		probe := twoSlotProbes()[0]
		probeBatchSlot(t, conn, id, req.ClientID, probe)
		batchJournalOK(t, conn, identifyBatchRequest{Action: "commit", Actor: "web", TaskID: id})
		bind := identifyBatchRequest{Action: "bind-slot", Actor: "web", TaskID: id, Slot: 0,
			LiveConsoles: []string{probe.echo}, Path: batchPortPath, Device: "/dev/fixture-uart-0",
			PortAlias: "PORT_A", Pending: batchPending}
		reply := batchJournalOK(t, conn, bind)
		if reply.Receipt == nil || reply.Receipt.Status != "bound" || reply.Receipt.SlotBinding == nil ||
			reply.Receipt.SlotBinding.State != "pending-save" {
			t.Fatalf("bind with live echo must succeed: %+v", reply)
		}
		if batchCountRows(t, conn, "SELECT count(*) FROM boards WHERE serial=?", probe.serial) != 1 ||
			batchCountRows(t, conn, "SELECT count(*) FROM connection_identities WHERE serial=? AND connection_id=?",
				probe.serial, probe.echo) != 1 ||
			batchCountRows(t, conn, "SELECT count(*) FROM port_intervals WHERE serial=? AND source='batch-identify'",
				probe.serial) != 1 {
			t.Fatal("bind must write boards, connection_identities and port_intervals")
		}
		_ = ctx
	})
}

func TestIdentifyBatchCheckControlWiringIgnoreTaskID(t *testing.T) {
	conn, req := identifyBatchFixture(t)
	ctx := t.Context()
	releaseFixtureLease(t, conn)
	id := acceptAndClaimBatch(t, conn, req)
	probes := twoSlotProbes()
	probeBatchSlot(t, conn, id, req.ClientID, probes[0])
	batchJournalOK(t, conn, identifyBatchRequest{Action: "commit", Actor: "web", TaskID: id})
	bind := identifyBatchRequest{Action: "bind-slot", Actor: "web", TaskID: id, Slot: 0,
		LiveConsoles: []string{probes[0].echo}, Path: batchPortPath,
		Device: "/dev/fixture-uart-0", Pending: batchPending}
	batchJournalOK(t, conn, bind)

	// The bound board stays a target of the running batch until it ends, so
	// a wiring change for that board is refused unless the batch saves it.
	target := map[string]bool{probes[0].serial: true}
	err := checkControlWiring(ctx, conn, target, nil, "")
	checkDesktopFailure(t, err, 423)
	if err := checkControlWiring(ctx, conn, target, nil, id); err != nil {
		t.Fatalf("wiring check must ignore the batch's own board target: %v", err)
	}
	checkDesktopFailure(t, checkControlWiring(ctx, conn, target, nil, "not-a-task"), 400)
	checkDesktopFailure(t, checkControlWiring(ctx, conn, target, nil, strings.Repeat("4", 24)), 409)

	// Another task's hold still blocks even with ignore_task_id.
	if _, err := conn.ExecContext(ctx, "INSERT INTO tasks(id,kind,state) VALUES('other','file-transfer','running')"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, "INSERT INTO flash_resource_holds VALUES(?,'other','active',1)",
		"control-slot:"+req.Slots[1].SlotDigest); err != nil {
		t.Fatal(err)
	}
	err = checkControlWiring(ctx, conn, map[string]bool{}, []string{req.Slots[1].SlotDigest}, id)
	checkDesktopFailure(t, err, 423)

	// After the batch ends the ignore ID is refused and the board is free.
	batchJournalOK(t, conn, identifyBatchRequest{Action: "complete", Actor: "web", TaskID: id})
	checkDesktopFailure(t, checkControlWiring(ctx, conn, target, nil, id), 409)
	if err := checkControlWiring(ctx, conn, target, nil, ""); err != nil {
		t.Fatalf("finished batch must not block wiring: %v", err)
	}
}

func TestIdentifyBatchSlotHoldIgnoredOnlyForOwnBatch(t *testing.T) {
	conn, req := identifyBatchFixture(t)
	ctx := t.Context()
	releaseFixtureLease(t, conn)
	id := acceptAndClaimBatch(t, conn, req)
	batchJournalOK(t, conn, identifyBatchRequest{Action: "prepare-slot", Actor: "web", TaskID: id, Slot: 0})
	slots := []string{req.Slots[0].SlotDigest}
	checkDesktopFailure(t, checkControlWiring(ctx, conn, map[string]bool{}, slots, ""), 423)
	if err := checkControlWiring(ctx, conn, map[string]bool{}, slots, id); err != nil {
		t.Fatalf("batch must be able to save its own slot: %v", err)
	}
}

// runFullBatch runs both passes for the given probes and returns the finished task ID.
func runFullBatch(t *testing.T, conn *sql.Conn, req identifyBatchRequest, probes []batchProbeSpec) string {
	t.Helper()
	id := acceptAndClaimBatch(t, conn, req)
	for _, probe := range probes {
		probeBatchSlot(t, conn, id, req.ClientID, probe)
	}
	batchJournalOK(t, conn, identifyBatchRequest{Action: "commit", Actor: "web", TaskID: id})
	for _, probe := range probes {
		batchJournalOK(t, conn, identifyBatchRequest{Action: "bind-slot", Actor: "web", TaskID: id, Slot: probe.slot,
			LiveConsoles: []string{probe.echo}, Path: batchPortPath, Device: "/dev/fixture-uart-0",
			PortAlias: "PORT_A", Pending: batchPending})
	}
	batchJournalOK(t, conn, identifyBatchRequest{Action: "complete", Actor: "web", TaskID: id})
	return id
}

const batchOldSerial = "SN-EXAMPLE-OLD"
const batchOldTarget = "dddddddddddddddddddddddd"

// seedPreviousBoard places board A on the echo console: a board record with a
// label and serial source, the console identity, an open port interval and an
// idle USB target that belongs to A.
func seedPreviousBoard(t *testing.T, conn *sql.Conn, echo string) {
	t.Helper()
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO boards(serial,label,info,first_seen,last_seen,last_path,last_dev) VALUES(?,?,?,1,1,?,?)`,
			[]any{batchOldSerial, "Bench-A", `{"serial":"SN-EXAMPLE-OLD","serial_source":"usb-link","owner_note":"keep"}`,
				batchPortPath, "/dev/fixture-uart-0"}},
		{"INSERT INTO connection_identities(connection_id,serial,identified) VALUES(?,?,1)", []any{echo, batchOldSerial}},
		{`INSERT INTO port_intervals(port,alias,serial,connection_id,from_ts,to_ts,source) VALUES(?,?,?,?,1,NULL,'bind')`,
			[]any{batchPortPath, "PORT_A", batchOldSerial, echo}},
		{`INSERT INTO flash_targets(id,serial,generation,document,seen,present) VALUES(?,?,?,?,1,1)`,
			[]any{batchOldTarget, batchOldSerial, strings.Repeat("e", 24),
				`{"device":{"port_path":[1,5,1],"usb_address":20,"vendor_id":13852},"endpoint":"1.5.1"}`}},
	} {
		if _, err := conn.ExecContext(t.Context(), statement.query, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
}

// probeOneSlotForBind runs pass 1 on slot 0 only and commits.
func probeOneSlotForBind(t *testing.T, conn *sql.Conn, req identifyBatchRequest, probe batchProbeSpec) string {
	t.Helper()
	req.Slots = req.Slots[:1]
	id := acceptAndClaimBatch(t, conn, req)
	probeBatchSlot(t, conn, id, req.ClientID, probe)
	batchJournalOK(t, conn, identifyBatchRequest{Action: "commit", Actor: "web", TaskID: id})
	return id
}

func batchBindRequest(id string, probe batchProbeSpec, live []string, pending string) identifyBatchRequest {
	return identifyBatchRequest{Action: "bind-slot", Actor: "web", TaskID: id, Slot: probe.slot, LiveConsoles: live,
		Path: batchPortPath, Device: "/dev/fixture-uart-0", PortAlias: "PORT_A", Pending: pending}
}

func TestIdentifyBatchRotationReplacesPreviousBoard(t *testing.T) {
	conn, req := identifyBatchFixture(t)
	ctx := t.Context()
	releaseFixtureLease(t, conn)
	// Rotation may retire only the slot's own previous board.
	req.Slots[0].PriorSerial = batchOldSerial
	seedPreviousBoard(t, conn, batchEchoA)
	probe := twoSlotProbes()[0]
	id := probeOneSlotForBind(t, conn, req, probe)

	reply := batchJournalOK(t, conn, batchBindRequest(id, probe, []string{batchEchoA}, batchPending))
	receipt := reply.Receipt
	if receipt == nil || receipt.Status != "rotated" || receipt.Rotation == nil || !receipt.Rotation.Applied ||
		receipt.Rotation.PreviousSerial != batchOldSerial || receipt.Rotation.PreviousSource != "usb-link" ||
		!receipt.Rotation.ConnectionRetired || receipt.Rotation.USBForgotten != 1 ||
		receipt.Identity == nil || receipt.Identity.ConnectionID != batchPending || receipt.Identity.Serial != probe.serial ||
		receipt.USB == nil || !receipt.USB.Linked || receipt.SlotBinding == nil || receipt.SlotBinding.State != "pending-save" {
		t.Fatalf("unexpected rotation receipt: %+v", reply.Receipt)
	}

	// A's port interval is closed; B's is open with source batch-identify.
	if batchCountRows(t, conn, "SELECT count(*) FROM port_intervals WHERE serial=? AND to_ts IS NULL", batchOldSerial) != 0 ||
		batchCountRows(t, conn, "SELECT count(*) FROM port_intervals WHERE serial=? AND to_ts IS NOT NULL", batchOldSerial) != 1 {
		t.Fatal("rotation must close the previous board's port interval")
	}
	if batchCountRows(t, conn, `SELECT count(*) FROM port_intervals WHERE serial=? AND port=? AND to_ts IS NULL
		AND source='batch-identify' AND connection_id=?`, probe.serial, batchPortPath, batchPending) != 1 {
		t.Fatal("rotation must open the new board's port interval")
	}
	// B is bound to the new console generation; A's old console is retired.
	if batchCountRows(t, conn, "SELECT count(*) FROM connection_identities WHERE connection_id=? AND serial=?",
		batchPending, probe.serial) != 1 ||
		batchCountRows(t, conn, "SELECT count(*) FROM events WHERE action='serial-attachment-retired' AND detail=?", batchEchoA) != 1 ||
		batchCountRows(t, conn, "SELECT count(*) FROM events WHERE action='batch-slot-rotated' AND serial=?", probe.serial) != 1 {
		t.Fatal("rotation must bind the new console generation and retire the old one")
	}
	// A's grants no longer resolve through the old console, even though the
	// adapter never re-enumerated.
	_, err := boardTransaction(ctx, conn, func(tx *sql.Tx) (bool, error) {
		return false, boardValidateTarget(ctx, tx, batchOldSerial, batchEchoA)
	})
	checkDesktopFailure(t, err, 409)
	_, err = mutateBoardLease(ctx, conn, boardLeaseRequest{Action: "claim", Serial: batchOldSerial,
		ConnectionID: batchEchoA, Actor: "web", ClientID: req.ClientID, TTL: 30})
	if err == nil {
		t.Fatal("a lease on the retired console must be refused")
	}
	// A's USB route is forgotten; B does not inherit A's label or info.
	if batchCountRows(t, conn, "SELECT count(*) FROM flash_targets WHERE serial=?", batchOldSerial) != 0 {
		t.Fatal("rotation must forget the previous board's USB targets")
	}
	var label sql.NullString
	var info string
	if err := conn.QueryRowContext(ctx, "SELECT label,info FROM boards WHERE serial=?", probe.serial).Scan(&label, &info); err != nil {
		t.Fatal(err)
	}
	if label.String == "Bench-A" || strings.Contains(info, "owner_note") {
		t.Fatalf("new board inherited the previous board's settings: %q %s", label.String, info)
	}
	var oldLabel string
	if err := conn.QueryRowContext(ctx, "SELECT label FROM boards WHERE serial=?", batchOldSerial).Scan(&oldLabel); err != nil ||
		oldLabel != "Bench-A" {
		t.Fatalf("previous board record must be kept: %q %v", oldLabel, err)
	}

	batchJournalOK(t, conn, identifyBatchRequest{Action: "complete", Actor: "web", TaskID: id})
	state, result := readBatchResult(t, conn, id)
	if state != "completed" || result.Summary == nil || result.Summary.Rotated != 1 || result.Cleanup == nil || !*result.Cleanup {
		t.Fatalf("unexpected final batch: %s %+v", state, result.Summary)
	}
	if batchCountRows(t, conn, "SELECT count(*) FROM flash_resource_holds WHERE task_id=?", id) != 0 ||
		batchCountRows(t, conn, "SELECT count(*) FROM station_usb_enumeration") != 0 {
		t.Fatal("completed batch left holds")
	}
}

func TestIdentifyBatchRotationBlockedChangesNothing(t *testing.T) {
	other := "e5e5e5e5e5e5e5e5e5e5e5e5"
	for _, test := range []struct {
		name    string
		blocker string
		live    []string
		pending string
		prepare func(t *testing.T, conn *sql.Conn)
	}{
		{name: "previous board online elsewhere", blocker: "previous-board-online", live: []string{batchEchoA, other},
			prepare: func(t *testing.T, conn *sql.Conn) {
				batchExec(t, conn, "INSERT INTO connection_identities(connection_id,serial) VALUES(?,?)", other, batchOldSerial)
			}},
		{name: "previous board lease", blocker: "previous-board-lease",
			prepare: func(t *testing.T, conn *sql.Conn) {
				batchExec(t, conn, `INSERT INTO board_input_owners VALUES(?,'lease-old','web','page',1,'',
					'active',9e15,1)`, batchOldSerial)
			}},
		{name: "previous board task", blocker: "previous-board-task",
			prepare: func(t *testing.T, conn *sql.Conn) {
				batchExec(t, conn, "INSERT INTO tasks(id,kind,state) VALUES('old-task','file-transfer','running')")
				batchExec(t, conn, "INSERT INTO task_board_targets VALUES('old-task',?)", batchOldSerial)
			}},
		{name: "previous board center allocation", blocker: "previous-board-center-allocation",
			prepare: func(t *testing.T, conn *sql.Conn) {
				batchExec(t, conn, `INSERT INTO board_input_owners VALUES(?,'lease-fleet','fleet/fixture','page',1,'',
					'active',9e15,1)`, batchOldSerial)
			}},
		{name: "pending switch", blocker: "pending-switch",
			prepare: func(t *testing.T, conn *sql.Conn) {
				batchExec(t, conn, "INSERT INTO events(serial,ts,actor,action,detail) VALUES(?,1,'web','switch-armed',?)",
					batchOldSerial, batchPortPath)
			}},
		{name: "previous USB busy", blocker: "previous-usb-busy",
			prepare: func(t *testing.T, conn *sql.Conn) {
				batchExec(t, conn, "INSERT INTO tasks(id,kind,state) VALUES('usb-task','flash-inspect','running')")
				batchExec(t, conn, "INSERT INTO task_flash_targets VALUES('usb-task',?,?)", batchOldTarget, strings.Repeat("e", 24))
			}},
		{name: "no new console generation", blocker: "connection-generation", pending: "-"},
		{name: "console generation reused", blocker: "connection-generation", pending: batchEchoA},
		{name: "console generation already known", blocker: "connection-generation",
			prepare: func(t *testing.T, conn *sql.Conn) {
				batchExec(t, conn, "INSERT INTO events(serial,ts,actor,action,detail) VALUES(?,1,'web','serial-attachment-retired',?)",
					batchOldSerial, batchPending)
			}},
	} {
		t.Run(test.name, func(t *testing.T) {
			conn, req := identifyBatchFixture(t)
			ctx := t.Context()
			releaseFixtureLease(t, conn)
			req.Slots[0].PriorSerial = batchOldSerial
			seedPreviousBoard(t, conn, batchEchoA)
			probe := twoSlotProbes()[0]
			id := probeOneSlotForBind(t, conn, req, probe)
			if test.prepare != nil {
				test.prepare(t, conn)
			}
			live := test.live
			if live == nil {
				live = []string{batchEchoA}
			}
			pending := batchPending
			if test.pending == "-" {
				pending = ""
			} else if test.pending != "" {
				pending = test.pending
			}
			beforeEvents := batchCountRows(t, conn, "SELECT count(*) FROM events WHERE action!='batch-slot-mismatch'")
			reply := batchJournalOK(t, conn, batchBindRequest(id, probe, live, pending))
			receipt := reply.Receipt
			if receipt == nil || receipt.Status != "mismatch" || receipt.Code != "rotation-blocked" ||
				receipt.Rotation == nil || receipt.Rotation.Applied || receipt.Identity != nil ||
				receipt.Rotation.PreviousSerial != batchOldSerial || receipt.Rotation.PreviousSource != "usb-link" {
				t.Fatalf("unexpected blocked receipt: %+v", reply.Receipt)
			}
			found := false
			for _, blocker := range receipt.Rotation.BlockedBy {
				found = found || blocker == test.blocker
			}
			if !found {
				t.Fatalf("blocked_by %v does not name %s", receipt.Rotation.BlockedBy, test.blocker)
			}
			if batchCountRows(t, conn, "SELECT count(*) FROM connection_identities WHERE connection_id=? AND serial=?",
				batchEchoA, batchOldSerial) != 1 ||
				batchCountRows(t, conn, "SELECT count(*) FROM boards WHERE serial=?", probe.serial) != 0 ||
				batchCountRows(t, conn, "SELECT count(*) FROM port_intervals WHERE serial=? AND to_ts IS NULL", batchOldSerial) != 1 ||
				batchCountRows(t, conn, "SELECT count(*) FROM flash_targets WHERE id=? AND serial=?", batchOldTarget, batchOldSerial) != 1 ||
				batchCountRows(t, conn, "SELECT count(*) FROM events WHERE action!='batch-slot-mismatch'") != beforeEvents ||
				batchCountRows(t, conn, "SELECT count(*) FROM events WHERE action='batch-slot-mismatch' AND serial=?", batchOldSerial) != 1 {
				t.Fatal("a blocked rotation changed registry state")
			}
			_ = ctx
		})
	}
}

func batchExec(t *testing.T, conn *sql.Conn, query string, args ...any) {
	t.Helper()
	if _, err := conn.ExecContext(t.Context(), query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

func TestIdentifyBatchRefusesAConsoleOwnedByAnotherBoard(t *testing.T) {
	// The slot's previous serial is empty, so a board on the echo console was
	// not placed there by this slot: never rotate it out.
	conn, req := identifyBatchFixture(t)
	releaseFixtureLease(t, conn)
	seedPreviousBoard(t, conn, batchEchoA)
	probe := twoSlotProbes()[0]
	id := probeOneSlotForBind(t, conn, req, probe)

	beforeEvents := batchCountRows(t, conn, "SELECT count(*) FROM events WHERE action!='batch-slot-mismatch'")
	reply := batchJournalOK(t, conn, batchBindRequest(id, probe, []string{batchEchoA}, batchPending))
	receipt := reply.Receipt
	if receipt == nil || receipt.Status != "mismatch" || receipt.Code != "rotation-blocked" ||
		receipt.Identity != nil || receipt.Rotation == nil || receipt.Rotation.Applied ||
		receipt.Rotation.PreviousSerial != batchOldSerial {
		t.Fatalf("a console owned by another board must refuse the slot: %+v", reply.Receipt)
	}
	found := false
	for _, blocker := range receipt.Rotation.BlockedBy {
		found = found || blocker == "console-owned-by-other-board"
	}
	if !found {
		t.Fatalf("blocked_by %v does not name console-owned-by-other-board", receipt.Rotation.BlockedBy)
	}
	if batchCountRows(t, conn, "SELECT count(*) FROM connection_identities WHERE connection_id=? AND serial=?",
		batchEchoA, batchOldSerial) != 1 ||
		batchCountRows(t, conn, "SELECT count(*) FROM boards WHERE serial=?", probe.serial) != 0 ||
		batchCountRows(t, conn, "SELECT count(*) FROM port_intervals WHERE serial=? AND to_ts IS NULL", batchOldSerial) != 1 ||
		batchCountRows(t, conn, "SELECT count(*) FROM flash_targets WHERE id=? AND serial=?", batchOldTarget, batchOldSerial) != 1 ||
		batchCountRows(t, conn, "SELECT count(*) FROM events WHERE action!='batch-slot-mismatch'") != beforeEvents ||
		batchCountRows(t, conn, "SELECT count(*) FROM events WHERE action='batch-slot-mismatch' AND serial=?", batchOldSerial) != 1 {
		t.Fatal("a refused foreign console changed registry state")
	}
}

func TestIdentifyBatchSameBoardReidentifyKeepsRecord(t *testing.T) {
	conn, req := identifyBatchFixture(t)
	ctx := t.Context()
	releaseFixtureLease(t, conn)
	seedPreviousBoard(t, conn, batchEchoA)
	// The old USB enumeration went away when the board reset.
	batchExec(t, conn, "UPDATE flash_targets SET present=0 WHERE id=?", batchOldTarget)
	probe := twoSlotProbes()[0]
	probe.serial = batchOldSerial
	id := probeOneSlotForBind(t, conn, req, probe)
	reply := batchJournalOK(t, conn, batchBindRequest(id, probe, []string{batchEchoA}, batchPending))
	if reply.Receipt == nil || reply.Receipt.Status != "bound" || reply.Receipt.Rotation != nil ||
		reply.Receipt.Identity == nil || reply.Receipt.Identity.ConnectionID != batchEchoA {
		t.Fatalf("same board must be bound in place: %+v", reply.Receipt)
	}
	var label, info string
	if err := conn.QueryRowContext(ctx, "SELECT label,info FROM boards WHERE serial=?", batchOldSerial).Scan(&label, &info); err != nil ||
		label != "Bench-A" {
		t.Fatalf("same board must keep its label: %q %v", label, err)
	}
	var from float64
	if err := conn.QueryRowContext(ctx, `SELECT from_ts FROM port_intervals WHERE serial=? AND to_ts IS NULL`,
		batchOldSerial).Scan(&from); err != nil || from != 1 {
		t.Fatalf("same board must keep its open port interval: %v %v", from, err)
	}
	if batchCountRows(t, conn, "SELECT count(*) FROM port_intervals WHERE serial=?", batchOldSerial) != 1 ||
		batchCountRows(t, conn, "SELECT count(*) FROM events WHERE action='serial-attachment-retired'") != 0 {
		t.Fatal("same-board identification must not open a new interval or retire the console")
	}
}

func TestIdentifyBatchRecordsSlotSaveOncePerSlot(t *testing.T) {
	conn, req := identifyBatchFixture(t)
	releaseFixtureLease(t, conn)
	probe := twoSlotProbes()[0]
	id := probeOneSlotForBind(t, conn, req, probe)
	save := func(slot int, record string) (identifyBatchReply, error) {
		return identifyBatchJournal(t.Context(), conn, identifyBatchRequest{Action: "slot-binding", Actor: "web",
			TaskID: id, Slot: slot, SlotSave: json.RawMessage(record)})
	}
	// Before bind-slot the slot has nothing pending.
	_, err := save(probe.slot, `{"state":"saved"}`)
	checkDesktopFailure(t, err, 409)
	batchJournalOK(t, conn, batchBindRequest(id, probe, []string{probe.echo}, batchPending))
	for _, invalid := range []string{`{"state":"saved","reason":"rejected"}`, `{"state":"identity-bound-slot-unsaved"}`,
		`{"state":"identity-bound-slot-unsaved","reason":"other"}`, `{"state":"saved","extra":1}`, `[]`} {
		_, err := save(probe.slot, invalid)
		checkDesktopFailure(t, err, 400)
	}
	reply, err := save(probe.slot, `{"state":"identity-bound-slot-unsaved","reason":"bound-elsewhere"}`)
	if err != nil || reply.Receipt == nil || reply.Receipt.SlotBinding == nil ||
		*reply.Receipt.SlotBinding != (identifyBatchSlotBinding{State: "identity-bound-slot-unsaved", Reason: "bound-elsewhere"}) {
		t.Fatalf("slot save outcome: %+v %v", reply.Receipt, err)
	}
	// Recorded once: a second report is stale.
	_, err = save(probe.slot, `{"state":"saved"}`)
	checkDesktopFailure(t, err, 409)
	batchJournalOK(t, conn, identifyBatchRequest{Action: "complete", Actor: "web", TaskID: id})
	_, result := readBatchResult(t, conn, id)
	if receipt := result.receipt(probe.slot); receipt == nil || receipt.Status != "bound" || receipt.SlotBinding == nil ||
		receipt.SlotBinding.Reason != "bound-elsewhere" {
		t.Fatalf("archived slot save: %+v", result.Slots)
	}
	_, err = save(probe.slot, `{"state":"saved"}`)
	checkDesktopFailure(t, err, 409)
}

func TestIdentifyBatchRestoreReceiptIsArchivedAndValidatedInProgress(t *testing.T) {
	conn, req := identifyBatchFixture(t)
	req.RestoreOS = true
	ctx := t.Context()
	releaseFixtureLease(t, conn)
	probe := twoSlotProbes()[0]
	id := probeOneSlotForBind(t, conn, req, probe)
	batchJournalOK(t, conn, batchBindRequest(id, probe, []string{probe.echo}, batchPending))
	batchJournalOK(t, conn, identifyBatchRequest{Action: "slot-binding", Actor: "web", TaskID: id, Slot: 0,
		SlotSave: json.RawMessage(`{"state":"saved","revision":"` + strings.Repeat("a", 64) + `"}`)})
	waiting := `{"requested":true,"result":"reset","started_at":10,"verification":"waiting"}`
	progressOnly := json.RawMessage(`{"phase":"restoring-board-os","slot":0,"total":1,"slots":[{"slot":0,"status":"bound","restore":` + waiting + `}]}`)
	batchJournalOK(t, conn, identifyBatchRequest{Action: "update", Actor: "web", TaskID: id, Progress: progressOnly})
	for _, invalid := range []string{waiting,
		`{"requested":true,"result":"reset","verified":true,"verification":"timeout"}`,
		`{"requested":true,"result":"failed","verification":"linux","verified":true,"verified_at":1,"finished_at":2}`,
		`{"requested":true,"result":"reset","verification":"linux"}`,
		`{"requested":true,"result":"reset","verification":"linux","verified":true,"verified_at":9,"started_at":10,"finished_at":12}`,
		`{"result":"failed","error":"` + strings.Repeat("板", 171) + `"}`} {
		_, err := identifyBatchJournal(ctx, conn, identifyBatchRequest{Action: "restore-slot", Actor: "web", TaskID: id,
			Slot: 0, Restore: json.RawMessage(invalid)})
		checkDesktopFailure(t, err, 400)
	}
	restore := `{"requested":true,"result":"reset","started_at":10,"finished_at":12,"verified":true,"verification":"linux","verified_at":11}`
	batchJournalOK(t, conn, identifyBatchRequest{Action: "restore-slot", Actor: "web", TaskID: id, Slot: 0,
		Restore: json.RawMessage(restore)})
	// One restore record per slot.
	_, err := identifyBatchJournal(ctx, conn, identifyBatchRequest{Action: "restore-slot", Actor: "web", TaskID: id,
		Slot: 0, Restore: json.RawMessage(restore)})
	checkDesktopFailure(t, err, 409)

	progress := json.RawMessage(`{"phase":"restoring-board-os","done":0,"total":1,"slots":[{"slot":0,"status":"bound","restore":` + restore + `}]}`)
	batchJournalOK(t, conn, identifyBatchRequest{Action: "update", Actor: "web", TaskID: id, Progress: progress})
	bad := json.RawMessage(`{"phase":"restoring-board-os","done":0,"total":1,"slots":[{"slot":0,"status":"bound","restore":{"requested":true,"result":"","started_at":2,"finished_at":1}}]}`)
	_, err = identifyBatchJournal(ctx, conn, identifyBatchRequest{Action: "update", Actor: "web", TaskID: id, Progress: bad})
	checkDesktopFailure(t, err, 400)

	batchJournalOK(t, conn, identifyBatchRequest{Action: "complete", Actor: "web", TaskID: id})
	_, result := readBatchResult(t, conn, id)
	if receipt := result.receipt(0); !result.RestoreOS || receipt == nil || receipt.Restore == nil || !receipt.Restore.Requested ||
		!receipt.Restore.Verified || receipt.Restore.Verification != "linux" || receipt.Restore.VerifiedAt != 11 ||
		receipt.Restore.Result != "reset" || receipt.Restore.StartedAt != 10 || receipt.Restore.FinishedAt != 12 {
		t.Fatalf("archived receipt lost the restore outcome: %+v", receipt)
	}
}

func TestIdentifyBatchBindRefusesRetiredConsoleAndBusyBoard(t *testing.T) {
	t.Run("retired console", func(t *testing.T) {
		conn, req := identifyBatchFixture(t)
		releaseFixtureLease(t, conn)
		probe := twoSlotProbes()[0]
		id := probeOneSlotForBind(t, conn, req, probe)
		batchExec(t, conn, "INSERT INTO events(serial,ts,actor,action,detail) VALUES('x',1,'web','serial-attachment-retired',?)", probe.echo)
		reply := batchJournalOK(t, conn, batchBindRequest(id, probe, []string{probe.echo}, batchPending))
		if reply.Receipt == nil || reply.Receipt.Status != "failed" || reply.Receipt.Code != "console-changed" {
			t.Fatalf("retired console must not bind: %+v", reply.Receipt)
		}
	})
	t.Run("serial online on another console", func(t *testing.T) {
		conn, req := identifyBatchFixture(t)
		releaseFixtureLease(t, conn)
		seedPreviousBoard(t, conn, "e5e5e5e5e5e5e5e5e5e5e5e5")
		batchExec(t, conn, "UPDATE flash_targets SET present=0 WHERE id=?", batchOldTarget)
		probe := twoSlotProbes()[0]
		probe.serial = batchOldSerial
		id := probeOneSlotForBind(t, conn, req, probe)
		reply := batchJournalOK(t, conn, batchBindRequest(id, probe, []string{probe.echo, "e5e5e5e5e5e5e5e5e5e5e5e5"}, batchPending))
		if reply.Receipt == nil || reply.Receipt.Status != "failed" || reply.Receipt.Code != "serial-online-elsewhere" {
			t.Fatalf("serial live elsewhere must not bind: %+v", reply.Receipt)
		}
	})
	t.Run("identified board busy", func(t *testing.T) {
		conn, req := identifyBatchFixture(t)
		releaseFixtureLease(t, conn)
		seedPreviousBoard(t, conn, "e5e5e5e5e5e5e5e5e5e5e5e5")
		batchExec(t, conn, "UPDATE flash_targets SET present=0 WHERE id=?", batchOldTarget)
		probe := twoSlotProbes()[0]
		probe.serial = batchOldSerial
		id := probeOneSlotForBind(t, conn, req, probe)
		batchExec(t, conn, "INSERT INTO board_input_owners VALUES(?,'lease-old','web','page',1,'','active',9e15,1)", batchOldSerial)
		reply := batchJournalOK(t, conn, batchBindRequest(id, probe, []string{probe.echo}, batchPending))
		if reply.Receipt == nil || reply.Receipt.Status != "failed" || reply.Receipt.Code != "board-busy" ||
			len(reply.Receipt.BlockedBy) == 0 {
			t.Fatalf("busy board must not bind: %+v", reply.Receipt)
		}
	})
	t.Run("absent live list", func(t *testing.T) {
		conn, req := identifyBatchFixture(t)
		releaseFixtureLease(t, conn)
		probe := twoSlotProbes()[0]
		id := probeOneSlotForBind(t, conn, req, probe)
		_, err := identifyBatchJournal(t.Context(), conn, batchBindRequest(id, probe, nil, batchPending))
		checkDesktopFailure(t, err, 400)
	})
}

func TestIdentifyBatchSkipsBusyPriorBoardWithReason(t *testing.T) {
	for _, test := range []struct {
		name    string
		blocker string
		prepare func(t *testing.T, conn *sql.Conn)
	}{
		{name: "lease", blocker: "lease"},
		{name: "task", blocker: "task", prepare: func(t *testing.T, conn *sql.Conn) {
			releaseFixtureLease(t, conn)
			batchExec(t, conn, "INSERT INTO tasks(id,kind,state) VALUES('other-task','file-transfer','running')")
			batchExec(t, conn, "INSERT INTO task_board_targets VALUES('other-task','mock-board')")
		}},
		{name: "center allocation", blocker: "center-allocation", prepare: func(t *testing.T, conn *sql.Conn) {
			batchExec(t, conn, "UPDATE board_input_owners SET actor='fleet/fixture'")
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			conn, req := identifyBatchFixture(t)
			if test.prepare != nil {
				test.prepare(t, conn)
			}
			id := acceptAndClaimBatch(t, conn, req)
			reply := batchJournalOK(t, conn, identifyBatchRequest{Action: "prepare-slot", Actor: "web", TaskID: id, Slot: 1})
			found := false
			if reply.Receipt != nil {
				for _, blocker := range reply.Receipt.BlockedBy {
					found = found || blocker == test.blocker
				}
			}
			if reply.Proceed == nil || *reply.Proceed || reply.Receipt == nil || reply.Receipt.Status != "skipped" ||
				reply.Receipt.Code != "prior-board-busy" || !found {
				t.Fatalf("busy prior board must be skipped with %s: %+v", test.blocker, reply.Receipt)
			}
			if batchCountRows(t, conn, "SELECT count(*) FROM flash_resource_holds WHERE task_id=?", id) != 0 {
				t.Fatal("a skipped slot must not take holds")
			}
			// The skipped slot cannot be retried within the batch.
			_, err := identifyBatchJournal(t.Context(), conn, identifyBatchRequest{Action: "prepare-slot", Actor: "web", TaskID: id, Slot: 1})
			checkDesktopFailure(t, err, 409)
		})
	}
}

func TestIdentifyBatchWeakSerialFailsSlot(t *testing.T) {
	conn, req := identifyBatchFixture(t)
	releaseFixtureLease(t, conn)
	req.Slots = req.Slots[:1]
	id := acceptAndClaimBatch(t, conn, req)
	probe := twoSlotProbes()[0]
	probe.serial = "000000000000"
	receipt := probeBatchSlot(t, conn, id, req.ClientID, probe)
	if receipt.Status != "failed" || receipt.Code != "no-strong-serial" || receipt.Serial != "" {
		t.Fatalf("placeholder serial must fail the slot: %+v", receipt)
	}
	batchJournalOK(t, conn, identifyBatchRequest{Action: "commit", Actor: "web", TaskID: id})
	_, err := identifyBatchJournal(t.Context(), conn, batchBindRequest(id, probe, []string{probe.echo}, batchPending))
	checkDesktopFailure(t, err, 409)
}

// startBatchSlot prepares slot 0 and records the controller results.
func startBatchSlot(t *testing.T, conn *sql.Conn, req identifyBatchRequest, results ...string) string {
	t.Helper()
	req.Slots = req.Slots[:1]
	id := acceptAndClaimBatch(t, conn, req)
	batchJournalOK(t, conn, identifyBatchRequest{Action: "prepare-slot", Actor: "web", TaskID: id, Slot: 0})
	for _, result := range results {
		batchJournalOK(t, conn, identifyBatchRequest{Action: "controller", Actor: "web", TaskID: id, Slot: 0, Result: result})
	}
	return id
}

func batchHolds(t *testing.T, conn *sql.Conn, id, state string) int {
	t.Helper()
	return batchCountRows(t, conn, "SELECT count(*) FROM flash_resource_holds WHERE task_id=? AND state=?", id, state)
}

func TestIdentifyBatchCancelAndTerminalReleaseEverything(t *testing.T) {
	t.Run("cancel queued", func(t *testing.T) {
		conn, req := identifyBatchFixture(t)
		reply := batchJournalOK(t, conn, req)
		id := *reply.TaskID
		if changed, err := Schedule(t.Context(), conn, QueueRequest{TaskID: id, Operation: "cancel", Requester: "web"}); err != nil || !changed {
			t.Fatalf("cancel queued batch: %v", err)
		}
		if batchCountRows(t, conn, "SELECT count(*) FROM station_usb_enumeration") != 0 ||
			batchCountRows(t, conn, "SELECT count(*) FROM flash_resource_holds") != 0 {
			t.Fatal("cancelled queued batch left holds")
		}
	})
	t.Run("cancel running after acknowledgement", func(t *testing.T) {
		conn, req := identifyBatchFixture(t)
		ctx := t.Context()
		id := startBatchSlot(t, conn, req, "issued", "acknowledged")
		if _, err := Schedule(ctx, conn, QueueRequest{TaskID: id, Operation: "cancel", Requester: "web"}); err != nil {
			t.Fatalf("cancel signal: %v", err)
		}
		// A cancelled batch accepts no further slot.
		_, err := identifyBatchJournal(ctx, conn, identifyBatchRequest{Action: "commit", Actor: "web", TaskID: id})
		checkDesktopFailure(t, err, 409)
		stated := true
		batchJournalOK(t, conn, identifyBatchRequest{Action: "fail", Actor: "web", TaskID: id, Error: "task cancelled",
			CleanupStated: &stated})
		state, result := readBatchResult(t, conn, id)
		if state != "cancelled" || result.Cleanup == nil || !*result.Cleanup || result.Summary == nil ||
			result.Summary.Failed != 1 || result.Slots[0].Code != "batch-stopped" {
			t.Fatalf("unexpected cancelled batch: %s %+v", state, result)
		}
		if batchCountRows(t, conn, "SELECT count(*) FROM flash_resource_holds") != 0 ||
			batchCountRows(t, conn, "SELECT count(*) FROM station_usb_enumeration") != 0 {
			t.Fatal("cancelled batch left holds")
		}
	})
	t.Run("fail with unknown command outcome keeps holds for recovery", func(t *testing.T) {
		conn, req := identifyBatchFixture(t)
		id := startBatchSlot(t, conn, req, "issued")
		_, err := identifyBatchJournal(t.Context(), conn, identifyBatchRequest{Action: "finish-slot", Actor: "web",
			TaskID: id, Slot: 0, Status: "failed", Code: "controller-timeout"})
		checkDesktopFailure(t, err, 409)
		stated := true
		batchJournalOK(t, conn, identifyBatchRequest{Action: "fail", Actor: "web", TaskID: id, Error: "controller timeout",
			CleanupStated: &stated})
		state, result := readBatchResult(t, conn, id)
		if state != "failed" || result.Outcome != "unknown" || result.Cleanup == nil || *result.Cleanup ||
			result.Slots[0].Code != "cleanup-unconfirmed" {
			t.Fatalf("uncertain slot must stay fenced: %s %+v", state, result)
		}
		if batchHolds(t, conn, id, "recovery") != 2 || batchHolds(t, conn, id, "active") != 0 ||
			batchCountRows(t, conn, "SELECT count(*) FROM station_usb_enumeration") != 0 {
			t.Fatal("uncertain slot holds must move to recovery and the lock must go")
		}
		confirmBatchRecovery(t, conn, id)
	})
	t.Run("complete refuses an unfinished slot", func(t *testing.T) {
		conn, req := identifyBatchFixture(t)
		id := startBatchSlot(t, conn, req, "acknowledged")
		_, err := identifyBatchJournal(t.Context(), conn, identifyBatchRequest{Action: "complete", Actor: "web", TaskID: id})
		checkDesktopFailure(t, err, 409)
	})
	t.Run("unrun slots archived", func(t *testing.T) {
		conn, req := identifyBatchFixture(t)
		releaseFixtureLease(t, conn)
		id := acceptAndClaimBatch(t, conn, req)
		probeBatchSlot(t, conn, id, req.ClientID, twoSlotProbes()[0])
		batchJournalOK(t, conn, identifyBatchRequest{Action: "fail", Actor: "web", TaskID: id, Error: "worker stopped"})
		state, result := readBatchResult(t, conn, id)
		if state != "failed" || result.Summary == nil || result.Summary.NotRun != 2 || result.Cleanup == nil || !*result.Cleanup {
			t.Fatalf("unexpected archive: %s %+v", state, result.Summary)
		}
		if result.Slots[0].Code != "bind-not-run" || result.Slots[1].Status != "not-run" {
			t.Fatalf("unexpected slot receipts: %+v", result.Slots)
		}
		// A finished batch replays its original task and accepts no further step.
		replay := batchJournalOK(t, conn, req)
		if replay.TaskID == nil || *replay.TaskID != id || replay.Replayed == nil || !*replay.Replayed {
			t.Fatalf("replay after terminal: %+v", replay)
		}
		_, err := identifyBatchJournal(t.Context(), conn, identifyBatchRequest{Action: "prepare-slot", Actor: "web", TaskID: id, Slot: 1})
		checkDesktopFailure(t, err, 409)
	})
}

// confirmBatchRecovery runs the maintainer's confirmation and checks that
// every hold is released and the batch accepts new work afterwards.
func confirmBatchRecovery(t *testing.T, conn *sql.Conn, id string) {
	t.Helper()
	ctx := t.Context()
	var updated float64
	if err := conn.QueryRowContext(ctx, "SELECT updated FROM tasks WHERE id=?", id).Scan(&updated); err != nil {
		t.Fatal(err)
	}
	confirmation := manualRecoveryRequest{TaskID: id, Actor: "web", ExpectedUpdated: &updated, Stopped: true,
		Reason: "worker stopped and controller inspected"}
	changed, err := recoverSupportedOperation(ctx, conn, confirmation, false, true)
	if err != nil || !changed {
		t.Fatalf("manual recovery of batch: %t %v", changed, err)
	}
	if batchCountRows(t, conn, "SELECT count(*) FROM flash_resource_holds WHERE task_id=?", id) != 0 {
		t.Fatal("manual recovery left batch holds")
	}
	var raw string
	if err := conn.QueryRowContext(ctx, "SELECT result FROM tasks WHERE id=?", id).Scan(&raw); err != nil ||
		!strings.Contains(raw, "recovery_confirmation") || !strings.Contains(raw, `"operation":"identify-batch"`) {
		t.Fatalf("recovery must keep the batch receipt and append its confirmation: %s %v", raw, err)
	}
}

func TestIdentifyBatchCrashRecovery(t *testing.T) {
	t.Run("queued", func(t *testing.T) {
		conn, req := identifyBatchFixture(t)
		batchJournalOK(t, conn, req)
		if count, err := RecoverBoard(t.Context(), conn); err != nil || count != 1 {
			t.Fatalf("recover queued batch: %d %v", count, err)
		}
		if batchCountRows(t, conn, "SELECT count(*) FROM station_usb_enumeration") != 0 ||
			batchCountRows(t, conn, "SELECT count(*) FROM flash_resource_holds") != 0 {
			t.Fatal("startup recovery left a queued batch's lock")
		}
	})
	t.Run("between slots", func(t *testing.T) {
		conn, req := identifyBatchFixture(t)
		releaseFixtureLease(t, conn)
		id := acceptAndClaimBatch(t, conn, req)
		probeBatchSlot(t, conn, id, req.ClientID, twoSlotProbes()[0])
		if count, err := RecoverBoard(t.Context(), conn); err != nil || count != 1 {
			t.Fatalf("recover batch between slots: %d %v", count, err)
		}
		if batchCountRows(t, conn, "SELECT count(*) FROM flash_resource_holds") != 0 ||
			batchCountRows(t, conn, "SELECT count(*) FROM station_usb_enumeration") != 0 {
			t.Fatal("a batch with no slot in flight must release everything at startup")
		}
		var state string
		if err := conn.QueryRowContext(t.Context(), "SELECT state FROM tasks WHERE id=?", id).Scan(&state); err != nil ||
			state != "interrupted" {
			t.Fatalf("interrupted batch state: %s %v", state, err)
		}
	})
	t.Run("slot prepared, command not issued", func(t *testing.T) {
		conn, req := identifyBatchFixture(t)
		id := startBatchSlot(t, conn, req) // no controller result: outcome stays not-issued, cleanup absent
		if count, err := RecoverBoard(t.Context(), conn); err != nil || count != 1 {
			t.Fatalf("recover prepared slot: %d %v", count, err)
		}
		// No command issued → cleanup_confirmed is absent → startup releases.
		if batchHolds(t, conn, id, "active") != 0 || batchHolds(t, conn, id, "recovery") != 0 {
			t.Fatal("an unissued slot must be released at startup")
		}
	})
	for _, results := range [][]string{{"issued"}, {"issued", "acknowledged"}} {
		t.Run("slot "+results[len(results)-1], func(t *testing.T) {
			conn, req := identifyBatchFixture(t)
			id := startBatchSlot(t, conn, req, results...)
			if count, err := RecoverBoard(t.Context(), conn); err != nil || count != 1 {
				t.Fatalf("recover in-flight slot: %d %v", count, err)
			}
			if batchHolds(t, conn, id, "recovery") != 2 || batchCountRows(t, conn, "SELECT count(*) FROM station_usb_enumeration") != 0 {
				t.Fatal("in-flight slot must keep exactly its slot holds for recovery and drop the lock")
			}
			// Another batch on another slot is admitted; the fenced slot is not.
			other := req
			other.RequestID, other.InputDigest = "batch-after-crash", strings.Repeat("c", 64)
			other.Slots = req.Slots[1:]
			releaseFixtureLease(t, conn)
			next := acceptAndClaimBatch(t, conn, other)
			if reply := batchJournalOK(t, conn, identifyBatchRequest{Action: "prepare-slot", Actor: "web", TaskID: next, Slot: 1}); reply.Proceed == nil || !*reply.Proceed {
				t.Fatalf("unrelated slot must proceed after recovery: %+v", reply.Receipt)
			}
			confirmBatchRecovery(t, conn, id)
		})
	}
	t.Run("reader still running", func(t *testing.T) {
		conn, req := identifyBatchFixture(t)
		id := startBatchSlot(t, conn, req, "issued", "acknowledged")
		reader := strings.Repeat("5", 24)
		setBatchState(t, conn, id, func(task *identifyBatchTask) { task.Batch.Current.Reader = reader })
		now := desktopJournalTime()
		batchExec(t, conn, `INSERT INTO tasks VALUES(?,?,'web','',?,'{}','{"cleanup_confirmed":false}','',?,?,0)`,
			reader, flashProbeKind, "failed", now, now)
		batchExec(t, conn, "INSERT INTO flash_details VALUES(?,?,0)", reader,
			fmt.Sprintf(`{"parent_task_id":%q,"operation":"eeprom-read","cleanup_confirmed":false}`, id))
		// Give the reader a recovery hold so the incomplete check refuses confirmation.
		batchExec(t, conn, "INSERT INTO flash_resource_holds VALUES(?,?,'recovery',1)", "flash-usb:local:1.4.7", reader)
		if _, err := RecoverBoard(t.Context(), conn); err != nil {
			t.Fatal(err)
		}
		var updated float64
		if err := conn.QueryRowContext(t.Context(), "SELECT updated FROM tasks WHERE id=?", id).Scan(&updated); err != nil {
			t.Fatal(err)
		}
		_, err := recoverSupportedOperation(t.Context(), conn, manualRecoveryRequest{TaskID: id, Actor: "web",
			ExpectedUpdated: &updated, Stopped: true, Reason: "worker stopped"}, false, true)
		if err == nil {
			t.Fatal("manual recovery must wait for the batch's own reader cleanup")
		}
		if batchHolds(t, conn, id, "recovery") != 2 {
			t.Fatal("refused recovery changed the holds")
		}
		// Once the reader hold is gone, confirmation succeeds.
		batchExec(t, conn, "DELETE FROM flash_resource_holds WHERE task_id=?", reader)
		confirmBatchRecovery(t, conn, id)
	})
}

func TestIdentifyBatchLimitsReturn413(t *testing.T) {
	conn, req := identifyBatchFixture(t)
	ctx := t.Context()
	req.Slots = req.Slots[:1]
	id := acceptAndClaimBatch(t, conn, req)

	progress := func(size int) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"phase":"preparing-batch-slot","done":0,"total":1,"slots":[{"slot":0,"status":%q}]}`,
			strings.Repeat("a", size)))
	}
	batchJournalOK(t, conn, identifyBatchRequest{Action: "update", Actor: "web", TaskID: id, Progress: progress(8)})
	_, err := identifyBatchJournal(ctx, conn, identifyBatchRequest{Action: "update", Actor: "web", TaskID: id,
		Progress: progress(maxBatchProgressBytes)})
	checkDesktopFailure(t, err, 413)
	_, err = identifyBatchJournal(ctx, conn, identifyBatchRequest{Action: "update", Actor: "web", TaskID: id,
		Progress: json.RawMessage(`{"phase":"not-a-phase","done":0,"total":1}`)})
	checkDesktopFailure(t, err, 400)

	// Diagnosis must be a JSON object within its own limit.
	batchJournalOK(t, conn, identifyBatchRequest{Action: "prepare-slot", Actor: "web", TaskID: id, Slot: 0})
	batchJournalOK(t, conn, identifyBatchRequest{Action: "controller", Actor: "web", TaskID: id, Slot: 0, Result: "acknowledged"})
	for _, bad := range []string{`"text"`, `[1]`, `null`} {
		_, err = identifyBatchJournal(ctx, conn, identifyBatchRequest{Action: "finish-slot", Actor: "web", TaskID: id, Slot: 0,
			Status: "failed", Code: "no-echo", Diagnosis: json.RawMessage(bad)})
		checkDesktopFailure(t, err, 400)
	}
	// An oversized diagnosis is refused with 413, not stored truncated, and
	// the slot can still finish with a diagnosis within the limit.
	big := json.RawMessage(fmt.Sprintf(`{"lines":%q}`, strings.Repeat("x", maxBatchDiagnosisBytes)))
	_, err = identifyBatchJournal(ctx, conn, identifyBatchRequest{Action: "finish-slot", Actor: "web", TaskID: id, Slot: 0,
		Status: "failed", Code: "no-echo", Diagnosis: big})
	checkDesktopFailure(t, err, 413)
	if _, stored := readBatchResult(t, conn, id); len(stored.Slots) != 0 {
		t.Fatalf("a refused diagnosis must not store a receipt: %+v", stored.Slots)
	}

	// validBatchResultSize enforces 413 on the receipt, diagnosis and whole result.
	receipt := identifyBatchReceipt{Slot: 0, Controller: "FixtureController", Status: "failed",
		Rotation: &identifyBatchRotation{BlockedBy: []string{strings.Repeat("b", maxBatchReceiptBytes)}}}
	_, err = validBatchResultSize(identifyBatchResult{Slots: []identifyBatchReceipt{receipt}})
	checkDesktopFailure(t, err, 413)
	receipt = identifyBatchReceipt{Slot: 0, Status: "failed",
		Diagnosis: json.RawMessage(fmt.Sprintf(`{"x":%q}`, strings.Repeat("d", maxBatchDiagnosisBytes)))}
	_, err = validBatchResultSize(identifyBatchResult{Slots: []identifyBatchReceipt{receipt}})
	checkDesktopFailure(t, err, 413)
	var slots []identifyBatchReceipt
	for i := 0; i < 16; i++ {
		slots = append(slots, identifyBatchReceipt{Slot: i % 4, Status: "failed",
			Diagnosis: json.RawMessage(fmt.Sprintf(`{"x":%q}`, strings.Repeat("d", 4000)))})
	}
	_, err = validBatchResultSize(identifyBatchResult{Slots: slots})
	checkDesktopFailure(t, err, 413)

	// A save that would exceed the limit leaves the stored state unchanged.
	_, err = boardTransaction(ctx, conn, func(tx *sql.Tx) (bool, error) {
		task, err := readRunningIdentifyBatch(ctx, tx, id, false)
		if err != nil {
			return false, err
		}
		task.Result.Slots = slots
		return false, saveIdentifyBatch(ctx, tx, &task, desktopJournalTime())
	})
	checkDesktopFailure(t, err, 413)
	_, result := readBatchResult(t, conn, id)
	if len(result.Slots) != 0 {
		t.Fatalf("an oversize save must roll back: %d", len(result.Slots))
	}
}

// TestIdentifyBatchPrepareAfterFirstSlotDoesNotSetCleanup is a regression
// test for the bug where identifyBatchPrepare set cleanup_confirmed=false for
// any slot prepared after the batch outcome left "not-issued", causing startup
// recovery to move the slot's holds to recovery state even though no command
// was ever sent for that slot.
//
// The fix is in startup recovery (board_journal.go): when the batch binding
// shows the current slot's controller result is empty, the slot was not issued
// a command and its holds must be released, regardless of the batch-level
// outcome and the value of cleanup_confirmed.
func TestIdentifyBatchPrepareAfterFirstSlotDoesNotSetCleanup(t *testing.T) {
	conn, req := identifyBatchFixture(t)
	// release the fixture lease so the slot-1 prior board passes its idle check
	releaseFixtureLease(t, conn)
	id := acceptAndClaimBatch(t, conn, req)
	// Fully probe slot 0: outcome advances to "acknowledged" then the slot is
	// released, setting cleanup_confirmed=true temporarily.
	probeBatchSlot(t, conn, id, req.ClientID, twoSlotProbes()[0])
	// Prepare slot 1 without sending a controller command.
	reply := batchJournalOK(t, conn, identifyBatchRequest{Action: "prepare-slot", Actor: "web", TaskID: id, Slot: 1})
	if reply.Proceed == nil || !*reply.Proceed {
		t.Fatalf("slot 1 was not prepared: %+v", reply)
	}
	// A crash at this point must release the slot-1 holds at startup, not
	// move them to recovery state. The batch outcome is "acknowledged" from
	// slot 0, but no command has been sent for slot 1.
	if count, err := RecoverBoard(t.Context(), conn); err != nil || count != 1 {
		t.Fatalf("startup recovery: %d %v", count, err)
	}
	if batchHolds(t, conn, id, "recovery") != 0 || batchHolds(t, conn, id, "active") != 0 {
		t.Fatal("an unissued second slot must be released at startup, not held for recovery")
	}
}

// TestIdentifyBatchFinishWithNoCommandSetsCleanupForRecovery is a regression
// test for the bug where identifyBatchFinish did not record cleanup_confirmed
// when the current slot had no controller result and release was false. Without
// that field, planRecovery returned "missing" and the slot's holds could never
// be released through manual recovery.
func TestIdentifyBatchFinishWithNoCommandSetsCleanupForRecovery(t *testing.T) {
	conn, req := identifyBatchFixture(t)
	req.Slots = req.Slots[:1] // single slot, no prior serial
	id := acceptAndClaimBatch(t, conn, req)
	batchJournalOK(t, conn, identifyBatchRequest{Action: "prepare-slot", Actor: "web", TaskID: id, Slot: 0})
	// Fail without stating cleanup and with no controller result at all.
	// release is false because CleanupStated is nil.
	batchJournalOK(t, conn, identifyBatchRequest{Action: "fail", Actor: "web", TaskID: id, Error: "worker restarted"})
	state, result := readBatchResult(t, conn, id)
	if state != "failed" {
		t.Fatalf("expected failed state, got %s", state)
	}
	// cleanup_confirmed must be false so planRecovery can release the holds.
	if result.Cleanup == nil || *result.Cleanup {
		t.Fatalf("finish with no command and release=false must set cleanup_confirmed=false; got %v", result.Cleanup)
	}
	if batchHolds(t, conn, id, "recovery") == 0 {
		t.Fatal("slot holds must be in recovery state")
	}
	// Manual recovery must succeed: planRecovery sees cleanup_confirmed=false
	// and returns "release", so the holds can be dropped.
	confirmBatchRecovery(t, conn, id)
}

func TestIdentifyBatchRegistryProtocolRoute(t *testing.T) {
	conn, req := identifyBatchFixture(t)
	ctx := t.Context()
	header := registryHeader{Version: RegistryProtocolVersion, Sequence: 3, Operation: "identify-batch"}
	line, err := json.Marshal(struct {
		registryHeader
		identifyBatchRequest
	}{header, req})
	if err != nil {
		t.Fatal(err)
	}
	handlers := &boardRegistryHandlers{identifyBatch: func(ctx context.Context, r identifyBatchRequest) (identifyBatchReply, error) {
		return identifyBatchJournal(ctx, conn, r)
	}}
	wire, err := handleRegistryRequest(ctx, header, line, nil, nil, nil, handlers, nil)
	if err != nil || wire.Status != 200 || wire.IdentifyBatch == nil || wire.IdentifyBatch.TaskID == nil {
		t.Fatalf("identify-batch route: %+v %v", wire, err)
	}
	busy := req
	busy.RequestID, busy.Capacity = "batch-busy", &workerCapacity{Active: 2, Limit: 2}
	line, _ = json.Marshal(struct {
		registryHeader
		identifyBatchRequest
	}{header, busy})
	wire, err = handleRegistryRequest(ctx, header, line, nil, nil, nil, handlers, nil)
	if err != nil || wire.Status != 429 {
		t.Fatalf("busy worker must be refused before the registry: %+v %v", wire, err)
	}
}

func TestIdentifyBatchSlotDiagnosis(t *testing.T) {
	conn, req := identifyBatchFixture(t)
	releaseFixtureLease(t, conn)
	probe := twoSlotProbes()[0]
	id := probeOneSlotForBind(t, conn, req, probe)
	e := identityEvidence()
	e.AnyUART, e.UART, e.Identity.Serial = true, nil, probe.serial
	_, before := readBatchResult(t, conn, id)
	if first, ok := decodeWiringDiagnosis(before.receipt(probe.slot).Diagnosis); !ok || first.Code != "unknown" {
		t.Fatalf("unexpected first pass diagnosis: %+v", first)
	}
	d, err := classifyWiringDiagnosis(e)
	if err != nil || d.Code != "ok" || d.UARTPort != e.Echo.Consoles[0].Dev {
		t.Fatalf("diagnosis %+v: %v", d, err)
	}
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	record := identifyBatchRequest{Action: "slot-diagnosis", Actor: "web", TaskID: id, Slot: probe.slot, Diagnosis: raw}
	_, err = identifyBatchJournal(t.Context(), conn, record)
	checkDesktopFailure(t, err, 409)
	batchJournalOK(t, conn, batchBindRequest(id, probe, []string{probe.echo}, batchPending))
	for status, invalid := range map[int]string{400: "{}", 413: strings.Repeat("x", maxBatchDiagnosisBytes+1)} {
		bad := record
		bad.Diagnosis = json.RawMessage(invalid)
		_, err = identifyBatchJournal(t.Context(), conn, bad)
		checkDesktopFailure(t, err, status)
	}
	reply := batchJournalOK(t, conn, record)
	if ack, _ := json.Marshal(reply); string(ack) != `{"changed":true}` {
		t.Fatalf("unexpected acknowledgement %s", ack)
	}
	batchJournalOK(t, conn, identifyBatchRequest{Action: "complete", Actor: "web", TaskID: id})
	_, result := readBatchResult(t, conn, id)
	if got, ok := decodeWiringDiagnosis(result.receipt(probe.slot).Diagnosis); !ok || got.Code != "ok" ||
		got.UARTPort != d.UARTPort || got.Checks[len(got.Checks)-1].Code != "binding-done" {
		t.Fatalf("archived diagnosis %+v", got)
	}
}

func TestWiringUniqueEchoOnly(t *testing.T) {
	for _, status := range []string{"other", "ambiguous", "none"} {
		e := identityEvidence()
		e.AnyUART, e.UART, e.Echo.Status = true, nil, status
		if status == "none" {
			e.Echo.Consoles = nil
		}
		if d, err := classifyWiringDiagnosis(e); err != nil || d.UARTPort != "" {
			t.Fatalf("%s: %+v %v", status, d, err)
		}
	}
}

func TestIdentifyBatchFailureMessage(t *testing.T) {
	conn, req := identifyBatchFixture(t)
	req.Slots = req.Slots[:1]
	id := acceptAndClaimBatch(t, conn, req)
	batchJournalOK(t, conn, identifyBatchRequest{Action: "prepare-slot", Actor: "web", TaskID: id, Slot: 0})
	finish := identifyBatchRequest{Action: "finish-slot", Actor: "web", TaskID: id, Slot: 0,
		Status: "failed", Code: "control-not-sent"}
	for _, bad := range []string{"bad\nline", "bad\u007f", strings.Repeat("板", 86)} {
		finish.Error = bad
		_, err := identifyBatchJournal(t.Context(), conn, finish)
		checkDesktopFailure(t, err, 400)
	}
	finish.Error = strings.Repeat("板", 85) + "!"
	batchJournalOK(t, conn, finish)
	_, result := readBatchResult(t, conn, id)
	if got := result.receipt(0); got.Message != finish.Error || got.Code != finish.Code {
		t.Fatalf("failure cause lost: %+v", got)
	}
}

func TestIdentifyBatchRestoreErrorBytes(t *testing.T) {
	conn, req := identifyBatchFixture(t)
	releaseFixtureLease(t, conn)
	probe := twoSlotProbes()[0]
	id := probeOneSlotForBind(t, conn, req, probe)
	batchJournalOK(t, conn, batchBindRequest(id, probe, []string{probe.echo}, batchPending))
	message := strings.Repeat("板", 170) + "!!"
	restore := `{"result":"failed","error":"` + message + `"}`
	batchJournalOK(t, conn, identifyBatchRequest{Action: "restore-slot", Actor: "web", TaskID: id, Slot: 0,
		Restore: json.RawMessage(restore)})
	_, result := readBatchResult(t, conn, id)
	if result.receipt(0).Restore.Error != message {
		t.Fatal("lost restore error")
	}
	if !(identifyBatchRestore{Result: "reset", Requested: true}).valid(false) {
		t.Fatal("legacy reset without verification rejected")
	}
}

func TestIdentifyBatchRestoreInterrupted(t *testing.T) {
	for _, mode := range []string{"fail", "restart", "archived", "unconfirmed", "mismatched"} {
		t.Run(mode, func(t *testing.T) {
			conn, req := identifyBatchFixture(t)
			req.RestoreOS = true
			releaseFixtureLease(t, conn)
			probe := twoSlotProbes()[0]
			id := probeOneSlotForBind(t, conn, req, probe)
			batchJournalOK(t, conn, batchBindRequest(id, probe, []string{probe.echo}, batchPending))
			batchJournalOK(t, conn, identifyBatchRequest{Action: "slot-binding", Actor: "web", TaskID: id, Slot: 0,
				SlotSave: json.RawMessage(`{"state":"saved","revision":"` + strings.Repeat("a", 64) + `"}`)})
			row := identifyBatchProgressSlot{Slot: 0, Status: "bound", Serial: probe.serial}
			if mode != "unconfirmed" {
				row.Restore = &identifyBatchRestore{Requested: true, Result: "reset", StartedAt: 10, Verification: "waiting"}
			}
			if mode == "mismatched" {
				row.Serial = "OTHER-BOARD"
			}
			progress, _ := json.Marshal(identifyBatchProgress{Phase: "restoring-board-os", Total: 1,
				Slots: []identifyBatchProgressSlot{row}})
			batchJournalOK(t, conn, identifyBatchRequest{Action: "update", Actor: "web", TaskID: id, Progress: progress})
			if mode == "archived" {
				batchJournalOK(t, conn, identifyBatchRequest{Action: "restore-slot", Actor: "web", TaskID: id,
					Restore: json.RawMessage(`{"requested":true,"result":"reset","started_at":10,"finished_at":12,"verified":true,"verification":"linux","verified_at":11}`)})
			}
			want := "interrupted"
			if mode == "fail" {
				want = "failed"
				batchJournalOK(t, conn, identifyBatchRequest{Action: "fail", Actor: "web", TaskID: id, Error: "worker stopped"})
			} else if count, err := RecoverBoard(t.Context(), conn); err != nil || count != 1 {
				t.Fatalf("restart: %d %v", count, err)
			}
			state, result := readBatchResult(t, conn, id)
			receipt := result.receipt(0)
			if state != want || receipt.Status != "bound" || receipt.SlotBinding.State != "saved" ||
				batchCountRows(t, conn, "SELECT count(*) FROM station_usb_enumeration") != 0 {
				t.Fatalf("lost identification or lock not released: %s %+v", state, receipt)
			}
			var raw string
			var final identifyBatchProgress
			if err := conn.QueryRowContext(t.Context(), "SELECT progress FROM tasks WHERE id=?", id).Scan(&raw); err != nil ||
				json.Unmarshal([]byte(raw), &final) != nil || final.Phase != "batch-finished" || len(final.Slots) != 1 ||
				strings.Contains(raw, "waiting") {
				t.Fatalf("unfinished progress: %s %v", raw, err)
			}
			r := receipt.Restore
			if mode == "unconfirmed" || mode == "mismatched" {
				if r != nil || final.Slots[0].Restore != nil {
					t.Fatal("invented reset")
				}
			} else if r == nil || !r.valid(false) || r.StartedAt != 10 || !r.Requested || r.Result != "reset" ||
				final.Slots[0].Restore == nil || *final.Slots[0].Restore != *r ||
				mode == "archived" && !r.Verified || mode != "archived" && (r.Verified || r.Verification != "not-watched") {
				t.Fatalf("lost reset: %+v %s", r, raw)
			}
		})
	}
}
