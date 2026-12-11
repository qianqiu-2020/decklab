//go:build decklab_registry_slice

package stationtask

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

type portIntervalFixtureRow struct {
	Port, Alias, Serial, ConnectionID, Source string
	From                                      float64
	To                                        sql.NullFloat64
}

func portIntervalRows(t *testing.T, conn *sql.Conn) []portIntervalFixtureRow {
	t.Helper()
	rows, err := conn.QueryContext(t.Context(), `SELECT port,alias,serial,connection_id,from_ts,to_ts,source
		FROM port_intervals ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var result []portIntervalFixtureRow
	for rows.Next() {
		var row portIntervalFixtureRow
		if err := rows.Scan(&row.Port, &row.Alias, &row.Serial, &row.ConnectionID,
			&row.From, &row.To, &row.Source); err != nil {
			t.Fatal(err)
		}
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return result
}

func bindPortInterval(t *testing.T, conn *sql.Conn, serial, path, alias, connection string) {
	t.Helper()
	req := boardIdentityRequest{Action: "bind", Serial: serial, Path: path, PortAlias: alias,
		Info: json.RawMessage(`{"serial":"` + serial + `"}`)}
	if connection != "" {
		req.ConnectionID = &connection
	}
	if _, err := mutateBoardIdentity(t.Context(), conn, req); err != nil {
		t.Fatalf("bind %s on %s: %v", serial, path, err)
	}
}

func TestPortIntervalsOpenCloseAndNoDuplicate(t *testing.T) {
	conn := boardIdentityFixture(t)
	ctx := t.Context()
	connectionA, connectionB, connectionC := "fixture-connection-a", "fixture-connection-b", "fixture-connection-c"

	bindPortInterval(t, conn, "SN-EXAMPLE-A", "PORT_A", "A3", connectionA)
	rows := portIntervalRows(t, conn)
	if len(rows) != 1 {
		t.Fatalf("first bind rows = %+v", rows)
	}
	first := rows[0]
	if first.Port != "PORT_A" || first.Alias != "A3" || first.Serial != "SN-EXAMPLE-A" ||
		first.ConnectionID != connectionA || first.Source != "bind" || first.To.Valid {
		t.Fatalf("first interval = %+v", first)
	}

	// Re-identifying the same board on the same port keeps the first row.
	bindPortInterval(t, conn, "SN-EXAMPLE-A", "PORT_A", "", connectionA)
	rows = portIntervalRows(t, conn)
	if len(rows) != 1 || rows[0].Alias != "A3" || rows[0].From != first.From {
		t.Fatalf("duplicate identification changed the interval: %+v", rows)
	}

	bindPortInterval(t, conn, "SN-EXAMPLE-B", "PORT_A", "B1", connectionB)
	rows = portIntervalRows(t, conn)
	if len(rows) != 2 || !rows[0].To.Valid || rows[0].To.Float64 < rows[0].From ||
		rows[1].Serial != "SN-EXAMPLE-B" || rows[1].To.Valid || rows[1].Alias != "B1" {
		t.Fatalf("new board on the same port = %+v", rows)
	}

	// The same board moving to another port closes the previous open row.
	bindPortInterval(t, conn, "SN-EXAMPLE-A", "PORT_B", "B4", connectionC)
	rows = portIntervalRows(t, conn)
	if len(rows) != 3 || rows[1].To.Valid || rows[2].Serial != "SN-EXAMPLE-A" ||
		rows[2].Port != "PORT_B" || rows[2].To.Valid {
		t.Fatalf("board moved port = %+v", rows)
	}

	// Both partial unique indexes still hold.
	if _, err := conn.ExecContext(ctx, `INSERT INTO port_intervals(port,serial,from_ts,source)
		VALUES('PORT_C','SN-EXAMPLE-A',999,'bind')`); err == nil {
		t.Fatal("accepted a second open interval for one serial")
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO port_intervals(port,serial,from_ts,source)
		VALUES('PORT_B','SN-EXAMPLE-C',999,'bind')`); err == nil {
		t.Fatal("accepted a second open interval for one port")
	}
}

func TestPortIntervalEmptyPortIsNoOp(t *testing.T) {
	conn := boardIdentityFixture(t)
	bindPortInterval(t, conn, "SN-EXAMPLE-A", "", "", "")
	if rows := portIntervalRows(t, conn); len(rows) != 0 {
		t.Fatalf("USB-only binding recorded a port interval: %+v", rows)
	}
}

func TestPromoteCascadesOrInsertsPortInterval(t *testing.T) {
	conn := boardIdentityFixture(t)
	ctx := t.Context()
	old := "fixture-old-connection"
	if _, err := mutateBoardIdentity(ctx, conn, boardIdentityRequest{Action: "bind", Serial: "SN-EXAMPLE-PROV",
		Path: "PORT_A", PortAlias: "A3", ConnectionID: &old,
		Info: json.RawMessage(`{"serial":"SN-EXAMPLE-PROV","serial_source":"boot-marker","identity_status":"provisional"}`)}); err != nil {
		t.Fatal(err)
	}
	newConnection := "fixture-new-connection"
	if _, err := mutateBoardIdentity(ctx, conn, boardIdentityRequest{Action: "promote",
		OldSerial: "SN-EXAMPLE-PROV", Serial: "SN-EXAMPLE-FINAL", Path: "PORT_A", PortAlias: "A3",
		ConnectionID: &newConnection,
		Info:         json.RawMessage(`{"serial":"SN-EXAMPLE-FINAL","serial_source":"eeprom-onie","identity_status":"confirmed"}`)}); err != nil {
		t.Fatal(err)
	}
	rows := portIntervalRows(t, conn)
	if len(rows) != 1 || rows[0].Serial != "SN-EXAMPLE-FINAL" || rows[0].Source != "bind" || rows[0].To.Valid {
		t.Fatalf("promote did not cascade the open interval: %+v", rows)
	}

	// A provisional board with no open interval gains one from the promote path.
	if _, err := mutateBoardIdentity(ctx, conn, boardIdentityRequest{Action: "bind", Serial: "SN-EXAMPLE-PROV2",
		Info: json.RawMessage(`{"serial":"SN-EXAMPLE-PROV2","serial_source":"boot-marker","identity_status":"provisional"}`)}); err != nil {
		t.Fatal(err)
	}
	promoted := "fixture-promoted-connection"
	if _, err := mutateBoardIdentity(ctx, conn, boardIdentityRequest{Action: "promote",
		OldSerial: "SN-EXAMPLE-PROV2", Serial: "SN-EXAMPLE-FINAL2", Path: "PORT_C", PortAlias: "C6",
		ConnectionID: &promoted,
		Info:         json.RawMessage(`{"serial":"SN-EXAMPLE-FINAL2","serial_source":"eeprom-onie","identity_status":"confirmed"}`)}); err != nil {
		t.Fatal(err)
	}
	rows = portIntervalRows(t, conn)
	if len(rows) != 2 || rows[1].Serial != "SN-EXAMPLE-FINAL2" || rows[1].Source != "promote" ||
		rows[1].Port != "PORT_C" || rows[1].Alias != "C6" || rows[1].To.Valid {
		t.Fatalf("promote without an interval = %+v", rows)
	}
}

func TestBoardSwitchClosesSwitchedOutPortInterval(t *testing.T) {
	conn, target := flashProbeFixture(t)
	ctx := t.Context()
	if _, err := conn.ExecContext(ctx, "ALTER TABLE boards ADD COLUMN last_seen REAL DEFAULT 1"); err != nil {
		t.Fatal(err)
	}
	connection, pending := strings.Repeat("d", 24), strings.Repeat("f", 24)
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := ensurePortIntervals(ctx, tx); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		"INSERT INTO connection_identities VALUES ('" + connection + "','" + target.Serial + "')",
		"INSERT INTO port_intervals(port,serial,from_ts,source) VALUES('PORT_A','" + target.Serial + "',1,'bind')",
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		"UPDATE board_input_owners SET state='released'",
		"DELETE FROM flash_resource_holds",
	} {
		if _, err := conn.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	req := boardSwitchRequest{Action: "apply", Serial: target.Serial, Connection: connection,
		Pending: pending, Path: "PORT_A"}
	if _, err := boardSwitch(ctx, conn, req); err != nil {
		t.Fatal(err)
	}
	rows := portIntervalRows(t, conn)
	if len(rows) != 1 || !rows[0].To.Valid {
		t.Fatalf("board switch left the interval open: %+v", rows)
	}
}

func TestReadPortHistoryOrdersAndLimits(t *testing.T) {
	conn := boardIdentityFixture(t)
	ctx := t.Context()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := ensurePortIntervals(ctx, tx); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`INSERT INTO boards(serial,label,info,first_seen,last_seen,last_path,last_dev)
		 VALUES('SN-EXAMPLE-A','A','{"serial":"SN-EXAMPLE-A"}',1,1,'','')`,
		`INSERT INTO boards(serial,label,info,first_seen,last_seen,last_path,last_dev)
		 VALUES('SN-EXAMPLE-B','B','{"serial":"SN-EXAMPLE-B"}',1,1,'','')`,
		`INSERT INTO port_intervals(port,alias,serial,connection_id,from_ts,to_ts,source)
		 VALUES('PORT_A','A3','SN-EXAMPLE-A','old',10,20,'bind')`,
		`INSERT INTO port_intervals(port,alias,serial,connection_id,from_ts,to_ts,source)
		 VALUES('PORT_A','A3','SN-EXAMPLE-B','new',20,NULL,'bind')`,
		`INSERT INTO port_intervals(port,alias,serial,connection_id,from_ts,to_ts,source)
		 VALUES('PORT_B','B1','SN-EXAMPLE-A','newer',30,NULL,'bind')`,
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	byPort, err := readPortHistory(ctx, conn, portHistoryRequest{Port: "PORT_A", Limit: 2})
	if err != nil || len(byPort.Intervals) != 2 || byPort.Intervals[0].Serial != "SN-EXAMPLE-B" ||
		byPort.Intervals[1].Serial != "SN-EXAMPLE-A" || byPort.Intervals[0].To != nil ||
		byPort.Intervals[1].To == nil {
		t.Fatalf("port history order = %+v %v", byPort, err)
	}
	bySerial, err := readPortHistory(ctx, conn, portHistoryRequest{Serial: "SN-EXAMPLE-A"})
	if err != nil || len(bySerial.Intervals) != 2 || bySerial.Intervals[0].Port != "PORT_B" ||
		bySerial.Intervals[1].Port != "PORT_A" {
		t.Fatalf("serial history order = %+v %v", bySerial, err)
	}
	defaulted, err := readPortHistory(ctx, conn, portHistoryRequest{Port: "PORT_A"})
	if err != nil || len(defaulted.Intervals) != 2 {
		t.Fatalf("default limit = %+v %v", defaulted, err)
	}
}

func TestReadPortHistoryInvalidRequests(t *testing.T) {
	conn := boardIdentityFixture(t)
	ctx := t.Context()
	for _, request := range []portHistoryRequest{
		{},
		{Port: "PORT_A", Serial: "SN-EXAMPLE-A"},
		{Port: "PORT_A", Limit: 501},
		{Port: "PORT_A", Limit: -1},
		{Port: "PORT_A", Action: "delete"},
		{Serial: "SN-EXAMPLE-A", Limit: 501},
	} {
		if _, err := readPortHistory(ctx, conn, request); err == nil {
			t.Fatalf("accepted invalid port history request %+v", request)
		} else {
			checkDesktopFailure(t, err, 400)
		}
	}
}

func TestEnsurePortIntervalsIsIdempotentAndSchemaVersionUnchanged(t *testing.T) {
	conn := boardIdentityFixture(t)
	ctx := t.Context()
	for range 2 {
		tx, err := conn.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := ensurePortIntervals(ctx, tx); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestVerifyRegistryAcceptsBothCurrentSchemas(t *testing.T) {
	path := filepath.Join(t.TempDir(), "registry.sqlite3")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for _, version := range []int{16, 17} {
		if _, err := conn.ExecContext(t.Context(), "PRAGMA application_id=0x444C5247"); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.ExecContext(t.Context(), "PRAGMA user_version="+strconv.Itoa(version)); err != nil {
			t.Fatal(err)
		}
		var mode string
		if err := conn.QueryRowContext(t.Context(), "PRAGMA journal_mode=wal").Scan(&mode); err != nil {
			t.Fatal(err)
		}
		if strings.ToLower(mode) != "wal" {
			t.Fatalf("journal mode = %q", mode)
		}
		if err := VerifyRegistry(t.Context(), conn); err != nil {
			t.Fatalf("schema %d rejected: %v", version, err)
		}
	}
}

// futurePortInterval moves serial's open interval to start an hour from now,
// as if it was written before the wall clock stepped back.
func futurePortInterval(t *testing.T, conn *sql.Conn, serial string) float64 {
	t.Helper()
	future := desktopJournalTime() + 3600
	if _, err := conn.ExecContext(t.Context(), `UPDATE port_intervals SET from_ts=?
		WHERE serial=? AND to_ts IS NULL`, future, serial); err != nil {
		t.Fatal(err)
	}
	return future
}

func checkPortIntervalsOrdered(t *testing.T, rows []portIntervalFixtureRow) {
	t.Helper()
	open := map[string]bool{}
	for _, row := range rows {
		if row.To.Valid && row.To.Float64 < row.From {
			t.Fatalf("interval ends before it starts: %+v", rows)
		}
		if !row.To.Valid {
			if open["port:"+row.Port] || open["serial:"+row.Serial] {
				t.Fatalf("more than one open interval: %+v", rows)
			}
			open["port:"+row.Port], open["serial:"+row.Serial] = true, true
		}
	}
	// Within one port or one board, a later row never starts before an
	// earlier row ended.
	for i, earlier := range rows {
		for _, later := range rows[i+1:] {
			if (earlier.Port == later.Port || earlier.Serial == later.Serial) && earlier.To.Valid &&
				later.From < earlier.To.Float64 {
				t.Fatalf("interval starts before the previous one ended: %+v", rows)
			}
		}
	}
}

func TestPortIntervalsSurviveAWallClockStepBack(t *testing.T) {
	t.Run("another board on the same port", func(t *testing.T) {
		conn := boardIdentityFixture(t)
		bindPortInterval(t, conn, "SN-EXAMPLE-A", "PORT_A", "A3", "fixture-connection-a")
		future := futurePortInterval(t, conn, "SN-EXAMPLE-A")
		bindPortInterval(t, conn, "SN-EXAMPLE-B", "PORT_A", "A3", "fixture-connection-b")
		rows := portIntervalRows(t, conn)
		if len(rows) != 2 || !rows[0].To.Valid || rows[0].To.Float64 != future ||
			rows[1].Serial != "SN-EXAMPLE-B" || rows[1].To.Valid || rows[1].From < future {
			t.Fatalf("clock step back on a port change = %+v", rows)
		}
		checkPortIntervalsOrdered(t, rows)
	})
	t.Run("the same board on another port", func(t *testing.T) {
		conn := boardIdentityFixture(t)
		bindPortInterval(t, conn, "SN-EXAMPLE-A", "PORT_A", "A3", "fixture-connection-a")
		future := futurePortInterval(t, conn, "SN-EXAMPLE-A")
		bindPortInterval(t, conn, "SN-EXAMPLE-A", "PORT_B", "B1", "fixture-connection-b")
		rows := portIntervalRows(t, conn)
		if len(rows) != 2 || !rows[0].To.Valid || rows[0].To.Float64 != future ||
			rows[1].Port != "PORT_B" || rows[1].To.Valid || rows[1].From < future {
			t.Fatalf("clock step back on a board move = %+v", rows)
		}
		checkPortIntervalsOrdered(t, rows)
	})
	t.Run("a new board after the port's history ended in the future", func(t *testing.T) {
		conn := boardIdentityFixture(t)
		bindPortInterval(t, conn, "SN-EXAMPLE-A", "PORT_A", "A3", "fixture-connection-a")
		future := futurePortInterval(t, conn, "SN-EXAMPLE-A")
		// Board A moves away; PORT_A's last interval now ends in the future.
		bindPortInterval(t, conn, "SN-EXAMPLE-A", "PORT_B", "B1", "fixture-connection-b")
		bindPortInterval(t, conn, "SN-EXAMPLE-C", "PORT_A", "A3", "fixture-connection-c")
		rows := portIntervalRows(t, conn)
		if len(rows) != 3 || rows[2].Serial != "SN-EXAMPLE-C" || rows[2].From < future {
			t.Fatalf("new interval started before the port's last one ended: %+v", rows)
		}
		checkPortIntervalsOrdered(t, rows)
	})
	t.Run("board switch", func(t *testing.T) {
		conn, target := flashProbeFixture(t)
		ctx := t.Context()
		if _, err := conn.ExecContext(ctx, "ALTER TABLE boards ADD COLUMN last_seen REAL DEFAULT 1"); err != nil {
			t.Fatal(err)
		}
		connection, pending := strings.Repeat("d", 24), strings.Repeat("f", 24)
		future := desktopJournalTime() + 3600
		tx, err := conn.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := ensurePortIntervals(ctx, tx); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO connection_identities VALUES (?,?)", connection, target.Serial); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO port_intervals(port,serial,from_ts,source)
			VALUES('PORT_A',?,?,'bind')`, target.Serial, future); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		for _, statement := range []string{
			"UPDATE board_input_owners SET state='released'",
			"DELETE FROM flash_resource_holds",
		} {
			if _, err := conn.ExecContext(ctx, statement); err != nil {
				t.Fatal(err)
			}
		}
		req := boardSwitchRequest{Action: "apply", Serial: target.Serial, Connection: connection,
			Pending: pending, Path: "PORT_A"}
		if _, err := boardSwitch(ctx, conn, req); err != nil {
			t.Fatalf("board switch after a clock step back: %v", err)
		}
		rows := portIntervalRows(t, conn)
		if len(rows) != 1 || !rows[0].To.Valid || rows[0].To.Float64 != future {
			t.Fatalf("board switch interval = %+v", rows)
		}
	})
}

// History bookkeeping must never end the registry worker. A statement error
// fails only the bind, which is rolled back, and the next request is served.
func TestPortHistoryFailureFailsOnlyTheBind(t *testing.T) {
	conn := boardIdentityFixture(t)
	ctx := t.Context()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := ensurePortIntervals(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `CREATE TRIGGER port_intervals_fixture_failure BEFORE INSERT ON port_intervals
		BEGIN SELECT RAISE(ABORT,'fixture statement failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	connection := "fixture-connection"
	_, err = mutateBoardIdentity(ctx, conn, boardIdentityRequest{Action: "bind", Serial: "SN-EXAMPLE-A",
		Path: "PORT_A", ConnectionID: &connection, Info: json.RawMessage(`{"serial":"SN-EXAMPLE-A"}`)})
	checkDesktopFailure(t, err, 500)
	if err.Error() != portHistoryUnavailable {
		t.Fatalf("unexpected history failure detail: %v", err)
	}
	var boards int
	if err := conn.QueryRowContext(ctx, "SELECT count(*) FROM boards").Scan(&boards); err != nil || boards != 0 {
		t.Fatalf("failed bind was not rolled back: %d %v", boards, err)
	}

	frames := `{"version":1,"sequence":1,"operation":"board-identity","action":"bind","serial":"SN-EXAMPLE-A","path":"PORT_A","connection_id":"fixture-connection","info":{"serial":"SN-EXAMPLE-A"}}` + "\n" +
		`{"version":1,"sequence":2,"operation":"board-identity","action":"bind","serial":"SN-EXAMPLE-B","connection_id":"fixture-usb-only","info":{"serial":"SN-EXAMPLE-B"}}` + "\n"
	var output bytes.Buffer
	if err := ServeBoardRegistry(ctx, strings.NewReader(frames), &output, conn); err != nil {
		t.Fatalf("history failure ended the registry worker: %v", err)
	}
	replies := strings.Split(strings.TrimSpace(output.String()), "\n")
	if len(replies) != 2 || !strings.Contains(replies[0], `"status":500`) ||
		!strings.Contains(replies[0], `"detail":"`+portHistoryUnavailable+`"`) ||
		!strings.Contains(replies[1], `"status":200`) {
		t.Fatalf("unexpected replies after a history failure: %q", output.String())
	}
}

func TestPortHistoryFailureKeepsContextAndQueueFailures(t *testing.T) {
	queued := &QueueFailure{409, "fixture conflict"}
	if got := portHistoryFailure(queued); got != queued {
		t.Fatalf("queue failure replaced: %v", got)
	}
	if got := portHistoryFailure(context.Canceled); !errors.Is(got, context.Canceled) {
		t.Fatalf("cancellation replaced: %v", got)
	}
	if got := portHistoryFailure(nil); got != nil {
		t.Fatalf("success replaced: %v", got)
	}
	checkDesktopFailure(t, portHistoryFailure(errors.New("fixture statement failure")), 500)
}
