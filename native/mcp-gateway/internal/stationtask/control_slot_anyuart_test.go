//go:build decklab_registry_slice

package stationtask

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// slotAnyUARTFixture is the registry of checkSlotEEPROMProof with one
// running slot task that was admitted with an admission key instead of a
// preselected UART. The child EEPROM reader is accepted and issued.
type slotAnyUARTFixture struct {
	conn    *sql.Conn
	reader  flashPrepareRequest
	req     boardAdmission
	parent  string
	key     string
	exec    func(string, ...any)
	scalar  func(string, ...any) string
	control controlDownloadRequest
}

const anyUARTEcho = "555555555555555555555555"

// prior is the bound board of a verification; "" is an identification.
func newSlotAnyUARTFixture(t *testing.T, prior string) *slotAnyUARTFixture {
	t.Helper()
	conn, reader := flashEEPROMFixture(t)
	ctx := t.Context()
	f := &slotAnyUARTFixture{conn: conn, reader: reader, key: strings.Repeat("3", 24)}
	f.exec = func(statement string, args ...any) {
		t.Helper()
		if _, err := conn.ExecContext(ctx, statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	f.scalar = func(query string, args ...any) string {
		t.Helper()
		var value sql.NullString
		if err := conn.QueryRowContext(ctx, query, args...).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value.String
	}
	for _, statement := range []string{
		"ALTER TABLE boards ADD COLUMN label TEXT",
		"ALTER TABLE boards ADD COLUMN info TEXT",
		"ALTER TABLE boards ADD COLUMN first_seen REAL",
		"ALTER TABLE boards ADD COLUMN last_seen REAL",
		"ALTER TABLE boards ADD COLUMN last_path TEXT",
		"ALTER TABLE boards ADD COLUMN last_dev TEXT",
		"ALTER TABLE connection_identities ADD COLUMN identified REAL",
		"CREATE TABLE attachment_labels(port TEXT PRIMARY KEY,label TEXT)",
		"CREATE TABLE transfer_artifacts(id TEXT PRIMARY KEY,serial,task_id)",
		"UPDATE flash_targets SET serial=NULL,present=0",
		// The prior board of a verification is idle.
		"UPDATE board_input_owners SET state='released'",
	} {
		f.exec(statement)
	}
	slot := &slotControlAdmission{SlotDigest: strings.Repeat("6", 64), Controller: "Fixture", SlotNumber: 2, AnyUART: true}
	if prior != "" {
		slot.Verify, slot.PriorSerial = true, prior
		f.exec(`INSERT INTO boards(serial,label,info) VALUES(?,'fixture-label','{}')`, prior)
		f.exec("INSERT INTO connection_identities(connection_id,serial) VALUES(?,?)", anyUARTEcho, prior)
	}
	f.req = boardAdmission{desktopAdmission: desktopAdmission{Actor: "web", ClientID: reader.ClientID,
		ConnectionID: f.key, RequestID: "fixture-anyuart-parent", InputDigest: strings.Repeat("d", 64), Limit: 3},
		Kind: controlDownloadKind, SlotControl: slot}
	f.parent = claimBoardJournalTask(t, conn, f.req)
	for _, transition := range [][3]string{
		{"update", pendingSlotPrepared, ""}, {"issue", "", ""}, {"update", pendingSlotAcknowledged, "acknowledged"},
	} {
		if changed, err := pendingSlotTransition(t, conn, f.parent, transition[0], transition[1], transition[2]); err != nil || !changed {
			t.Fatalf("slot stage %s: %t %v", transition[0], changed, err)
		}
	}
	f.exec("UPDATE flash_targets SET seen=?,present=1", desktopJournalTime())
	f.reader.ParentTaskID, f.reader.RequestID = f.parent, "identify-usb-"+f.parent
	flashEEPROMCall(t, conn, f.reader, "accept")
	f.reader.ParentTaskID = ""
	flashEEPROMCall(t, conn, f.reader, "issue")
	f.control = controlDownloadRequest{Action: "bind-uart", TaskID: f.parent, Actor: "web", Connection: anyUARTEcho}
	return f
}

func (f *slotAnyUARTFixture) finishReader(t *testing.T, connection string) error {
	t.Helper()
	reader := f.reader
	reader.Cleanup, reader.Result, reader.Action = true, eepromContentsFixture(), "finish"
	reader.Observation = json.RawMessage(fmt.Sprintf(`{"connection_id":%q,"serial":"SERIAL-DUPLICATED","device":%s}`,
		connection, reader.Selector))
	_, err := flashEEPROMJournal(t.Context(), f.conn, reader)
	return err
}

// storeDiagnosis records a diagnosis on the running task, as the collector
// does before bind-slot-control or slot-verified.
func (f *slotAnyUARTFixture) storeDiagnosis(t *testing.T) string {
	t.Helper()
	d, err := classifyWiringDiagnosis(identityEvidence())
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	f.exec("UPDATE tasks SET result=json_set(result,'$.diagnosis',json(?)) WHERE id=?", string(encoded), f.parent)
	return d.Code
}

// archived checks that the completed task's stored result keeps the
// diagnosis and the echoing UART.
func (f *slotAnyUARTFixture) archived(t *testing.T, code, uart string) {
	t.Helper()
	if got := f.scalar("SELECT json_extract(result,'$.diagnosis.code') FROM tasks WHERE id=?", f.parent); got != code {
		t.Fatalf("archived diagnosis code = %q, want %q", got, code)
	}
	if got := f.scalar("SELECT json_extract(result,'$.uart_connection_id') FROM tasks WHERE id=?", f.parent); got != uart {
		t.Fatalf("archived UART = %q, want %q", got, uart)
	}
}

func (f *slotAnyUARTFixture) holds(t *testing.T) []string {
	t.Helper()
	rows, err := f.conn.QueryContext(t.Context(), "SELECT resource FROM flash_resource_holds WHERE task_id=? ORDER BY resource", f.parent)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var holds []string
	for rows.Next() {
		var resource string
		if err := rows.Scan(&resource); err != nil {
			t.Fatal(err)
		}
		holds = append(holds, resource)
	}
	return holds
}

func TestSlotIdentificationWithoutPreselectedUARTBindsOnlyTheEchoingUART(t *testing.T) {
	f := newSlotAnyUARTFixture(t, "")
	ctx := t.Context()
	if mode := f.scalar("SELECT mode FROM station_usb_enumeration WHERE task_id=?", f.parent); mode != "exclusive" {
		t.Fatalf("slot identification must hold the exclusive enumeration lock: %q", mode)
	}
	// The reader cannot finish before the echoing UART was recorded.
	checkDesktopFailure(t, f.finishReader(t, f.key), 409)

	// A UART that already belongs to a board is never the target.
	f.exec("INSERT INTO connection_identities(connection_id,serial) VALUES(?,?)", strings.Repeat("7", 24), "mock-board")
	bound := f.control
	bound.Connection = strings.Repeat("7", 24)
	_, err := controlDownloadJournal(ctx, f.conn, bound)
	checkDesktopFailure(t, err, 409)
	// The admission key is not a UART.
	key := f.control
	key.Connection = f.key
	_, err = controlDownloadJournal(ctx, f.conn, key)
	checkDesktopFailure(t, err, 409)

	if _, err := controlDownloadJournal(ctx, f.conn, f.control); err != nil {
		t.Fatalf("unique echo UART was refused: %v", err)
	}
	if got, want := strings.Join(f.holds(t), " "), "control-slot:"+strings.Repeat("6", 64)+" control-uart:"+anyUARTEcho; got != want {
		t.Fatalf("admission key reservation did not move to the echoing UART: %q", got)
	}
	// One echoing UART per task.
	_, err = controlDownloadJournal(ctx, f.conn, f.control)
	checkDesktopFailure(t, err, 409)

	// The reader proves the link on the echoing UART, not on the key.
	checkDesktopFailure(t, f.finishReader(t, f.key), 409)
	if err := f.finishReader(t, anyUARTEcho); err != nil {
		t.Fatalf("reader on the echoing UART was refused: %v", err)
	}
	binding := boardIdentityRequest{Action: "bind-slot-control", Serial: "SERIAL-DUPLICATED", Path: "uart-fixture",
		Device: "/fixture/uart", ConnectionID: new(string), SlotTaskID: f.parent,
		Info: json.RawMessage(`{"serial":"SERIAL-DUPLICATED","serial_source":"usb-link","identity_status":"confirmed"}`)}
	*binding.ConnectionID = f.key
	_, err = mutateBoardIdentity(ctx, f.conn, binding)
	checkDesktopFailure(t, err, 409)
	*binding.ConnectionID = anyUARTEcho
	code := f.storeDiagnosis(t)
	if committed, err := mutateBoardIdentity(ctx, f.conn, binding); err != nil || committed.Board == nil {
		t.Fatalf("binding the echoing UART failed: %+v %v", committed, err)
	}
	f.archived(t, code, anyUARTEcho)
	if owner := f.scalar("SELECT serial FROM connection_identities WHERE connection_id=?", anyUARTEcho); owner != "SERIAL-DUPLICATED" {
		t.Fatalf("echoing UART was not bound: %q", owner)
	}
	if f.scalar("SELECT state FROM tasks WHERE id=?", f.parent) != "completed" || len(f.holds(t)) != 0 ||
		f.scalar("SELECT count(*) FROM station_usb_enumeration WHERE task_id=?", f.parent) != "0" {
		t.Fatal("identification did not complete and release its holds and enumeration lock")
	}
	if state := f.scalar("SELECT json_extract(result,'$.slot_binding.state') FROM tasks WHERE id=?", f.parent); state != "pending-save" {
		t.Fatalf("receipt must say the slot is not saved yet: %q", state)
	}

	// The automatic slot save is recorded exactly once, without touching the identity.
	record := controlDownloadRequest{Action: "slot-binding", TaskID: f.parent, Actor: "web", Serial: "SERIAL-DUPLICATED",
		Observation: json.RawMessage(`{"state":"identity-bound-slot-unsaved","reason":"invented"}`)}
	_, err = controlDownloadJournal(ctx, f.conn, record)
	checkDesktopFailure(t, err, 400)
	record.Observation = json.RawMessage(`{"state":"identity-bound-slot-unsaved","reason":"revision-conflict"}`)
	wrong := record
	wrong.Serial = "mock-board"
	_, err = controlDownloadJournal(ctx, f.conn, wrong)
	checkDesktopFailure(t, err, 409)
	if _, err := controlDownloadJournal(ctx, f.conn, record); err != nil {
		t.Fatalf("pending-save result was refused: %v", err)
	}
	_, err = controlDownloadJournal(ctx, f.conn, record)
	checkDesktopFailure(t, err, 409)
	if reason := f.scalar("SELECT json_extract(result,'$.slot_binding.reason') FROM tasks WHERE id=?", f.parent); reason != "revision-conflict" {
		t.Fatalf("pending-save reason was not kept: %q", reason)
	}
	if owner := f.scalar("SELECT serial FROM connection_identities WHERE connection_id=?", anyUARTEcho); owner != "SERIAL-DUPLICATED" {
		t.Fatal("a failed slot save must not undo the identity binding")
	}
}

func TestSlotIdentificationWithoutTheExclusiveLockMustPreselectTheUART(t *testing.T) {
	f := newSlotAnyUARTFixture(t, "")
	// A task whose exclusive participation is gone (for example after a
	// rollback and restart sweep) may not pick a UART by echo.
	f.exec("DELETE FROM station_usb_enumeration WHERE task_id=?", f.parent)
	_, err := controlDownloadJournal(t.Context(), f.conn, f.control)
	checkDesktopFailure(t, err, 409)
	if !strings.Contains(err.Error(), "exclusive USB enumeration lock") {
		t.Fatalf("refusal must name the missing lock: %v", err)
	}
	f.exec("INSERT INTO station_usb_enumeration VALUES(?,'shared',1)", f.parent)
	_, err = controlDownloadJournal(t.Context(), f.conn, f.control)
	checkDesktopFailure(t, err, 409)
	if holds := f.holds(t); len(holds) != 2 || !strings.HasSuffix(holds[1], f.key) {
		t.Fatalf("refused bind-uart moved a reservation: %v", holds)
	}
}

func TestSlotVerificationWritesOnlyTheVerifiedEvent(t *testing.T) {
	for _, mode := range []string{"uart-echo", "usb-serial"} {
		t.Run(mode, func(t *testing.T) {
			f := newSlotAnyUARTFixture(t, "SERIAL-DUPLICATED")
			ctx := t.Context()
			connection := ""
			if mode == "uart-echo" {
				// Verification only accepts the bound board's own UART.
				f.exec("INSERT INTO connection_identities(connection_id,serial) VALUES(?,?)", strings.Repeat("7", 24), "mock-board")
				other := f.control
				other.Connection = strings.Repeat("7", 24)
				_, err := controlDownloadJournal(ctx, f.conn, other)
				checkDesktopFailure(t, err, 409)
				if _, err := controlDownloadJournal(ctx, f.conn, f.control); err != nil {
					t.Fatalf("bound board's own UART was refused: %v", err)
				}
				connection = anyUARTEcho
			}
			if err := f.finishReader(t, connection); err != nil {
				t.Fatalf("verification reader was refused: %v", err)
			}
			identities := f.scalar("SELECT group_concat(connection_id||'='||serial) FROM connection_identities")
			events := f.scalar("SELECT count(*) FROM events")
			bind := boardIdentityRequest{Action: "bind-slot-control", Serial: "SERIAL-DUPLICATED", Path: "uart-fixture",
				Device: "/fixture/uart", ConnectionID: new(string), SlotTaskID: f.parent,
				Info: json.RawMessage(`{"serial":"SERIAL-DUPLICATED"}`)}
			*bind.ConnectionID = anyUARTEcho
			_, err := mutateBoardIdentity(ctx, f.conn, bind)
			checkDesktopFailure(t, err, 409) // A verification never binds.

			verified := boardIdentityRequest{Action: "record-identification", Serial: "SERIAL-DUPLICATED",
				SourceEvent: "slot-verified", Path: "uart-fixture"}
			_, err = mutateBoardIdentity(ctx, f.conn, verified)
			checkDesktopFailure(t, err, 400) // The event names its task.
			verified.SlotTaskID = f.parent
			wrong := verified
			wrong.Serial = "mock-board"
			_, err = mutateBoardIdentity(ctx, f.conn, wrong)
			checkDesktopFailure(t, err, 409)
			if mode == "uart-echo" {
				verified.ConnectionID = new(string)
				*verified.ConnectionID = anyUARTEcho
			}
			code := f.storeDiagnosis(t)
			if reply, err := mutateBoardIdentity(ctx, f.conn, verified); err != nil || reply.Changed == nil || !*reply.Changed {
				t.Fatalf("verification was not recorded: %+v %v", reply, err)
			}
			f.archived(t, code, connection)
			if f.scalar("SELECT state FROM tasks WHERE id=?", f.parent) != "completed" || len(f.holds(t)) != 0 ||
				f.scalar("SELECT count(*) FROM station_usb_enumeration WHERE task_id=?", f.parent) != "0" {
				t.Fatal("verification did not complete and release its holds and enumeration lock")
			}
			if by := f.scalar("SELECT json_extract(result,'$.verified_by') FROM tasks WHERE id=?", f.parent); by != mode {
				t.Fatalf("verified_by = %q", by)
			}
			if f.scalar("SELECT group_concat(connection_id||'='||serial) FROM connection_identities") != identities {
				t.Fatal("a verification changed a connection identity")
			}
			if f.scalar("SELECT count(*) FROM events") != fmt.Sprint(mustAtoi(t, events)+1) ||
				f.scalar("SELECT action FROM events ORDER BY id DESC LIMIT 1") != "slot-verified" {
				t.Fatal("verification must add exactly one slot-verified event")
			}
			if f.scalar("SELECT json_type(result,'$.slot_binding') FROM tasks WHERE id=?", f.parent) != "" {
				t.Fatal("a verification has no slot save")
			}
		})
	}
}

func TestSlotVerificationRejectsAnotherSerialWithoutTouchingTheBinding(t *testing.T) {
	// The slot is bound to SN-EXAMPLE-2 but the USB side reads SERIAL-DUPLICATED.
	f := newSlotAnyUARTFixture(t, "SN-EXAMPLE-2")
	if err := f.finishReader(t, ""); err != nil {
		t.Fatal(err)
	}
	for _, serial := range []string{"SN-EXAMPLE-2", "SERIAL-DUPLICATED"} {
		verified := boardIdentityRequest{Action: "record-identification", Serial: serial,
			SourceEvent: "slot-verified", SlotTaskID: f.parent}
		_, err := mutateBoardIdentity(t.Context(), f.conn, verified)
		checkDesktopFailure(t, err, 409)
	}
	if f.scalar("SELECT count(*) FROM events WHERE action='slot-verified'") != "0" ||
		f.scalar("SELECT state FROM tasks WHERE id=?", f.parent) != "running" {
		t.Fatal("a mismatched verification recorded success")
	}
}

func TestSlotVerificationReportsActualBlockerEvenWithAnExecutionLease(t *testing.T) {
	conn, req, previous := setupPendingSlot(t)
	ctx := t.Context()
	req.SlotControl.AnyUART, req.SlotControl.Verify, req.SlotControl.PriorSerial = true, true, previous
	assertBlocked := func(want string) {
		t.Helper()
		_, failure := acceptBoard(ctx, conn, req)
		checkDesktopFailure(t, failure, 423)
		reply, err := operationReply(registryReply{}, failure)
		if err != nil || reply.BlockingTaskID != want {
			t.Fatalf("blocked by %q, want %q: %v", reply.BlockingTaskID, want, err)
		}
	}
	assertBlocked("") // A lease by itself is not evidence of a running task.
	id := strings.Repeat("a", 24)
	if _, err := conn.ExecContext(ctx, "INSERT INTO tasks VALUES(?, 'adb-command','shared-agent/fixture','c','running','{}','{}','',1,1,0)", id); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, "INSERT INTO flash_resource_holds VALUES(?, ?, 'active', 1)", "board:"+previous, id); err != nil {
		t.Fatal(err)
	}
	assertBlocked(id)
	if _, err := conn.ExecContext(ctx, "DELETE FROM flash_resource_holds WHERE task_id=?", id); err != nil {
		t.Fatal(err)
	}
	assertBlocked("")
}

func TestSlotVerificationAdmissionKeepsOccupiedAndReceiptRules(t *testing.T) {
	conn, req, previous := setupPendingSlot(t)
	ctx := t.Context()
	req.SlotControl.AnyUART, req.SlotControl.Verify, req.SlotControl.PriorSerial = true, true, previous
	// The bound board still has a running execution lease: 423 names no task
	// but refuses before any controller command.
	_, err := acceptBoard(ctx, conn, req)
	checkDesktopFailure(t, err, 423)
	if _, err := conn.ExecContext(ctx, "UPDATE board_input_owners SET state='released' WHERE serial=?", previous); err != nil {
		t.Fatal(err)
	}
	// A running task on the board blocks with its ID.
	busy, err := conn.ExecContext(ctx, `INSERT INTO tasks VALUES('busy-board-task','serial-command','web','c','running','{}','{}','',1,1,0)`)
	if err != nil || busy == nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, "INSERT INTO flash_resource_holds VALUES(?, 'busy-board-task', 'active', 1)", "board:"+previous); err != nil {
		t.Fatal(err)
	}
	_, err = acceptBoard(ctx, conn, req)
	checkDesktopFailure(t, err, 423)
	if _, err := conn.ExecContext(ctx, "DELETE FROM flash_resource_holds WHERE task_id='busy-board-task'"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, "UPDATE tasks SET state='completed' WHERE id='busy-board-task'"); err != nil {
		t.Fatal(err)
	}
	// Verify without a prior board or with a preselected UART is invalid.
	invalid := req
	invalid.SlotControl = &slotControlAdmission{SlotDigest: req.SlotControl.SlotDigest, Controller: "Fixture",
		SlotNumber: 2, Verify: true, PriorSerial: previous}
	_, err = acceptBoard(ctx, conn, invalid)
	checkDesktopFailure(t, err, 400)
	invalid.SlotControl = &slotControlAdmission{SlotDigest: req.SlotControl.SlotDigest, Controller: "Fixture",
		SlotNumber: 2, Verify: true, AnyUART: true}
	_, err = acceptBoard(ctx, conn, invalid)
	checkDesktopFailure(t, err, 400)
	id := claimBoardJournalTask(t, conn, req)
	var mode string
	if err := conn.QueryRowContext(ctx, "SELECT mode FROM station_usb_enumeration WHERE task_id=?", id).Scan(&mode); err != nil ||
		mode != "exclusive" {
		t.Fatalf("verification must hold the exclusive enumeration lock: %q %v", mode, err)
	}
	// A second verification of the same slot is refused with the original task.
	again := req
	again.RequestID, again.ConnectionID = "second-verification", strings.Repeat("4", 24)
	_, err = acceptBoard(ctx, conn, again)
	checkDesktopFailure(t, err, 423)
}

func TestSecondSlotIdentificationWithoutPreselectedUARTIsBlockedWithTheFirstTask(t *testing.T) {
	for _, stage := range []string{"acknowledged", "bound-uart"} {
		t.Run(stage, func(t *testing.T) {
			f := newSlotAnyUARTFixture(t, "")
			if stage == "bound-uart" {
				if _, err := controlDownloadJournal(t.Context(), f.conn, f.control); err != nil {
					t.Fatal(err)
				}
			}
			again := f.req
			again.RequestID, again.ConnectionID = "fixture-anyuart-second", strings.Repeat("4", 24)
			_, err := acceptBoard(t.Context(), f.conn, again)
			checkDesktopFailure(t, err, 423)
			var conflict *resourceTaskConflict
			if !errors.As(err, &conflict) || conflict.TaskID != f.parent {
				t.Fatalf("second identification must name the first task: %#v", err)
			}
			// The control-slot hold of the first task refuses the second one.
			if conflict.Detail != "board or USB endpoint is reserved by another task" {
				t.Fatalf("second identification detail: %q", conflict.Detail)
			}
			if f.scalar("SELECT count(*) FROM tasks WHERE kind=?", controlDownloadKind) != "1" {
				t.Fatal("the refused identification left a task")
			}
		})
	}
}

// v1184View removes what v1.19.184 does not decode, so the current recovery
// computes holds the way v1.19.184 does: from task_targets and the slot
// admission without any_uart, verify or the echoing UART.
func (f *slotAnyUARTFixture) v1184View() {
	f.exec(`UPDATE flash_details SET document=json_remove(document,'$.slot_evidence.uart_connection_id',
		'$.slot_control.any_uart','$.slot_control.verify') WHERE task_id=?`, f.parent)
}

func TestSlotTaskWithoutPreselectedUARTRecoversWithRolledBackResources(t *testing.T) {
	for _, prior := range []string{"", "SERIAL-DUPLICATED"} {
		for _, stage := range []string{"acknowledged", "bound-uart", "reader-finished"} {
			t.Run(fmt.Sprintf("prior=%q/%s", prior, stage), func(t *testing.T) {
				f := newSlotAnyUARTFixture(t, prior)
				ctx := t.Context()
				connection := f.key
				if stage != "acknowledged" {
					if _, err := controlDownloadJournal(ctx, f.conn, f.control); err != nil {
						t.Fatalf("bind-uart: %v", err)
					}
					connection = anyUARTEcho
				}
				if target := f.scalar("SELECT connection_id FROM task_targets WHERE task_id=?", f.parent); target != connection {
					t.Fatalf("task target = %q, want %q", target, connection)
				}
				if stage == "reader-finished" {
					if err := f.finishReader(t, anyUARTEcho); err != nil {
						t.Fatalf("reader: %v", err)
					}
				}
				// A retry of the original request still resolves to this task.
				if replayed, err := acceptBoard(ctx, f.conn, f.req); err != nil || replayed.TaskID != f.parent || !replayed.Replayed {
					t.Fatalf("retry after %s did not replay: %+v %v", stage, replayed, err)
				}
				if held := f.holds(t); !slices.Contains(held, "control-uart:"+connection) {
					t.Fatalf("holds %v do not name control-uart:%s", held, connection)
				}
				f.v1184View()
				if count, err := RecoverBoard(ctx, f.conn); err != nil || count < 1 {
					t.Fatalf("startup recovery: %d %v", count, err)
				}
				recoverTask := func(id string) {
					t.Helper()
					var updated float64
					if err := f.conn.QueryRowContext(ctx, "SELECT updated FROM tasks WHERE id=?", id).Scan(&updated); err != nil {
						t.Fatal(err)
					}
					confirmation := manualRecoveryRequest{TaskID: id, Actor: "web", ExpectedUpdated: &updated, Stopped: true,
						Reason: "worker stopped and controller state inspected"}
					if changed, err := recoverSupportedOperation(ctx, f.conn, confirmation, false, true); err != nil || !changed {
						t.Fatalf("manual recovery of %s after %s: %t %v (holds %v)", id, stage, changed, err, f.holds(t))
					}
				}
				if stage != "reader-finished" {
					// As for a preselected UART, the interrupted reader is
					// recovered before its slot task.
					reader := f.reader
					reader.Attempt, reader.Stopped, reader.Reason = reader.TaskID, true, "original helper stopped"
					flashEEPROMCall(t, f.conn, reader, "recover")
				}
				recoverTask(f.parent)
				if left := f.holds(t); len(left) != 0 {
					t.Fatalf("recovery left holds %v", left)
				}
			})
		}
	}
}

func mustAtoi(t *testing.T, value string) int {
	t.Helper()
	var number int
	if _, err := fmt.Sscan(value, &number); err != nil {
		t.Fatal(err)
	}
	return number
}
