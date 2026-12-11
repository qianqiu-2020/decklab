package stationtask

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"unicode/utf8"
)

// The Python schema owner creates the same statements at the current registry
// user_version. Go-owned stations create them at recovery, so either side may
// run first and a Web rollback can still open the registry.
const portIntervalsSchema = `CREATE TABLE IF NOT EXISTS port_intervals(id INTEGER PRIMARY KEY, port TEXT NOT NULL, alias TEXT NOT NULL DEFAULT '', serial TEXT NOT NULL REFERENCES boards(serial) ON UPDATE CASCADE, connection_id TEXT NOT NULL DEFAULT '', from_ts REAL NOT NULL, to_ts REAL, source TEXT NOT NULL, CHECK (to_ts IS NULL OR to_ts >= from_ts));
CREATE UNIQUE INDEX IF NOT EXISTS port_intervals_open_port ON port_intervals(port) WHERE to_ts IS NULL;
CREATE UNIQUE INDEX IF NOT EXISTS port_intervals_open_serial ON port_intervals(serial) WHERE to_ts IS NULL;
CREATE INDEX IF NOT EXISTS port_intervals_serial_time ON port_intervals(serial, from_ts DESC);
CREATE INDEX IF NOT EXISTS port_intervals_port_time ON port_intervals(port, from_ts DESC)`

var portIntervalSources = map[string]bool{
	"bind": true, "slot-control": true, "uart-identify": true,
	"promote": true, "batch-identify": true, "usb-link": true,
}

func ensurePortIntervals(ctx context.Context, tx *sql.Tx) error {
	for _, statement := range strings.Split(portIntervalsSchema, ";\n") {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

func validPortAlias(alias string) bool {
	return len(alias) <= 32 && strings.TrimSpace(alias) == alias &&
		!strings.ContainsFunc(alias, func(ch rune) bool { return ch < 32 || ch >= 127 && ch <= 159 })
}

func identityPortSource(action string) string {
	switch action {
	case "bind":
		return "bind"
	case "bind-slot-control":
		return "slot-control"
	case "bind-uart-identify":
		return "uart-identify"
	case "promote":
		return "promote"
	}
	return ""
}

// recordPortInterval keeps one open interval per port and per board. The same
// board identified again on the same port keeps the original alias and from_ts.
//
// now comes from the wall clock, which can step back (a fast RTC at boot or an
// NTP correction) and leave an open interval whose from_ts is after now. Every
// close therefore uses MAX(now, from_ts), so the table's CHECK (to_ts >=
// from_ts) holds and identification never fails because of the clock.
func recordPortInterval(ctx context.Context, tx *sql.Tx, serial, port, alias, connectionID, source string,
	now float64) error {
	if port == "" {
		return nil
	}
	if !portIntervalSources[source] {
		return errors.New("invalid port interval source")
	}
	var open int
	err := tx.QueryRowContext(ctx, `SELECT id FROM port_intervals
		WHERE port=? AND serial=? AND to_ts IS NULL`, port, serial).Scan(&open)
	if err == nil {
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE port_intervals SET to_ts=MAX(?,from_ts)
		WHERE to_ts IS NULL AND (port=? OR serial=?)`, now, port, serial); err != nil {
		return err
	}
	// The new interval starts no earlier than any interval of this port or
	// this board ended, so each history stays ordered after a clock step.
	start := now
	if err := tx.QueryRowContext(ctx, `SELECT MAX(?,COALESCE(MAX(to_ts),?)) FROM port_intervals
		WHERE port=? OR serial=?`, now, now, port, serial).Scan(&start); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO port_intervals
		(port,alias,serial,connection_id,from_ts,to_ts,source) VALUES(?,?,?,?,?,NULL,?)`,
		port, alias, serial, connectionID, start, source)
	return err
}

// promotePortInterval relies on the boards foreign key's ON UPDATE CASCADE to
// carry an existing open interval to the confirmed serial.
func promotePortInterval(ctx context.Context, tx *sql.Tx, serial, port, alias, connectionID string,
	now float64) error {
	if port == "" {
		return nil
	}
	var open bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM port_intervals
		WHERE serial=? AND to_ts IS NULL)`, serial).Scan(&open); err != nil {
		return err
	}
	if open {
		return nil
	}
	return recordPortInterval(ctx, tx, serial, port, alias, connectionID, "promote", now)
}

func closePortInterval(ctx context.Context, tx *sql.Tx, serial string, now float64) error {
	_, err := tx.ExecContext(ctx, `UPDATE port_intervals SET to_ts=MAX(?,from_ts)
		WHERE serial=? AND to_ts IS NULL`, now, serial)
	return err
}

// portHistoryUnavailable is the reply for a bind whose history bookkeeping
// failed. The registry worker treats any error that is not a QueueFailure as
// fatal, so a statement error here would otherwise stop the collector.
const portHistoryUnavailable = "port history update failed"

// portHistoryFailure keeps context and QueueFailure errors and turns any other
// bookkeeping error into a 500 that fails only this request. The transaction
// is still rolled back; a failed rollback still ends the worker through
// ErrJournalConnection.
func portHistoryFailure(err error) error {
	var failure *QueueFailure
	if err == nil || errors.As(err, &failure) || errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return &QueueFailure{500, portHistoryUnavailable}
}

type portHistoryRequest struct {
	Action string `json:"action"`
	Port   string `json:"port"`
	Serial string `json:"serial"`
	Limit  int    `json:"limit"`
}

type portHistoryRow struct {
	Port         string   `json:"port"`
	Alias        string   `json:"alias"`
	Serial       string   `json:"serial"`
	ConnectionID string   `json:"connection_id"`
	From         float64  `json:"from"`
	To           *float64 `json:"to"`
	Source       string   `json:"source"`
}

type portHistoryReply struct {
	Intervals []portHistoryRow `json:"intervals"`
}

func readPortHistory(ctx context.Context, db *sql.Conn, req portHistoryRequest) (portHistoryReply, error) {
	reply := portHistoryReply{Intervals: make([]portHistoryRow, 0)}
	if req.Action != "" && req.Action != "list" {
		return reply, &QueueFailure{400, "invalid port history action"}
	}
	if (req.Port == "") == (req.Serial == "") {
		return reply, &QueueFailure{400, "specify exactly one of port or serial"}
	}
	if req.Port != "" && (!validIdentityPath(req.Port) || utf8.RuneCountInString(req.Port) > 2048) {
		return reply, &QueueFailure{400, "invalid port history port"}
	}
	if req.Serial != "" && !validRegistrySerial(req.Serial) {
		return reply, &QueueFailure{400, "invalid port history serial"}
	}
	limit := req.Limit
	if limit == 0 {
		limit = 200
	}
	if limit < 1 || limit > 500 {
		return reply, &QueueFailure{400, "invalid port history limit"}
	}
	column, value := "port", req.Port
	if req.Serial != "" {
		column, value = "serial", req.Serial
	}
	rows, err := db.QueryContext(ctx, `SELECT port,alias,serial,connection_id,from_ts,to_ts,source
		FROM port_intervals WHERE `+column+`=? ORDER BY from_ts DESC, id DESC LIMIT ?`, value, limit)
	if err != nil {
		return reply, err
	}
	defer rows.Close()
	for rows.Next() {
		var row portHistoryRow
		var to sql.NullFloat64
		if err := rows.Scan(&row.Port, &row.Alias, &row.Serial, &row.ConnectionID,
			&row.From, &to, &row.Source); err != nil {
			return reply, err
		}
		if to.Valid {
			value := to.Float64
			row.To = &value
		}
		reply.Intervals = append(reply.Intervals, row)
	}
	return reply, rows.Err()
}
