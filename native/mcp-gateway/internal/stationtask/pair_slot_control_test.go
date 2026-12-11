//go:build decklab_registry_slice

package stationtask

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

const pairEchoConnection = "555555555555555555555555"

type pairSlotFixture struct {
	conn       *sql.Conn
	parent     string
	targetID   string
	generation string
	echo       string
	selector   string
	anyUART    bool
	exec       func(string, ...any)
	scalar     func(string, ...any) string
}

func newPairSlotFixture(t *testing.T, anyUART bool) *pairSlotFixture {
	t.Helper()
	conn, board := flashProbeFixture(t)
	ctx := t.Context()
	f := &pairSlotFixture{conn: conn, targetID: strings.Repeat("b", 24), generation: strings.Repeat("c", 24),
		anyUART: anyUART, selector: `{"port_path":[1,2,3],"usb_address":7,"vendor_id":13852}`}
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
	f.exec("UPDATE flash_targets SET serial=NULL, present=0, document=json_set(document,'$.device',json(?)) WHERE id=?",
		f.selector, f.targetID)
	connection := pairEchoConnection
	if anyUART {
		// Without a preselected UART the admission key stands in for the
		// unknown console; the echo names the real one.
		connection = strings.Repeat("3", 24)
	}
	f.echo = pairEchoConnection
	slot := &slotControlAdmission{SlotDigest: strings.Repeat("6", 64), Controller: "Fixture", SlotNumber: 2,
		AnyUART: anyUART}
	f.parent = claimBoardJournalTask(t, conn, boardAdmission{
		desktopAdmission: desktopAdmission{Actor: "web", ClientID: board.ClientID, ConnectionID: connection,
			RequestID: "pair-slot-fixture", InputDigest: strings.Repeat("d", 64), Limit: 4},
		Kind: controlDownloadKind, SlotControl: slot})
	for _, transition := range [][3]string{
		{"update", pendingSlotPrepared, ""}, {"issue", "", ""}, {"update", pendingSlotAcknowledged, "acknowledged"},
	} {
		if changed, err := pendingSlotTransition(t, conn, f.parent, transition[0], transition[1], transition[2]); err != nil || !changed {
			t.Fatalf("slot stage %s: %t %v", transition[0], changed, err)
		}
	}
	f.exec("UPDATE flash_targets SET seen=?,present=1", desktopJournalTime())
	return f
}

func pairEvidence(t *testing.T, anyUART bool, targetID, generation, connection string) json.RawMessage {
	t.Helper()
	console := wiringPort{ConnectionID: connection, Dev: "/fixture/tty", ByPath: "/fixture/by-path/u0"}
	evidence := wiringDiagnosisEvidence{
		Version: 1, Mode: wiringDiagnosisModePairOnly, AnyUART: anyUART,
		Controller: &wiringController{Provider: "home-assistant", Identity: "Fixture", Present: true,
			Transport: "home-assistant"},
		Executor:   &wiringExecutor{Available: true, EEPROMIdentity: false, Capabilities: []string{"ram_boot"}},
		Control:    &wiringControl{Result: "acknowledged", SerialWritten: true},
		BootOutput: []wiringBootOutput{},
		NewUSB: []wiringNewUSB{{TargetID: targetID, TargetGeneration: generation, Endpoint: "1.2.3",
			Mode: "bootrom"}},
		Echo:     &wiringEcho{Sent: true, Status: "unique", Consoles: []wiringPort{console}},
		Identity: &wiringIdentity{Status: "pending"},
		Binding:  &wiringBinding{Status: "requested"},
	}
	if !anyUART {
		evidence.UART = &wiringUART{wiringPort: console, Collecting: true}
	}
	encoded, err := json.Marshal(evidence)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

func (f *pairSlotFixture) pairRequest(t *testing.T) boardIdentityRequest {
	t.Helper()
	connection := f.echo
	return boardIdentityRequest{Action: "pair-slot-control", SlotTaskID: f.parent,
		Path: "/fixture/by-path/u0", Device: "/fixture/tty", ConnectionID: &connection,
		Pair: &slotPairEvidence{TargetID: f.targetID, Generation: f.generation, Selector: f.selector,
			Endpoint: "1.2.3", Evidence: pairEvidence(t, f.anyUART, f.targetID, f.generation, f.echo),
			Origin: "http://ha.example.test", SlotKey: "controllerA/1", SlotName: "Fixture", SlotArea: "desk",
			Entities: &slotPairEntities{Reset: "switch.ctrl_board_1_reset",
				EnterDownload: "button.ctrl_board_1_fastboot_mode"}}}
}

func TestPairSlotControlRecordsOnlyThePairing(t *testing.T) {
	for _, anyUART := range []bool{false, true} {
		t.Run(fmt.Sprintf("any_uart=%t", anyUART), func(t *testing.T) {
			f := newPairSlotFixture(t, anyUART)
			ctx := t.Context()
			boards := f.scalar("SELECT count(*) FROM boards")
			identities := f.scalar("SELECT count(*) FROM connection_identities")
			reply, err := mutateBoardIdentity(ctx, f.conn, f.pairRequest(t))
			if err != nil || reply.Changed == nil || !*reply.Changed || reply.Pairing == nil {
				t.Fatalf("pairing was refused: %+v %v", reply, err)
			}
			if reply.Pairing.SlotDigest != strings.Repeat("6", 64) || reply.Pairing.ByPath != "/fixture/by-path/u0" {
				t.Fatalf("pairing reply lost the slot name: %+v", reply.Pairing)
			}
			if f.scalar("SELECT state FROM tasks WHERE id=?", f.parent) != "completed" ||
				f.scalar("SELECT json_type(result,'$.serial') FROM tasks WHERE id=?", f.parent) != "text" ||
				f.scalar("SELECT result FROM tasks WHERE id=?", f.parent) == "" ||
				f.scalar("SELECT json_extract(result,'$.serial') FROM tasks WHERE id=?", f.parent) != "" {
				t.Fatal("pair-only task must complete with an empty serial")
			}
			if f.scalar("SELECT json_extract(result,'$.diagnosis.code') FROM tasks WHERE id=?", f.parent) != "pair-only-pending-serial" ||
				f.scalar("SELECT json_extract(result,'$.diagnosis.mode') FROM tasks WHERE id=?", f.parent) != "pair-only" {
				t.Fatal("pair-only diagnosis is missing")
			}
			if f.scalar("SELECT json_extract(result,'$.message') FROM tasks WHERE id=?", f.parent) !=
				"已配对串口和 USB，板号待定：请登录串口识别板号" {
				t.Fatal("pair-only receipt lost its Chinese message")
			}
			if f.scalar("SELECT json_extract(result,'$.paired.by_path') FROM tasks WHERE id=?", f.parent) != "/fixture/by-path/u0" ||
				f.scalar("SELECT json_extract(result,'$.paired.slot_digest') FROM tasks WHERE id=?", f.parent) != strings.Repeat("6", 64) {
				t.Fatal("pairing event lost by_path or the slot digest")
			}
			if anyUART && f.scalar("SELECT json_extract(result,'$.uart_connection_id') FROM tasks WHERE id=?", f.parent) != f.echo {
				t.Fatal("an identification without a preselected UART must name the echoing UART")
			}
			link := f.scalar("SELECT json_extract(document,'$.uart_link.state') FROM flash_targets WHERE id=?", f.targetID)
			if link != "paired" ||
				f.scalar("SELECT json_extract(document,'$.uart_link.connection_id') FROM flash_targets WHERE id=?", f.targetID) != f.echo ||
				f.scalar("SELECT json_extract(document,'$.uart_link.by_path') FROM flash_targets WHERE id=?", f.targetID) != "/fixture/by-path/u0" ||
				f.scalar("SELECT json_extract(document,'$.uart_link.slot_digest') FROM flash_targets WHERE id=?", f.targetID) != strings.Repeat("6", 64) {
				t.Fatalf("flash target did not keep the pairing: %q", link)
			}
			if f.scalar("SELECT serial FROM flash_targets WHERE id=?", f.targetID) != "" {
				t.Fatal("a pairing must not record a board serial")
			}
			// No board identity, connection history or slot was created.
			if f.scalar("SELECT count(*) FROM boards") != boards ||
				f.scalar("SELECT count(*) FROM connection_identities") != identities ||
				f.scalar("SELECT count(*) FROM task_board_targets") != "0" {
				t.Fatal("pair-only created a board, connection or board target")
			}
			if f.scalar("SELECT count(*) FROM flash_resource_holds WHERE task_id=?", f.parent) != "0" ||
				f.scalar("SELECT count(*) FROM station_usb_enumeration WHERE task_id=?", f.parent) != "0" {
				t.Fatal("pairing did not release its holds and enumeration lock")
			}
		})
	}
}

func TestPairSlotControlRefusesStaleOrOccupiedTargets(t *testing.T) {
	ctx := t.Context()
	t.Run("stale generation", func(t *testing.T) {
		f := newPairSlotFixture(t, true)
		request := f.pairRequest(t)
		request.Pair.Generation = strings.Repeat("9", 24)
		_, err := mutateBoardIdentity(ctx, f.conn, request)
		checkDesktopFailure(t, err, 409)
	})
	t.Run("identified target", func(t *testing.T) {
		f := newPairSlotFixture(t, true)
		f.exec("INSERT INTO boards(serial) VALUES('SN-EXISTING')")
		f.exec("UPDATE flash_targets SET serial='SN-EXISTING' WHERE id=?", f.targetID)
		_, err := mutateBoardIdentity(ctx, f.conn, f.pairRequest(t))
		checkDesktopFailure(t, err, 409)
	})
	t.Run("identity evidence", func(t *testing.T) {
		f := newPairSlotFixture(t, true)
		request := f.pairRequest(t)
		request.Pair.Evidence = json.RawMessage(strings.Replace(
			string(pairEvidence(t, true, f.targetID, f.generation, f.echo)), `"pair-only"`, `"identity"`, 1))
		_, err := mutateBoardIdentity(ctx, f.conn, request)
		checkDesktopFailure(t, err, 409)
	})
	t.Run("missing exclusive lock", func(t *testing.T) {
		f := newPairSlotFixture(t, true)
		f.exec("DELETE FROM station_usb_enumeration WHERE task_id=?", f.parent)
		_, err := mutateBoardIdentity(ctx, f.conn, f.pairRequest(t))
		checkDesktopFailure(t, err, 409)
	})
	t.Run("verification", func(t *testing.T) {
		f := newPairSlotFixture(t, false)
		f.exec(`UPDATE flash_details SET document=json_set(document,'$.slot_control.verify',json('true'),
			'$.slot_control.prior_serial',json('"SN-EXISTING"')) WHERE task_id=?`, f.parent)
		_, err := mutateBoardIdentity(ctx, f.conn, f.pairRequest(t))
		checkDesktopFailure(t, err, 409)
	})
}

func TestPairOnlyClassificationNeedsNoLoader(t *testing.T) {
	evidence, err := decodeWiringEvidence(pairEvidence(t, true, strings.Repeat("b", 24), strings.Repeat("c", 24),
		pairEchoConnection))
	if err != nil {
		t.Fatal(err)
	}
	diagnosis, err := classifyWiringDiagnosis(evidence)
	if err != nil || diagnosis.Code != "pair-only-pending-serial" || diagnosis.Mode != wiringDiagnosisModePairOnly {
		t.Fatalf("pair-only evidence was not classified: %+v %v", diagnosis, err)
	}
	if diagnosis.Checks[4].Step != "loader" || diagnosis.Checks[4].Status != "ok" {
		t.Fatalf("pair-only must not require a loader: %+v", diagnosis.Checks[4])
	}
}

func pairedTargetDocument(connection, path, generation string, seen float64) string {
	return fmt.Sprintf(`{"device":{"port_path":[2,3,4],"usb_address":8},"endpoint":"2.3.4","uart_link":
		{"state":"paired","connection_id":%q,"by_path":%q,"seen":%v,"target_generation":%q,
		 "slot_digest":%q,"controller":"Fixture","slot_number":2}}`,
		connection, path, seen, generation, strings.Repeat("6", 64))
}

func TestPairSlotControlSupersedesTheOlderPairingOfOneConsole(t *testing.T) {
	f := newPairSlotFixture(t, true)
	oldID, oldGeneration := strings.Repeat("e", 24), strings.Repeat("f", 24)
	f.exec(`INSERT INTO flash_targets(id,serial,generation,document,seen,present) VALUES(?,NULL,?,?,?,1)`,
		oldID, oldGeneration, pairedTargetDocument(f.echo, "/fixture/by-path/u0", oldGeneration, 1), 1)
	if _, err := mutateBoardIdentity(t.Context(), f.conn, f.pairRequest(t)); err != nil {
		t.Fatalf("pairing was refused with an older paired target present: %v", err)
	}
	if f.scalar("SELECT coalesce(json_extract(document,'$.uart_link.state'),'') FROM flash_targets WHERE id=?", oldID) != "" {
		t.Fatalf("the older pairing of the same console was not cleared: %s",
			f.scalar("SELECT document FROM flash_targets WHERE id=?", oldID))
	}
	if f.scalar(`SELECT count(*) FROM flash_targets WHERE present=1
		AND json_extract(document,'$.uart_link.state')='paired'`) != "1" {
		t.Fatal("one console kept more than one current pairing")
	}
}

func TestReadPendingSlotPairingPicksTheNewestRecord(t *testing.T) {
	f := newPairSlotFixture(t, true)
	older, newer := strings.Repeat("e", 24), strings.Repeat("f", 24)
	f.exec(`INSERT INTO flash_targets(id,serial,generation,document,seen,present) VALUES(?,NULL,?,?,?,1)`,
		older, strings.Repeat("1", 24), pairedTargetDocument(f.echo, "/fixture/by-path/u0", strings.Repeat("1", 24), 1), 1)
	f.exec(`INSERT INTO flash_targets(id,serial,generation,document,seen,present) VALUES(?,NULL,?,?,?,1)`,
		newer, strings.Repeat("2", 24), pairedTargetDocument(f.echo, "/fixture/by-path/u0", strings.Repeat("2", 24), 2), 2)
	tx, err := f.conn.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	pair, err := readPendingSlotPairing(t.Context(), tx, f.echo, "/fixture/by-path/u0")
	if err != nil || pair == nil || pair.targetID != newer {
		t.Fatalf("the newest pairing was not chosen: %+v %v", pair, err)
	}
	// Two records written at the same instant are genuinely ambiguous.
	f.exec(`UPDATE flash_targets SET document=json_set(document,'$.uart_link.seen',json('1'))`)
	if _, err := readPendingSlotPairing(t.Context(), tx, f.echo, "/fixture/by-path/u0"); err != controlDownloadStale {
		t.Fatalf("an ambiguous pairing was accepted: %v", err)
	}
}
