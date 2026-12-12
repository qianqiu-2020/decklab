//go:build decklab_registry_slice

package stationtask

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// usbOnlyBoard returns a registry with one board that has no running task and
// no lease, and whose flashing port 1.2.3 was last verified for that board.
func usbOnlyBoard(t *testing.T) (*sql.Conn, boardAdmission) {
	t.Helper()
	conn, base := boardJournalFixture(t)
	ctx := t.Context()
	// The fixture leaves an owner lease; a USB-only download needs an idle board.
	if _, err := mutateBoardLease(ctx, conn, boardLeaseRequest{Action: "release", Serial: base.Serial,
		Actor: base.Actor, ClientID: base.ClientID, Proof: base.Proof}); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		"ALTER TABLE flash_targets ADD generation TEXT",
		"ALTER TABLE flash_targets ADD document TEXT",
		"ALTER TABLE flash_targets ADD seen REAL",
		"ALTER TABLE flash_targets ADD present INTEGER",
		"ALTER TABLE task_flash_targets ADD generation TEXT",
	} {
		if _, err := conn.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	// A re-enumeration of the board's verified port keeps only the routing hint.
	if _, err := conn.ExecContext(ctx, `INSERT INTO flash_targets(id,serial,generation,document,seen,present)
		VALUES(?,NULL,?,json_object('device',json('{"port_path":[1,2,3],"usb_address":5}'),'endpoint','1.2.3',
		'mode','bootrom','supported',json('false'),'last_verified_serial',?),1,1)`,
		strings.Repeat("1", 24), strings.Repeat("2", 24), base.Serial); err != nil {
		t.Fatal(err)
	}
	return conn, boardAdmission{desktopAdmission: desktopAdmission{Actor: "web", ClientID: base.ClientID,
		Serial: base.Serial, RequestID: "usb-only-download", InputDigest: strings.Repeat("e", 64), Limit: 4},
		Kind: controlDownloadKind, ResolveDownload: true, DownloadUSBOnly: true}
}

// usbOnlyTask admits and claims a USB-only download and saves the controller
// preflight receipt, like the collector does before it prepares.
func usbOnlyTask(t *testing.T) (*sql.Conn, controlDownloadRequest, func(string, string, string) (bool, error)) {
	t.Helper()
	conn, admission := usbOnlyBoard(t)
	id, transition := prepareControlTask(t, conn, admission)
	return conn, controlDownloadRequest{Action: "prepare", TaskID: id, Actor: "web", Serial: admission.Serial,
		Ports: [][]int{{1, 2, 3}}, USBOnly: true}, transition
}

// dispatchUSBOnly prepares, issues and acknowledges the controller request.
func dispatchUSBOnly(t *testing.T, conn *sql.Conn, req controlDownloadRequest, transition func(string, string, string) (bool, error)) {
	t.Helper()
	if _, err := controlDownloadJournal(t.Context(), conn, req); err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if changed, err := transition("issue", "", ""); err != nil || !changed {
		t.Fatalf("issue: %t %v", changed, err)
	}
	if changed, err := transition("update", mockControlAck, "acknowledged"); err != nil || !changed {
		t.Fatalf("acknowledge: %t %v", changed, err)
	}
}

// insertEnumeration records one present USB attachment seen now, as the
// discovery snapshot would, without replacing the other attachments.
func insertEnumeration(t *testing.T, conn *sql.Conn, id string, port []int, address int, mode string) string {
	t.Helper()
	path := make([]string, len(port))
	for index, part := range port {
		path[index] = fmt.Sprint(part)
	}
	selector := fmt.Sprintf(`{"port_path":[%s],"usb_address":%d}`, strings.Join(path, ","), address)
	endpoint := strings.Join(path[:1], "") + "." + strings.Join(path[1:], ".")
	if _, err := conn.ExecContext(t.Context(), `INSERT INTO flash_targets(id,serial,generation,document,seen,present)
		VALUES(?,NULL,?,json_object('device',json(?),'endpoint',?,'mode',?,'supported',json('false')),?,1)`,
		id, strings.Repeat("3", 24), selector, endpoint, mode, desktopJournalTime()); err != nil {
		t.Fatal(err)
	}
	return selector
}

func loaderObservation(selector, serialno, eeprom string) json.RawMessage {
	raw, _ := json.Marshal(map[string]any{"device": json.RawMessage(selector), "mode": "loader", "supported": true,
		"preparable": true, "identity": map[string]string{"serialno": serialno, "eeprom-serial": eeprom},
		"profile": map[string]any{"id": "auto-spacemit-gpt-v1", "chip_family": "k3"}})
	return raw
}

func taskHolds(t *testing.T, conn *sql.Conn, id string) []string {
	t.Helper()
	rows, err := conn.QueryContext(t.Context(), "SELECT resource FROM flash_resource_holds WHERE task_id=? ORDER BY resource", id)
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

func checkQueueStatus(t *testing.T, err error, status int) {
	t.Helper()
	var failure *QueueFailure
	if !errors.As(err, &failure) || failure.Status != status {
		t.Fatalf("want status %d, got %v", status, err)
	}
}

func TestUSBOnlyDownloadMatchesOnlyTheOriginalBoardRequest(t *testing.T) {
	conn, admission := usbOnlyBoard(t)
	ctx := t.Context()
	match := boardRequestMatch{Actor: admission.Actor, RequestID: admission.RequestID,
		InputDigest: admission.InputDigest, Kind: admission.Kind}
	if prior, err := matchBoardRequest(ctx, conn, match); err != nil || prior != nil {
		t.Fatalf("fresh request: prior %v, error %v", prior, err)
	}
	id, _ := prepareControlTask(t, conn, admission)
	if prior, err := matchBoardRequest(ctx, conn, match); err != nil || prior == nil || *prior != id {
		t.Fatalf("replay: prior %v, error %v", prior, err)
	}
	other := match
	other.InputDigest = strings.Repeat("d", 64)
	_, err := matchBoardRequest(ctx, conn, other)
	checkQueueStatus(t, err, 409)
	other = match
	other.Kind = shellBoardTask
	_, err = matchBoardRequest(ctx, conn, other)
	checkQueueStatus(t, err, 409)
	other.Kind = "unknown"
	_, err = matchBoardRequest(ctx, conn, other)
	checkQueueStatus(t, err, 400)
}

func TestUSBOnlyDownloadPorts(t *testing.T) {
	conn, req, _ := usbOnlyTask(t)
	ctx := t.Context()
	read := func(live bool, want string) {
		t.Helper()
		plan, err := observeFlashRegistry(ctx, conn, flashObservationRequest{
			Action: "download-ports", BoardSerial: req.Serial, LiveScan: live,
		})
		encoded, _ := json.Marshal(plan)
		if err != nil || string(encoded) != "{\"download_ports\":"+want+"}" {
			t.Fatalf("routes = %s, %v, want %s", encoded, err, want)
		}
	}
	read(false, "[]")
	read(true, "[[1,2,3]]")
	mustExec(t, conn, "UPDATE flash_targets SET present=0")
	read(true, "[]")
	mustExec(t, conn, "UPDATE flash_targets SET serial=?", req.Serial)
	read(false, "[[1,2,3]]")
	mustExec(t, conn, `INSERT INTO flash_targets(id,generation,serial,document,seen,present)
		VALUES(?,?,?,json_object('endpoint','1.2.4'),1,1)`, strings.Repeat("8", 24), strings.Repeat("9", 24), req.Serial)
	read(true, "[[1,2,3],[1,2,4]]")
	if _, err := controlDownloadJournal(ctx, conn, req); !errors.Is(err, controlDownloadUnknownPort) {
		t.Fatalf("accepted a route that became ambiguous: %v", err)
	}
	mustExec(t, conn, "UPDATE flash_targets SET document=json_set(document,'$.superseded_by','new') WHERE present=1")
	read(true, "[[1,2,3]]")
	mustExec(t, conn, "UPDATE flash_targets SET document=json_set(document,'$.last_verified_serial','other') WHERE present=0")
	read(true, "[]")
	mustExec(t, conn, "INSERT INTO boards VALUES('other')")
	mustExec(t, conn, "UPDATE flash_targets SET serial='other', document=json_set(document,'$.last_verified_serial',?)", req.Serial)
	read(true, "[]")
	for _, key := range []string{"1", "0.1", "65536.1", "1.256", "1.02", "2..1", "1.+3", "1.2.", "1" + strings.Repeat(".1", 16)} {
		mustExec(t, conn, "UPDATE flash_targets SET serial=?, document=json_object('endpoint',?)", req.Serial, key)
		read(true, "[]")
	}
	for _, bad := range []flashObservationRequest{
		{Action: "download-ports"}, {Action: "download-ports", BoardSerial: req.Serial, Observed: []flashObservation{}},
		{Action: "snapshot", BoardSerial: req.Serial}, {Action: "presence", LiveScan: true},
	} {
		if _, err := observeFlashRegistry(ctx, conn, bad); err == nil {
			t.Fatal("accepted malformed route request")
		}
	}
}

func TestUSBOnlyDownloadPreparesWithoutConsoleOrPortHold(t *testing.T) {
	conn, req, transition := usbOnlyTask(t)
	ctx := t.Context()
	var connection string
	if err := conn.QueryRowContext(ctx, "SELECT connection_id FROM task_targets WHERE task_id=?", req.TaskID).
		Scan(&connection); err != nil || connection != "" {
		t.Fatalf("a USB-only task names a console: %q %v", connection, err)
	}
	dispatchUSBOnly(t, conn, req, transition)
	// The known port filters candidates only; it is not reserved, so an
	// EEPROM read can take it after a BootROM candidate is discarded.
	if holds := taskHolds(t, conn, req.TaskID); len(holds) != 1 || holds[0] != "board:"+req.Serial {
		t.Fatalf("USB-only download holds: %v", holds)
	}
	var usbOnly bool
	var known string
	if err := conn.QueryRowContext(ctx, `SELECT json_extract(result,'$.usb_only'),json_extract(result,'$.known_port')
		FROM tasks WHERE id=?`, req.TaskID).Scan(&usbOnly, &known); err != nil || !usbOnly || known != "1.2.3" {
		t.Fatalf("receipt does not name the known port: %t %q %v", usbOnly, known, err)
	}
	var mode string
	if err := conn.QueryRowContext(ctx, "SELECT mode FROM station_usb_enumeration WHERE task_id=?", req.TaskID).
		Scan(&mode); err != nil || mode != usbEnumerationShared {
		t.Fatalf("USB-only download must share the enumeration lock: %q %v", mode, err)
	}
}

func TestUSBOnlyDownloadAdmissionRefusesUnsafeBoardsAndCallers(t *testing.T) {
	for _, tc := range []struct {
		name   string
		setup  func(*testing.T, *sql.Conn, boardAdmission)
		change func(*boardAdmission)
		status int
	}{
		{"missing board", func(t *testing.T, conn *sql.Conn, a boardAdmission) {
			a.Serial = "SN-EXAMPLE-1"
		}, func(a *boardAdmission) { a.Serial = "SN-EXAMPLE-1" }, 409},
		{"identity conflict", func(t *testing.T, conn *sql.Conn, a boardAdmission) {
			mustExec(t, conn, "INSERT INTO identity_conflicts VALUES(?)", a.Serial)
		}, nil, 409},
		{"active lease", func(t *testing.T, conn *sql.Conn, a boardAdmission) {
			lease := boardLeaseRequest{Action: "claim", Serial: a.Serial, ConnectionID: "mock-connection",
				Actor: "web", ClientID: a.ClientID, TTL: 30}
			if _, err := mutateBoardLease(t.Context(), conn, lease); err != nil {
				t.Fatal(err)
			}
		}, nil, 423},
		{"center allocation", func(t *testing.T, conn *sql.Conn, a boardAdmission) {
			mustExec(t, conn, `DELETE FROM board_input_owners`)
			mustExec(t, conn, `INSERT INTO board_input_owners VALUES(?,?,'fleet/fixture/allocation','',1,'x','active',?,0)`,
				a.Serial, strings.Repeat("c", 24), desktopJournalTime()+60)
		}, nil, 423},
		{"active task", func(t *testing.T, conn *sql.Conn, a boardAdmission) {
			mustExec(t, conn, "INSERT INTO tasks(id,kind,state) VALUES('flash-running','flash','running')")
			mustExec(t, conn, "INSERT INTO task_board_targets VALUES('flash-running',?)", a.Serial)
		}, nil, 423},
		{"board hold", func(t *testing.T, conn *sql.Conn, a boardAdmission) {
			mustExec(t, conn, "INSERT INTO tasks(id,kind,state) VALUES('held-task','flash','interrupted')")
			mustExec(t, conn, "INSERT INTO flash_resource_holds VALUES(?,'held-task','recovery',1)", "board:"+a.Serial)
		}, nil, 423},
		{"granted agent", nil, func(a *boardAdmission) { a.Actor = "shared-agent/0123456789abcdef" }, 400},
		{"console connection", nil, func(a *boardAdmission) { a.ConnectionID = "mock-connection" }, 400},
		{"without target resolution", nil, func(a *boardAdmission) { a.ResolveDownload = false }, 400},
		{"other task kind", nil, func(a *boardAdmission) { a.Kind = "hardware-reset"; a.ResolveDownload = false }, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, admission := usbOnlyBoard(t)
			if tc.setup != nil {
				tc.setup(t, conn, admission)
			}
			if tc.change != nil {
				tc.change(&admission)
			}
			_, err := acceptBoard(t.Context(), conn, admission)
			checkQueueStatus(t, err, tc.status)
		})
	}
}

func mustExec(t *testing.T, conn *sql.Conn, query string, args ...any) {
	t.Helper()
	if _, err := conn.ExecContext(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}

func TestUSBOnlyDownloadPrepareRefusesBoardChangesAndUnknownPorts(t *testing.T) {
	for _, tc := range []struct {
		name   string
		setup  func(*testing.T, *sql.Conn, controlDownloadRequest)
		change func(*controlDownloadRequest)
		status int
		detail string
	}{
		{"identity conflict after admission", func(t *testing.T, conn *sql.Conn, req controlDownloadRequest) {
			mustExec(t, conn, "INSERT INTO identity_conflicts VALUES(?)", req.Serial)
		}, nil, 409, "hardware target connection or identity changed"},
		{"port never verified for the board", nil, func(req *controlDownloadRequest) { req.Ports = [][]int{{1, 2, 4}} },
			409, controlDownloadUnknownPort.Detail},
		{"port now names another board", func(t *testing.T, conn *sql.Conn, req controlDownloadRequest) {
			mustExec(t, conn, "INSERT INTO boards VALUES('SN-EXAMPLE-2')")
			mustExec(t, conn, `UPDATE flash_targets SET document=json_set(document,'$.last_verified_serial','SN-EXAMPLE-2')`)
		}, nil, 409, controlDownloadUnknownPort.Detail},
		{"two ports", nil, func(req *controlDownloadRequest) { req.Ports = [][]int{{1, 2, 3}, {1, 2, 4}} },
			400, controlDownloadInvalid.Detail},
		{"console named in the request", nil, func(req *controlDownloadRequest) { req.Connection = "mock-connection" },
			409, controlDownloadStale.Detail},
		{"request without usb_only", nil, func(req *controlDownloadRequest) { req.USBOnly = false },
			409, controlDownloadStale.Detail},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, req, _ := usbOnlyTask(t)
			if tc.setup != nil {
				tc.setup(t, conn, req)
			}
			if tc.change != nil {
				tc.change(&req)
			}
			_, err := controlDownloadJournal(t.Context(), conn, req)
			checkManualRecoveryFailure(t, err, tc.status, tc.detail)
		})
	}
}

func TestUSBOnlyDownloadCandidatesComeOnlyFromTheKnownPort(t *testing.T) {
	conn, req, transition := usbOnlyTask(t)
	ctx := t.Context()
	dispatchUSBOnly(t, conn, req, transition)
	insertEnumeration(t, conn, strings.Repeat("4", 24), []int{1, 2, 4}, 9, "bootrom")
	req.Action = "candidate"
	reply, err := controlDownloadJournal(ctx, conn, req)
	if err != nil || reply.Target == nil || *reply.Target != nil {
		t.Fatalf("an enumeration on another port was offered: %+v %v", reply, err)
	}
	// AllowUART does not widen a USB-only filter either.
	req.AllowUART = true
	if reply, err = controlDownloadJournal(ctx, conn, req); err != nil || *reply.Target != nil {
		t.Fatalf("allow_uart widened the USB-only filter: %+v %v", reply, err)
	}
	first := insertEnumeration(t, conn, strings.Repeat("5", 24), []int{1, 2, 3}, 10, "bootrom")
	reply, err = controlDownloadJournal(ctx, conn, req)
	if err != nil || reply.Target == nil || *reply.Target == nil || (*reply.Target).ID != strings.Repeat("5", 24) {
		t.Fatalf("the known-port enumeration was not reserved: %+v %v", reply, err)
	}
	row := *reply.Target
	if holds := taskHolds(t, conn, req.TaskID); strings.Join(holds, " ") !=
		"board:"+req.Serial+" flash-target:"+row.ID+" flash-usb:local:1.2.3" {
		t.Fatalf("candidate holds: %v", holds)
	}
	// Discarding a BootROM candidate releases the port again, so an EEPROM
	// read that boots the RAM loader can reserve it.
	req.Action, req.TargetID, req.Generation, req.Selector = "discard-candidate", row.ID, row.Generation, first
	if _, err := controlDownloadJournal(ctx, conn, req); err != nil {
		t.Fatal(err)
	}
	if holds := taskHolds(t, conn, req.TaskID); len(holds) != 1 {
		t.Fatalf("discard kept holds: %v", holds)
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := flashEndpointAvailable(ctx, tx, "1.2.3", strings.Repeat("9", 24)); err != nil {
		t.Fatalf("the known port stayed reserved for the EEPROM read: %v", err)
	}
	_ = tx.Rollback()
	insertEnumeration(t, conn, strings.Repeat("6", 24), []int{1, 2, 3}, 11, "loader")
	insertEnumeration(t, conn, strings.Repeat("7", 24), []int{1, 2, 3}, 12, "loader")
	req.Action = "candidate"
	_, err = controlDownloadJournal(ctx, conn, req)
	checkManualRecoveryFailure(t, err, 409, controlDownloadAmbiguous.Detail)
}

func TestUSBOnlyDownloadPublishesOnlyAStrongLoaderSerial(t *testing.T) {
	for _, tc := range []struct {
		name, mode, serialno, eeprom string
		strong                       bool
		bootROM                      bool
		accepted                     bool
	}{
		{"BootROM", "bootrom", "", "", true, true, false},
		{"loader with another serial", "loader", "SN-EXAMPLE-2", "SN-EXAMPLE-2", true, false, false},
		{"loader with another EEPROM serial", "loader", "mock-board", "SN-EXAMPLE-2", true, false, false},
		{"loader without EEPROM serial", "loader", "mock-board", "", true, false, false},
		{"weak serial", "loader", "mock-board", "mock-board", false, false, false},
		{"matching strong loader", "loader", "mock-board", "mock-board", true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, req, transition := usbOnlyTask(t)
			ctx := t.Context()
			dispatchUSBOnly(t, conn, req, transition)
			selector := insertEnumeration(t, conn, strings.Repeat("5", 24), []int{1, 2, 3}, 10, tc.mode)
			req.Action = "candidate"
			reply, err := controlDownloadJournal(ctx, conn, req)
			if err != nil || reply.Target == nil || *reply.Target == nil {
				t.Fatalf("candidate: %+v %v", reply, err)
			}
			row := *reply.Target
			req.Action, req.TargetID, req.Generation, req.Selector = "publish", row.ID, row.Generation, selector
			req.StrongSerial = tc.strong
			req.Observation = loaderObservation(selector, tc.serialno, tc.eeprom)
			if tc.bootROM {
				req.Observation = controlledDownloadProbe(req, selector, "", "", "")
			}
			published, err := controlDownloadJournal(ctx, conn, req)
			if !tc.accepted {
				checkManualRecoveryFailure(t, err, 409, controlDownloadIdentity.Detail)
				var serial sql.NullString
				if err := conn.QueryRowContext(ctx, "SELECT serial FROM flash_targets WHERE id=?", row.ID).
					Scan(&serial); err != nil || serial.Valid {
					t.Fatalf("a rejected target was bound: %v %v", serial, err)
				}
				return
			}
			var proof serialEvidence
			if json.Unmarshal(published.Evidence, &proof) != nil || proof.Source != "eeprom" || !proof.Verified || proof.Serial != req.Serial {
				t.Fatalf("loader proof: %s", published.Evidence)
			}
			if err != nil || published.FlashTarget == nil || published.FlashTarget.Serial != req.Serial ||
				published.FlashTarget.TargetID != row.ID {
				t.Fatalf("publish: %+v %v", published, err)
			}
			if changed, err := transition("complete", controlledDownloadComplete, ""); err != nil || !changed {
				t.Fatalf("complete: %t %v", changed, err)
			}
			var state, outcome string
			if err := conn.QueryRowContext(ctx, `SELECT state,json_extract(result,'$._task_outcome') FROM tasks WHERE id=?`,
				req.TaskID).Scan(&state, &outcome); err != nil || state != "completed" || outcome != "observed" {
				t.Fatalf("completion: %q %q %v", state, outcome, err)
			}
			if holds := taskHolds(t, conn, req.TaskID); len(holds) != 0 {
				t.Fatalf("completed task kept holds: %v", holds)
			}
		})
	}
}

func TestUSBOnlyDownloadCancelAndRecoveryReleaseEveryHold(t *testing.T) {
	for _, stopped := range []bool{false, true} {
		t.Run(fmt.Sprintf("inspection stopped=%t", stopped), func(t *testing.T) {
			conn, req, transition := usbOnlyTask(t)
			ctx := t.Context()
			dispatchUSBOnly(t, conn, req, transition)
			insertEnumeration(t, conn, strings.Repeat("5", 24), []int{1, 2, 3}, 10, "bootrom")
			req.Action = "candidate"
			if reply, err := controlDownloadJournal(ctx, conn, req); err != nil || *reply.Target == nil {
				t.Fatalf("candidate: %+v %v", reply, err)
			}
			if stopped {
				if _, err := Schedule(ctx, conn, QueueRequest{TaskID: req.TaskID, Operation: "cancel", Requester: req.Actor}); err != nil {
					t.Fatal(err)
				}
				req.Action = "stopped"
				if _, err := controlDownloadJournal(ctx, conn, req); err != nil {
					t.Fatal(err)
				}
				if changed, err := changeBoard(ctx, conn, boardTransition{Control: true, desktopTransition: desktopTransition{
					TaskID: req.TaskID, Event: "fail", Cancelled: true, Error: "cancelled"}}); err != nil || !changed {
					t.Fatalf("cancel: %t %v", changed, err)
				}
				if holds := taskHolds(t, conn, req.TaskID); len(holds) != 0 {
					t.Fatalf("cancelled task kept holds: %v", holds)
				}
				var lock int
				if err := conn.QueryRowContext(ctx, "SELECT count(*) FROM station_usb_enumeration WHERE task_id=?", req.TaskID).
					Scan(&lock); err != nil || lock != 0 {
					t.Fatalf("cancelled task kept the enumeration lock: %d %v", lock, err)
				}
				return
			}
			if count, err := RecoverBoard(ctx, conn); err != nil || count != 1 {
				t.Fatalf("restart: %d %v", count, err)
			}
			var updated float64
			var holds int
			if err := conn.QueryRowContext(ctx, `SELECT updated,(SELECT count(*) FROM flash_resource_holds
				WHERE task_id=? AND state='recovery') FROM tasks WHERE id=? AND state='interrupted'`, req.TaskID, req.TaskID).
				Scan(&updated, &holds); err != nil || holds != 3 {
				t.Fatalf("uncertain worker kept %d holds: %v", holds, err)
			}
			recovery := manualRecoveryRequest{TaskID: req.TaskID, Actor: "web", ExpectedUpdated: &updated, Stopped: true,
				Reason: "confirmed stopped"}
			if changed, err := recoverSupportedOperation(ctx, conn, recovery, false, true); err != nil || !changed {
				t.Fatalf("manual recovery: %t %v", changed, err)
			}
			if holds := taskHolds(t, conn, req.TaskID); len(holds) != 0 {
				t.Fatalf("recovered task kept holds: %v", holds)
			}
			// Nothing is left that blocks the next download of the board.
			next := boardAdmission{desktopAdmission: desktopAdmission{Actor: "web", ClientID: "owner-client",
				Serial: req.Serial, RequestID: "usb-only-download-2", InputDigest: strings.Repeat("f", 64), Limit: 4},
				Kind: controlDownloadKind, ResolveDownload: true, DownloadUSBOnly: true}
			if _, err := acceptBoard(ctx, conn, next); err != nil {
				t.Fatalf("a recovered download still blocks the board: %v", err)
			}
		})
	}
}

func TestUSBOnlyDownloadKnownPortEndsWithBoardSwitchOrRotation(t *testing.T) {
	known := func(t *testing.T, conn *sql.Conn, serial string) bool {
		t.Helper()
		tx, err := conn.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback() }()
		found, err := knownDownloadPort(t.Context(), tx, serial, "1.2.3")
		if err != nil {
			t.Fatal(err)
		}
		return found
	}
	t.Run("verified target bound to the board", func(t *testing.T) {
		conn, admission := usbOnlyBoard(t)
		mustExec(t, conn, `UPDATE flash_targets SET serial=?,document=json_remove(document,'$.last_verified_serial')`, admission.Serial)
		if !known(t, conn, admission.Serial) {
			t.Fatal("a target bound to the board is its known port")
		}
	})
	t.Run("board switch", func(t *testing.T) {
		conn, admission := usbOnlyBoard(t)
		connection := strings.Repeat("c", 24)
		mustExec(t, conn, "UPDATE connection_identities SET connection_id=?", connection)
		mustExec(t, conn, "ALTER TABLE boards ADD COLUMN last_seen REAL DEFAULT 1")
		mustExec(t, conn, "UPDATE flash_targets SET serial=?", admission.Serial)
		if !known(t, conn, admission.Serial) {
			t.Fatal("port should be known before the switch")
		}
		reply, err := boardSwitch(t.Context(), conn, boardSwitchRequest{Action: "apply", Serial: admission.Serial,
			Path: "usb-board-fixture", Connection: connection, Pending: strings.Repeat("a", 24)})
		if err != nil || reply.Switched == 0 {
			t.Fatalf("switch: %+v %v", reply, err)
		}
		if known(t, conn, admission.Serial) {
			t.Fatal("a switched board kept its known port")
		}
	})
	t.Run("rotation", func(t *testing.T) {
		conn, admission := usbOnlyBoard(t)
		mustExec(t, conn, "INSERT INTO boards VALUES('SN-EXAMPLE-2')")
		// Another board was verified on the same port after a rotation.
		mustExec(t, conn, `UPDATE flash_targets SET document=json_set(document,'$.last_verified_serial','SN-EXAMPLE-2')`)
		if known(t, conn, admission.Serial) {
			t.Fatal("a rotated board kept its known port")
		}
		if !known(t, conn, "SN-EXAMPLE-2") {
			t.Fatal("the new board's verified port is its known port")
		}
		// A stale attachment of the old board on the same port is ambiguous.
		insertEnumeration(t, conn, strings.Repeat("8", 24), []int{1, 2, 3}, 30, "loader")
		mustExec(t, conn, "UPDATE flash_targets SET serial=? WHERE id=?", admission.Serial, strings.Repeat("8", 24))
		if known(t, conn, admission.Serial) || known(t, conn, "SN-EXAMPLE-2") {
			t.Fatal("a port naming two boards is known for either")
		}
	})
}

func TestUSBOnlyDownloadKeepsOrdinaryRequestShapes(t *testing.T) {
	// Requests without the new fields decode strictly as before.
	for _, raw := range []string{
		`{"version":1,"sequence":1,"operation":"control-download","action":"prepare","task_id":"t","actor":"web","serial":"s","connection_id":"c","proof":null,"ports":[[1,2,3]],"allow_uart":false,"target_id":"","generation":"","selector":"","observation":null,"strong_serial":false,"usb_observation":""}`,
	} {
		var request struct {
			registryHeader
			controlDownloadRequest
		}
		decoder := json.NewDecoder(strings.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&request); err != nil || request.USBOnly {
			t.Fatalf("old control-download request: %+v %v", request, err)
		}
	}
	var admission struct {
		registryHeader
		boardAdmission
	}
	decoder := json.NewDecoder(strings.NewReader(`{"version":1,"sequence":1,"operation":"accept-board","actor":"web","client_id":"owner-client","serial":"mock-board",
		"connection_id":"mock-connection","request_id":"board-task-fixture","input_digest":"` + strings.Repeat("d", 64) + `",
		"active":0,"limit":4,"closing":false,"kind":"hardware-enter-download","usb_port":"","proof":null,"resolve_flash_target":true}`))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&admission); err != nil || admission.DownloadUSBOnly {
		t.Fatalf("old accept-board request: %+v %v", admission, err)
	}
	// A console download stores no USB-only fields, so its binding is
	// byte-identical to the one earlier releases wrote.
	db, req, _ := controlledDownloadFixture(t, [][]int{{1, 2, 3}})
	if _, err := controlDownloadJournal(t.Context(), db, req); err != nil {
		t.Fatal(err)
	}
	var document string
	if err := db.QueryRowContext(t.Context(), "SELECT document FROM flash_details WHERE task_id=?", req.TaskID).
		Scan(&document); err != nil || strings.Contains(document, "usb_only") || strings.Contains(document, "known_port") {
		t.Fatalf("console download stored USB-only fields: %s %v", document, err)
	}
}
