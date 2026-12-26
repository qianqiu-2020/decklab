package stationtask

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type terminalJournalRequest struct {
	Action        string                  `json:"action"`
	Serial        string                  `json:"serial"`
	SID           string                  `json:"sid"`
	Actor         string                  `json:"actor"`
	Title         string                  `json:"title"`
	Address       string                  `json:"address"`
	Completed     *bool                   `json:"completed"`
	ExitCode      *int                    `json:"exit_code"`
	Kind          string                  `json:"kind"`
	SessionOffset int64                   `json:"session_offset"`
	EventOffset   int64                   `json:"event_offset"`
	Limit         int                     `json:"limit"`
	Event         string                  `json:"event"`
	Detail        string                  `json:"detail"`
	ConnectionID  string                  `json:"connection_id"`
	User          string                  `json:"ssh_user"`
	Password      string                  `json:"ssh_password"`
	Revision      *int64                  `json:"revision"`
	Capture       []terminalCaptureRecord `json:"capture"`
}

const terminalCaptureLimit = 512

type terminalCaptureRecord struct {
	Serial string                `json:"serial"`
	Event  terminalCaptureDetail `json:"event"`
}

type terminalCaptureDetail struct {
	Event          string  `json:"event"`
	At             float64 `json:"at"`
	ConnectionID   string  `json:"connection_id"`
	Received       int64   `json:"received"`
	ReconnectMS    int64   `json:"reconnect_ms,omitempty"`
	DisconnectedAt float64 `json:"disconnected_at,omitempty"`
}

type archivedTerminalSession struct {
	SID       string   `json:"sid"`
	Serial    string   `json:"serial"`
	Actor     string   `json:"actor"`
	Title     string   `json:"title"`
	Address   string   `json:"ip"`
	Started   float64  `json:"started"`
	Ended     *float64 `json:"ended"`
	Status    string   `json:"status"`
	Completed *int     `json:"completed"`
	ExitCode  *int     `json:"exit_code"`
}

type archivedTerminalEvent struct {
	ID     int64   `json:"id"`
	Serial string  `json:"serial"`
	At     float64 `json:"ts"`
	Actor  string  `json:"actor"`
	Action string  `json:"action"`
	Detail string  `json:"detail"`
}

type terminalHistoryPage struct {
	Sessions     []archivedTerminalSession `json:"sessions"`
	Events       []archivedTerminalEvent   `json:"events"`
	SessionTotal int64                     `json:"session_total"`
	EventTotal   int64                     `json:"event_total"`
}

type terminalLoginMetadata struct {
	User     string `json:"user"`
	Revision int64  `json:"revision"`
	Saved    bool   `json:"saved"`
}

type terminalJournalReply struct {
	Changed *bool                  `json:"changed,omitempty"`
	History *terminalHistoryPage   `json:"history,omitempty"`
	Capture *[]json.RawMessage     `json:"capture,omitempty"`
	Login   *terminalLoginMetadata `json:"login,omitempty"`
}

var terminalSessionID = regexp.MustCompile(`^(ssh|adb)[[:xdigit:]]{24}$`)
var invalidTerminalJournal = &QueueFailure{400, "invalid terminal journal request"}

func terminalHistory(ctx context.Context, conn journalReader, req terminalJournalRequest) (terminalJournalReply, error) {
	if !validRegistrySerial(req.Serial) {
		return terminalJournalReply{}, invalidTerminalJournal
	}
	switch req.Action {
	case "history":
		page, err := readTerminalHistory(ctx, conn, req)
		return terminalJournalReply{History: page}, err
	case "capture":
		events, err := readTerminalCapture(ctx, conn, req.Serial)
		return terminalJournalReply{Capture: &events}, err
	default:
		return terminalJournalReply{}, invalidTerminalJournal
	}
}

func terminalJournal(ctx context.Context, conn *sql.Conn, req terminalJournalRequest) (terminalJournalReply, error) {
	if !validRegistrySerial(req.Serial) && req.Action != "close" && req.Action != "capture-log" {
		return terminalJournalReply{}, invalidTerminalJournal
	}
	switch req.Action {
	case "history", "capture":
		return terminalHistory(ctx, conn, req)
	case "capture-log":
		err := storeTerminalCapture(ctx, conn, req.Capture)
		saved := err == nil
		return terminalJournalReply{Changed: &saved}, err
	case "login-metadata":
		metadata, err := readTerminalLoginMetadata(ctx, conn, req.Serial)
		return terminalJournalReply{Login: &metadata}, err
	case "identified":
		if !validTerminalConnection(req.ConnectionID) {
			return terminalJournalReply{}, invalidTerminalJournal
		}
		known, err := terminalIdentityProof(ctx, conn, req.Serial, req.ConnectionID)
		return terminalJournalReply{Changed: &known}, err
	case "save-login":
		saved, err := saveTerminalLogin(ctx, conn, req)
		return terminalJournalReply{Changed: &saved}, err
	case "event":
		err := insertTerminalControlEvent(ctx, conn, req)
		changed := err == nil
		return terminalJournalReply{Changed: &changed}, err
	case "open", "close", "result":
		err := mutateTerminalSession(ctx, conn, req)
		changed := err == nil
		return terminalJournalReply{Changed: &changed}, err
	default:
		return terminalJournalReply{}, invalidTerminalJournal
	}
}

func terminalTime() float64 {
	return float64(time.Now().UnixMicro()) / 1e6
}

func validTerminalConnection(connection string) bool {
	return connection != "" && len(connection) <= 80 && !strings.ContainsRune(connection, 0)
}

// The collector checks the live session and its control revision. SQLite is
// authoritative for the archive and binds results to their original actor.
func mutateTerminalSession(ctx context.Context, conn *sql.Conn, req terminalJournalRequest) error {
	if !terminalSessionID.MatchString(req.SID) {
		return invalidTerminalJournal
	}
	switch req.Action {
	case "open":
		if req.Actor == "" || utf8.RuneCountInString(req.Actor) > 80 ||
			utf8.RuneCountInString(req.Title) > 2048 || req.Address == "" || len(req.Address) > 1024 {
			return invalidTerminalJournal
		}
		result, err := conn.ExecContext(ctx, `INSERT INTO sessions(sid,serial,actor,title,ip,started,status)
			SELECT ?,serial,?,?,?,?,'active' FROM boards WHERE serial=?
			AND NOT EXISTS (SELECT 1 FROM identity_conflicts WHERE serial=?)
			ON CONFLICT(sid) DO NOTHING`,
			req.SID, req.Actor, req.Title, req.Address, terminalTime(), req.Serial, req.Serial)
		if err != nil {
			return err
		}
		if count, err := result.RowsAffected(); err != nil || count != 0 {
			return err
		}
		return &QueueFailure{409, "terminal session identity changed"}
	case "close":
		_, err := conn.ExecContext(ctx, `UPDATE sessions SET ended=?,status=CASE
			WHEN completed=1 THEN 'completed' WHEN completed=0 THEN 'unknown' ELSE 'closed' END
			WHERE sid=? AND ended IS NULL`, terminalTime(), req.SID)
		return err
	case "result":
		if req.Actor == "" || utf8.RuneCountInString(req.Actor) > 80 || req.Completed == nil ||
			*req.Completed != (req.ExitCode != nil) || (req.ExitCode != nil && (*req.ExitCode < 0 || *req.ExitCode > 255)) {
			return invalidTerminalJournal
		}
		status := "unknown"
		if *req.Completed {
			status = "completed"
		}
		result, err := conn.ExecContext(ctx, `UPDATE sessions SET completed=?,exit_code=?,status=?
			WHERE serial=? AND sid=? AND actor=?`, *req.Completed, req.ExitCode, status, req.Serial, req.SID, req.Actor)
		if err != nil {
			return err
		}
		if count, err := result.RowsAffected(); err != nil || count != 0 {
			return err
		}
		return &QueueFailure{404, "terminal session not found"}
	}
	return invalidTerminalJournal
}

func readTerminalHistory(ctx context.Context, conn journalReader, req terminalJournalRequest) (*terminalHistoryPage, error) {
	if (req.Kind != "" && req.Kind != "ssh" && req.Kind != "adb") ||
		req.SessionOffset < 0 || req.EventOffset < 0 || req.Limit < 1 || req.Limit > 50 {
		return nil, invalidTerminalJournal
	}
	page := &terminalHistoryPage{Sessions: []archivedTerminalSession{}, Events: []archivedTerminalEvent{}}
	rows, err := conn.QueryContext(ctx, `SELECT sid,serial,actor,title,ip,started,ended,status,completed,exit_code
		FROM sessions WHERE serial=? AND sid LIKE ? ORDER BY started DESC,sid LIMIT ? OFFSET ?`,
		req.Serial, req.Kind+"%", req.Limit, req.SessionOffset)
	if err != nil {
		return nil, err
	}
	page.Sessions, err = scanTerminalRows(rows, page.Sessions, func(row *archivedTerminalSession) error {
		return rows.Scan(&row.SID, &row.Serial, &row.Actor, &row.Title, &row.Address,
			&row.Started, &row.Ended, &row.Status, &row.Completed, &row.ExitCode)
	})
	if err != nil {
		return nil, err
	}
	rows, err = conn.QueryContext(ctx, `SELECT id,serial,ts,actor,action,detail FROM events
		WHERE serial=? AND action<>'session-send' ORDER BY id DESC LIMIT ? OFFSET ?`,
		req.Serial, req.Limit, req.EventOffset)
	if err != nil {
		return nil, err
	}
	page.Events, err = scanTerminalRows(rows, page.Events, func(row *archivedTerminalEvent) error {
		return rows.Scan(&row.ID, &row.Serial, &row.At, &row.Actor, &row.Action, &row.Detail)
	})
	if err != nil {
		return nil, err
	}
	if err := conn.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM sessions WHERE serial=? AND sid LIKE ?),
		(SELECT COUNT(*) FROM events WHERE serial=? AND action<>'session-send')`,
		req.Serial, req.Kind+"%", req.Serial).Scan(&page.SessionTotal, &page.EventTotal); err != nil {
		return nil, err
	}
	return page, nil
}

func scanTerminalRows[T any](rows *sql.Rows, result []T, scan func(*T) error) ([]T, error) {
	defer rows.Close()
	for rows.Next() {
		var row T
		if err := scan(&row); err != nil {
			return nil, err
		}
		result = append(result, row)
	}
	return result, rows.Err()
}

func readTerminalCapture(ctx context.Context, conn journalReader, serial string) ([]json.RawMessage, error) {
	rows, err := conn.QueryContext(ctx, `SELECT detail FROM events WHERE serial=? AND actor='collector'
		AND action LIKE 'serial-%' ORDER BY id DESC LIMIT 24`, serial)
	if err != nil {
		return nil, err
	}
	return scanTerminalRows(rows, []json.RawMessage{}, func(row *json.RawMessage) error {
		var value string
		if err := rows.Scan(&value); err != nil {
			return err
		}
		if !json.Valid([]byte(value)) {
			return errors.New("invalid stored terminal capture event")
		}
		*row = json.RawMessage(value)
		return nil
	})
}

// A capture thread may report its final event after identity promotion.
// Follow the same proven attachment only when the original board identity
// has been replaced.
const insertCaptureSQL = `INSERT INTO events(serial,ts,actor,action,detail)
	SELECT b.serial,?,'collector',?,? FROM boards b
	WHERE b.serial=coalesce((SELECT serial FROM boards WHERE serial=?),
	  (SELECT serial FROM connection_identities WHERE connection_id=?))
	AND NOT EXISTS(SELECT 1 FROM events WHERE serial=b.serial AND actor='collector'
	  AND action=? AND detail=?)`

func storeTerminalCapture(ctx context.Context, conn *sql.Conn, records []terminalCaptureRecord) error {
	if len(records) == 0 || len(records) > terminalCaptureLimit {
		return invalidTerminalJournal
	}
	for _, row := range records {
		event := row.Event
		if !validRegistrySerial(row.Serial) || !validTerminalConnection(event.ConnectionID) ||
			event.At <= 0 || event.Received < 0 ||
			event.ReconnectMS < 0 || event.ReconnectMS > 2000 || event.DisconnectedAt < 0 ||
			event.ReconnectMS != 0 && event.Event != "serial-capture-started" ||
			event.DisconnectedAt != 0 && event.ReconnectMS == 0 {
			return invalidTerminalJournal
		}
		switch event.Event {
		case "serial-capture-started", "serial-collector-stopped", "serial-capture-paused",
			"serial-reader-disconnected", "serial-archive-write-failed", "serial-archive-write-resumed":
		default:
			return invalidTerminalJournal
		}
	}
	_, err := desktopTransaction(ctx, conn, func(tx *sql.Tx) (bool, error) {
		for _, row := range records {
			event := row.Event
			detail, err := json.Marshal(event)
			if err != nil {
				return false, err
			}
			if _, err := tx.ExecContext(ctx, insertCaptureSQL, terminalTime(), event.Event, string(detail),
				row.Serial, event.ConnectionID, event.Event, string(detail)); err != nil {
				return false, err
			}
		}
		return true, nil
	})
	return err
}

func insertTerminalControlEvent(ctx context.Context, conn *sql.Conn, req terminalJournalRequest) error {
	if req.Actor == "" || utf8.RuneCountInString(req.Actor) > 80 || utf8.RuneCountInString(req.Detail) > 2048 {
		return invalidTerminalJournal
	}
	switch req.Event {
	case "session-takeover", "session-release":
		if !terminalSessionID.MatchString(req.Detail) {
			return invalidTerminalJournal
		}
	case "input-claim", "input-release", "operation-cancel", "maintainer-recovery":
	default:
		return invalidTerminalJournal
	}
	_, err := conn.ExecContext(ctx, `INSERT INTO events(serial,ts,actor,action,detail) VALUES(?,?,?,?,?)`,
		req.Serial, terminalTime(), req.Actor, req.Event, req.Detail)
	return err
}

type terminalIdentityReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func terminalIdentityProof(ctx context.Context, db terminalIdentityReader, serial, connection string) (bool, error) {
	var known bool
	err := db.QueryRowContext(ctx, "SELECT EXISTS("+desktopBoundConnection+")", connection, serial).Scan(&known)
	return known, err
}

func readTerminalLoginMetadata(ctx context.Context, db terminalIdentityReader, serial string) (terminalLoginMetadata, error) {
	var result terminalLoginMetadata
	err := db.QueryRowContext(ctx, `SELECT ssh_user,revision FROM ssh_credentials WHERE serial=?
		AND NOT EXISTS(SELECT 1 FROM identity_conflicts WHERE serial=?)`, serial, serial).
		Scan(&result.User, &result.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return result, nil
	}
	result.Saved = err == nil
	return result, err
}

func saveTerminalLogin(ctx context.Context, conn *sql.Conn, req terminalJournalRequest) (bool, error) {
	if !validTerminalConnection(req.ConnectionID) || req.Revision == nil || *req.Revision < 0 ||
		req.User == "" || utf8.RuneCountInString(req.User) > 128 || strings.HasPrefix(req.User, "-") ||
		strings.ContainsRune(req.User, '@') || strings.ContainsFunc(req.User, func(ch rune) bool {
		return unicode.IsSpace(ch) || !unicode.IsPrint(ch)
	}) || utf8.RuneCountInString(req.Password) > 4096 || strings.ContainsAny(req.Password, "\r\n\x00") {
		return false, invalidTerminalJournal
	}
	// The caller verifies authentication and live attachment first. Compare
	// both persistent identity and the credential revision in this transaction.
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	known, err := terminalIdentityProof(ctx, tx, req.Serial, req.ConnectionID)
	if err != nil || !known {
		return false, err
	}
	current, err := readTerminalLoginMetadata(ctx, tx, req.Serial)
	if err != nil || current.Revision != *req.Revision || current.Revision == math.MaxInt64 {
		return false, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO ssh_credentials(serial,ssh_user,ssh_password,revision) VALUES(?,?,?,?)
		ON CONFLICT(serial) DO UPDATE SET ssh_user=excluded.ssh_user,ssh_password=excluded.ssh_password,
		revision=excluded.revision`, req.Serial, req.User, req.Password, current.Revision+1)
	if err != nil {
		return false, err
	}
	err = tx.Commit()
	return err == nil, err
}
