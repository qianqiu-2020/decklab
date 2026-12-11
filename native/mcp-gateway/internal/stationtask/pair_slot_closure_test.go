//go:build decklab_registry_slice

package stationtask

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestSerialLoginClosesOnlyTheCurrentPairing(t *testing.T) {
	for _, test := range []struct {
		name    string
		mutate  func(f *pairClosureFixture)
		pairing bool
	}{
		{"current pairing", nil, true},
		{"reenumerated target", func(f *pairClosureFixture) {
			// The document survives, but the target generation moved: the
			// old pairing must not be applied to the new enumeration.
			f.exec(`UPDATE flash_targets SET generation=? WHERE id=?`, strings.Repeat("9", 24), f.target)
		}, false},
		{"other console path", func(f *pairClosureFixture) {
			f.exec(`UPDATE flash_targets SET document=json_set(document,'$.uart_link.by_path',json('"/other"'))
				WHERE id=?`, f.target)
		}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newPairClosureFixture(t, uartIdentifyKind)
			if test.mutate != nil {
				test.mutate(f)
			}
			reply, err := mutateBoardIdentity(t.Context(), f.conn, boardIdentityRequest{
				Action: "bind-uart-identify", IdentifyTaskID: f.task, Serial: "SN-EXAMPLE-9",
				Info: json.RawMessage(`{"serial":"SN-EXAMPLE-9"}`), ConnectionID: &f.connection,
				Path: f.path, Device: "/fixture/tty0"})
			if err != nil || reply.Board == nil {
				t.Fatalf("serial-login binding failed: %+v %v", reply, err)
			}
			if test.pairing {
				if reply.Pairing == nil || reply.Pairing.SlotDigest != strings.Repeat("6", 64) ||
					reply.Pairing.Origin != "http://ha.example.test" || reply.Pairing.SlotKey != "controllerA/1" {
					t.Fatalf("serial login did not close the pairing: %+v", reply.Pairing)
				}
				if f.scalar("SELECT json_extract(document,'$.uart_link.state') FROM flash_targets WHERE id=?", f.target) != "linked" ||
					f.scalar("SELECT json_extract(document,'$.uart_link.serial') FROM flash_targets WHERE id=?", f.target) != "SN-EXAMPLE-9" {
					t.Fatal("the pairing record was not upgraded to linked")
				}
				if f.scalar("SELECT json_extract(result,'$.slot_binding.state') FROM tasks WHERE id=?", f.task) != slotBindingPending {
					t.Fatal("the receipt must say the slot is not saved yet")
				}
				saved := boardTransition{Identify: true, desktopTransition: desktopTransition{TaskID: f.task,
					Event: "slot-binding", Result: json.RawMessage(fmt.Sprintf(`{"state":"saved","revision":%q}`,
						strings.Repeat("d", 64)))}}
				if changed, err := changeBoard(t.Context(), f.conn, saved); err != nil || !changed {
					t.Fatalf("the slot save was not recorded: %t %v", changed, err)
				}
				if f.scalar("SELECT json_extract(result,'$.slot_binding.state') FROM tasks WHERE id=?", f.task) != "saved" {
					t.Fatal("the slot save outcome was not kept")
				}
				if changed, err := changeBoard(t.Context(), f.conn, saved); err == nil || changed {
					t.Fatalf("a second slot save was accepted: %t %v", changed, err)
				}
				// The running identification may save the slot it just bound;
				// any other running task may not be ignored.
				if err := checkControlWiring(t.Context(), f.conn, map[string]bool{"SN-EXAMPLE-9": true},
					[]string{strings.Repeat("6", 64)}, f.task); err != nil {
					t.Fatalf("the bound identification could not save its slot: %v", err)
				}
				if err := checkControlWiring(t.Context(), f.conn, map[string]bool{"SN-EXAMPLE-9": true},
					[]string{strings.Repeat("6", 64)}, strings.Repeat("8", 24)); err == nil {
					t.Fatal("an unrelated task was ignored by the wiring check")
				}
			} else {
				if reply.Pairing != nil {
					t.Fatalf("a stale pairing must be dropped: %+v", reply.Pairing)
				}
			}
		})
	}
}

func TestPendingSSHSlotBindingIsRecordedAndSurvivesCompletion(t *testing.T) {
	f := newPairClosureFixture(t, sshOpenTask)
	ctx := t.Context()
	reply, err := mutateBoardIdentity(ctx, f.conn, boardIdentityRequest{
		Action: "bind-uart-identify", IdentifyTaskID: f.task, Serial: "SN-EXAMPLE-9",
		Info: json.RawMessage(`{"serial":"SN-EXAMPLE-9"}`), ConnectionID: &f.connection,
		Path: f.path, Device: "/fixture/tty0"})
	if err != nil || reply.Board == nil || reply.Pairing == nil {
		t.Fatalf("serial-login pairing failed: %+v %v", reply, err)
	}
	// The slot save marker exists before the collector reports the outcome.
	if f.scalar("SELECT json_extract(result,'$.slot_binding.state') FROM tasks WHERE id=?", f.task) != slotBindingPending {
		t.Fatal("a serial-login identification must offer the pending slot save")
	}
	saved := boardTransition{Identify: true, desktopTransition: desktopTransition{TaskID: f.task,
		Event: "slot-binding", Result: json.RawMessage(fmt.Sprintf(`{"slot_binding":{"state":"saved","revision":%q}}`,
			strings.Repeat("d", 64)))}}
	if changed, err := changeBoard(ctx, f.conn, saved); err != nil || !changed {
		t.Fatalf("the serial-login slot save was not recorded: %t %v", changed, err)
	}
	if f.scalar("SELECT json_extract(result,'$.slot_binding.state') FROM tasks WHERE id=?", f.task) != "saved" {
		t.Fatal("the serial-login slot save outcome was not kept")
	}

	// The SSH session then opens and completes; the archived receipt keeps
	// the slot save outcome instead of replacing it with the session result.
	f.exec(`UPDATE tasks SET progress=? WHERE id=?`,
		`{"phase":"session-ready","done":1,"total":1,"stages":[`+
			`{"phase":"checking-session-target","at_ms":1},{"phase":"session-ready","at_ms":2}]}`, f.task)
	f.exec("CREATE TABLE sessions(sid TEXT PRIMARY KEY,serial,actor,ip,started FLOAT)")
	sid := "ssh" + strings.Repeat("a", 24)
	f.exec("INSERT INTO sessions VALUES(?,?,?,?,?)", sid, "SN-EXAMPLE-9", "web", "192.0.2.10",
		desktopJournalTime())
	complete := boardTransition{TerminalOpen: true, desktopTransition: desktopTransition{TaskID: f.task,
		Event: "complete", Result: json.RawMessage(fmt.Sprintf(
			`{"ok":true,"sid":%q,"serial":"SN-EXAMPLE-9","device_key":"fixture","ip":"192.0.2.10"}`, sid))}}
	if changed, err := changeBoard(ctx, f.conn, complete); err != nil || !changed {
		t.Fatalf("the SSH session did not complete: %t %v", changed, err)
	}
	if f.scalar("SELECT state FROM tasks WHERE id=?", f.task) != "completed" ||
		f.scalar("SELECT json_extract(result,'$.slot_binding.state') FROM tasks WHERE id=?", f.task) != "saved" {
		t.Fatal("completion dropped the slot save outcome from the archived task")
	}
}

type pairClosureFixture struct {
	conn       *sql.Conn
	task       string
	connection string
	path       string
	target     string
	exec       func(string, ...any)
	scalar     func(string, ...any) string
}

func newPairClosureFixture(t *testing.T, kind string) *pairClosureFixture {
	t.Helper()
	conn, admission, change := pendingUARTIdentifyFixture(t)
	ctx := t.Context()
	f := &pairClosureFixture{conn: conn, task: change.TaskID, connection: admission.ConnectionID,
		path: admission.Identify.Path, target: strings.Repeat("b", 24)}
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
	addUARTIdentityRegistryColumns(t, conn)
	for _, statement := range []string{
		"CREATE TABLE attachment_labels(port TEXT PRIMARY KEY,label TEXT)",
		"CREATE TABLE transfer_artifacts(id TEXT PRIMARY KEY,serial,task_id)",
		"ALTER TABLE connection_identities ADD COLUMN identified REAL",
		"ALTER TABLE flash_targets ADD COLUMN generation TEXT",
		"ALTER TABLE flash_targets ADD COLUMN document TEXT",
		"ALTER TABLE flash_targets ADD COLUMN seen REAL",
		"ALTER TABLE flash_targets ADD COLUMN present INTEGER",
	} {
		f.exec(statement)
	}
	link, err := json.Marshal(map[string]any{"state": "paired", "connection_id": admission.ConnectionID,
		"by_path": admission.Identify.Path, "seen": desktopJournalTime(),
		"target_generation": strings.Repeat("c", 24),
		"slot_digest":       strings.Repeat("6", 64), "controller": "Fixture", "slot_number": 2,
		"origin": "http://ha.example.test", "slot_key": "controllerA/1", "name": "Fixture", "area": "desk",
		"entities": map[string]string{"reset": "switch.ctrl_board_1_reset",
			"enter-download": "button.ctrl_board_1_fastboot_mode"}})
	if err != nil {
		t.Fatal(err)
	}
	f.exec(`INSERT INTO flash_targets(id,serial,generation,document,seen,present) VALUES(?,NULL,?,?,?,1)`,
		f.target, strings.Repeat("c", 24),
		fmt.Sprintf(`{"device":{"port_path":[1,2,3],"usb_address":7,"vendor_id":13852},"endpoint":"1.2.3","uart_link":%s}`, link),
		desktopJournalTime())
	change = boardTransition{Identify: true, desktopTransition: desktopTransition{TaskID: change.TaskID, Event: "update"},
		Progress: json.RawMessage(`{"phase":"applying-probe-result","done":0,"total":1,
			"stages":[{"phase":"reading-probe-result","at_ms":2},{"phase":"applying-probe-result","at_ms":3}]}`)}
	if kind == sshOpenTask {
		// A pending serial-login task stores terminal progress and keeps
		// _task_outcome=issued until its session opens.
		f.exec("UPDATE tasks SET kind=?,progress=? WHERE id=?", sshOpenTask,
			`{"phase":"applying-probe-result","done":0,"total":1,"stages":[`+
				`{"phase":"checking-session-target","at_ms":1},`+
				`{"phase":"reading-probe-result","at_ms":2},`+
				`{"phase":"applying-probe-result","at_ms":3}]}`, change.TaskID)
	} else if changed, err := changeBoard(ctx, conn, change); err != nil || !changed {
		t.Fatalf("could not record the probe result: %t %v", changed, err)
	}
	if state := f.scalar("SELECT json_extract(document,'$.uart_link.state') FROM flash_targets WHERE id=?", f.target); state != "paired" {
		t.Fatalf("closure fixture did not keep the pairing: %q", state)
	}
	return f
}
