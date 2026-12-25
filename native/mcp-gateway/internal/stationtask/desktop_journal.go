package stationtask

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"time"
	"unicode/utf8"
)

const desktopTaskKind = "desktop-input"
const interruptedReason = "collector restarted; execution outcome may be partial; not automatically replayed"

var desktopDigest = regexp.MustCompile(`^[a-f0-9]{64}$`)
var desktopToken = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

type desktopAdmission struct {
	Actor        string `json:"actor"`
	ClientID     string `json:"client_id"`
	Serial       string `json:"serial"`
	ConnectionID string `json:"connection_id"`
	RequestID    string `json:"request_id"`
	InputDigest  string `json:"input_digest"`
	Active       int    `json:"active"`
	Limit        int    `json:"limit"`
	Closing      bool   `json:"closing"`
}

type desktopAdmissionResult struct {
	TaskID   string `json:"task_id"`
	Replayed bool   `json:"replayed"`
}

type desktopTransition struct {
	TaskID    string          `json:"task_id"`
	Event     string          `json:"event"`
	Result    json.RawMessage `json:"result"`
	Outcome   string          `json:"outcome"`
	Error     string          `json:"error"`
	Cancelled bool            `json:"cancelled"`
	Entered   bool            `json:"entered"`
}

func desktopTransaction[T any](ctx context.Context, db *sql.Conn, run func(*sql.Tx) (T, error)) (value T, err error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return value, fmt.Errorf("begin desktop journal transaction: %w", err)
	}
	defer func() {
		if rollback := tx.Rollback(); rollback != nil && !errors.Is(rollback, sql.ErrTxDone) {
			err = errors.Join(err, ErrJournalConnection, fmt.Errorf("roll back desktop journal: %w", rollback))
		}
	}()
	if value, err = run(tx); err != nil {
		return value, err
	}
	if err := tx.Commit(); err != nil {
		return value, errors.Join(ErrJournalConnection, fmt.Errorf("commit desktop journal: %w", err))
	}
	return value, nil
}

func desktopJournalTime() float64 {
	now := time.Now()
	return float64(now.Unix()) + float64(now.Nanosecond())/1e9
}

type desktopActivity struct {
	Serial string `json:"serial"`
	Actor  string `json:"actor"`
	Action string `json:"action"`
	Detail string `json:"detail"`
}

func recordDesktopActivity(ctx context.Context, db *sql.Conn, a desktopActivity) (bool, error) {
	if a.Serial == "" || len(a.Serial) > 100 || a.Actor == "" || utf8.RuneCountInString(a.Actor) > 80 ||
		len(a.Detail) > 2048 || (a.Action != "desktop-connection" && a.Action != "desktop-adb" && a.Action != "desktop-serial" && a.Action != "desktop-clipboard-read") {
		return false, &QueueFailure{400, "invalid desktop activity"}
	}
	return recordTaskActivity(ctx, db, a)
}

func recordTaskActivity(ctx context.Context, db *sql.Conn, a desktopActivity) (bool, error) {
	row, err := db.ExecContext(ctx, `INSERT INTO events (serial,ts,actor,action,detail)
		SELECT serial,?,?,?,? FROM boards WHERE serial=?`, desktopJournalTime(), a.Actor, a.Action, a.Detail, a.Serial)
	if err != nil {
		return false, err
	}
	count, err := row.RowsAffected()
	if err != nil {
		return false, err
	}
	if count != 1 {
		return false, &QueueFailure{404, "board not found"}
	}
	return true, nil
}

func validateDesktopAdmission(a desktopAdmission) error {
	switch {
	case a.Actor == "" || utf8.RuneCountInString(a.Actor) > 80:
		return &QueueFailure{400, "invalid task kind or actor"}
	case a.ClientID != "" && (!desktopToken.MatchString(a.ClientID) || len(a.ClientID) > 80):
		return &QueueFailure{400, "invalid task client"}
	case a.Serial == "" || len(a.Serial) > 100 || !validConnection(&a.ConnectionID):
		return &QueueFailure{400, "invalid task identity"}
	case !requestIDPattern.MatchString(a.RequestID):
		return &QueueFailure{400, "invalid flash request ID"}
	case !desktopDigest.MatchString(a.InputDigest):
		return &QueueFailure{400, "invalid flash input digest"}
	case a.Active < 0 || a.Limit < 1:
		return &QueueFailure{400, "invalid worker capacity"}
	default:
		return nil
	}
}

const desktopBoundConnection = `
	SELECT 1 FROM connection_identities AS c JOIN boards AS b ON b.serial=c.serial
	WHERE c.connection_id=? AND c.serial=?
	AND NOT EXISTS (SELECT 1 FROM identity_conflicts WHERE serial=c.serial)
	AND NOT EXISTS (SELECT 1 FROM events WHERE serial=c.serial AND action='serial-attachment-retired' AND detail=c.connection_id)`

func desktopValidateTarget(ctx context.Context, tx *sql.Tx, connection, serial string) error {
	var bound int
	err := tx.QueryRowContext(ctx, desktopBoundConnection, connection, serial).Scan(&bound)
	if errors.Is(err, sql.ErrNoRows) {
		return &QueueFailure{409, "desktop board connection identity changed"}
	}
	return err
}

func acceptDesktop(ctx context.Context, db *sql.Conn, a desktopAdmission) (desktopAdmissionResult, error) {
	return acceptDesktopTask(ctx, db, a, false)
}

func acceptDesktopTask(ctx context.Context, db *sql.Conn, a desktopAdmission, inspectBoardHolds bool) (desktopAdmissionResult, error) {
	if err := validateDesktopAdmission(a); err != nil {
		return desktopAdmissionResult{}, err
	}
	return desktopTransaction(ctx, db, func(tx *sql.Tx) (reply desktopAdmissionResult, err error) {
		snapshot := admissionSnapshot{Active: a.Active, Limit: a.Limit, Closing: a.Closing, SubmittedDigest: a.InputDigest}
		var savedKind string
		err = tx.QueryRowContext(ctx, `
			SELECT r.task_id,r.input_digest,t.kind FROM flash_requests AS r JOIN tasks AS t ON t.id=r.task_id
			WHERE r.actor=? AND r.request_id=?`, a.Actor, a.RequestID).
			Scan(&snapshot.ExistingID, &snapshot.ExistingDigest, &savedKind)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return reply, err
		}
		plan, err := admit(snapshot)
		if err != nil {
			return reply, err
		}
		switch plan.Action {
		case "replay":
			if savedKind == desktopTaskKind {
				return desktopAdmissionResult{TaskID: plan.TaskID, Replayed: true}, nil
			}
			return reply, &QueueFailure{409, "flash request ID was already used with different input"}
		case "conflict":
			return reply, &QueueFailure{409, "flash request ID was already used with different input"}
		case "stopping":
			return reply, &QueueFailure{503, "collector is stopping"}
		case "busy":
			return reply, &QueueFailure{429, "too many active tasks"}
		}
		// The durable connection identity is a historical binding. The desktop
		// adapter also checks the live device/connection ID before physical input.
		if err := desktopValidateTarget(ctx, tx, a.ConnectionID, a.Serial); err != nil {
			return reply, err
		}
		if inspectBoardHolds {
			if err := checkBoardHolds(ctx, tx, a.Serial); err != nil {
				return reply, err
			}
		}
		client := a.ClientID
		if a.Actor != "web" {
			client = ""
		}
		now := desktopJournalTime()
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO tasks (id,kind,actor,client_id,state,progress,result,error,created,updated,cancel_requested)
			VALUES (?,?,?,?,'queued','{}','{"_task_outcome":"not-issued"}','',?,?,0)`,
			plan.TaskID, desktopTaskKind, a.Actor, client, now, now); err != nil {
			return reply, err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO task_targets (task_id,serial,connection_id) VALUES (?,?,?)",
			plan.TaskID, a.Serial, a.ConnectionID); err != nil {
			return reply, err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO flash_requests (actor,request_id,input_digest,task_id) VALUES (?,?,?,?)",
			a.Actor, a.RequestID, a.InputDigest, plan.TaskID); err != nil {
			return reply, err
		}
		return desktopAdmissionResult{TaskID: plan.TaskID}, nil
	})
}

func decodeDesktopResult(raw json.RawMessage, complete bool) (map[string]json.RawMessage, error) {
	invalid := &QueueFailure{400, "invalid desktop task result"}
	if len(raw) == 0 || string(raw) == "null" {
		if complete {
			return nil, invalid
		}
		return nil, nil
	}
	var result map[string]json.RawMessage
	if len(raw) > 1024 || json.Unmarshal(raw, &result) != nil || len(result) < 2 || len(result) > 5 {
		return nil, invalid
	}
	for key := range result {
		switch key {
		case "session_id", "action", "input_result", "application_result", "desktop_route":
		default:
			return nil, invalid
		}
	}
	var session, action, input, application string
	if json.Unmarshal(result["session_id"], &session) != nil || !desktopToken.MatchString(session) ||
		json.Unmarshal(result["action"], &action) != nil {
		return nil, invalid
	}
	switch action {
	case "click", "scroll", "drag", "key", "text", "secret", "clipboard":
	default:
		return nil, invalid
	}
	fields := len(result)
	if value, exists := result["desktop_route"]; exists {
		var route string
		if json.Unmarshal(value, &route) != nil {
			return nil, invalid
		}
		switch route {
		case "rdp-usb", "rdp-network", "vnc-usb", "vnc-network", "helper":
		default:
			return nil, invalid
		}
		fields--
	}
	if fields == 2 && !complete {
		return result, nil
	}
	expectedApplication := "observe-screen"
	if action == "clipboard" {
		expectedApplication = "clipboard-only"
	}
	if fields != 4 || json.Unmarshal(result["input_result"], &input) != nil || input != "sent" ||
		json.Unmarshal(result["application_result"], &application) != nil || application != expectedApplication {
		return nil, invalid
	}
	return result, nil
}

func validateDesktopTransition(req desktopTransition) (map[string]json.RawMessage, error) {
	invalid := &QueueFailure{400, "invalid desktop task transition"}
	if !taskReceiptID.MatchString(req.TaskID) || utf8.RuneCountInString(req.Error) > 2048 ||
		(req.Event != "fail" && (req.Error != "" || req.Cancelled || req.Entered)) {
		return nil, invalid
	}
	switch req.Event {
	case "issue", "complete", "fail":
		if req.Outcome != "" {
			return nil, invalid
		}
	case "update":
		if req.Outcome != "" && req.Outcome != "acknowledged" {
			return nil, invalid
		}
	default:
		return nil, invalid
	}
	return decodeDesktopResult(req.Result, req.Event == "complete")
}

func desktopRecordedError(value string, cancelled bool) string {
	// Provider exceptions may include a command or temporary file containing a
	// credential. Persist only known messages defined by the desktop adapter.
	switch value {
	case "desktop session closed", "设备连接已变化，请重新截图", "请先重新截图观察当前桌面",
		"显示模式已变化，请重新截图", "输入坐标超出已观察画面",
		"图形输入结果未知，请先截图核对，不要重放输入", "worker could not start":
		return value
	}
	if cancelled {
		return "task cancelled"
	}
	return "desktop input failed"
}

func changeDesktop(ctx context.Context, db *sql.Conn, req desktopTransition) (bool, error) {
	return changeDesktopTask(ctx, db, req, false)
}

func changeDesktopTask(ctx context.Context, db *sql.Conn, req desktopTransition, inspectBoardHolds bool) (bool, error) {
	value, err := validateDesktopTransition(req)
	if err != nil {
		return false, err
	}
	return desktopTransaction(ctx, db, func(tx *sql.Tx) (bool, error) {
		row := request{Kind: desktopTaskKind, Event: req.Event, Cancelled: req.Cancelled, Entered: req.Entered}
		var saved sql.NullString
		var cancelled bool
		err := tx.QueryRowContext(ctx, "SELECT state,result,cancel_requested FROM tasks WHERE id=? AND kind=?",
			req.TaskID, desktopTaskKind).Scan(&row.State, &saved, &cancelled)
		if errors.Is(err, sql.ErrNoRows) {
			return false, &QueueFailure{404, "task not found"}
		}
		if err != nil {
			return false, err
		}
		previous, err := readJournalResult(saved)
		if err != nil {
			return false, err
		}
		row.Outcome = journalOutcome(previous)
		if req.Event == "issue" {
			action := planIssue(issueSnapshot{State: row.State, CancelRequested: cancelled})
			if action == "cancelled" {
				return false, &QueueFailure{409, "task cancelled"}
			}
			if action != "issue" || row.Outcome != "not-issued" {
				return false, &QueueFailure{409, "task changed before dispatch"}
			}
			var serial, connection string
			err := tx.QueryRowContext(ctx, "SELECT serial,connection_id FROM task_targets WHERE task_id=?", req.TaskID).
				Scan(&serial, &connection)
			if errors.Is(err, sql.ErrNoRows) {
				return false, &QueueFailure{409, "desktop board connection identity changed"}
			}
			if err != nil {
				return false, err
			}
			if err := desktopValidateTarget(ctx, tx, connection, serial); err != nil {
				return false, err
			}
			if inspectBoardHolds {
				if err := checkBoardHolds(ctx, tx, serial); err != nil {
					return false, err
				}
			}
		} else if row.State != "queued" && row.State != "running" {
			return false, nil
		}
		if route := previous["desktop_route"]; value != nil && route != nil && !bytes.Equal(route, value["desktop_route"]) {
			return false, &QueueFailure{409, "desktop task transport changed"}
		}
		if value == nil {
			value = previous
		}
		state, outcome := row.State, row.Outcome
		switch req.Event {
		case "issue":
			outcome = "issued"
		case "update":
			if req.Outcome != "" {
				if row.State != "running" || (outcome != "issued" && outcome != "acknowledged") {
					return false, &QueueFailure{409, "desktop task has not been issued"}
				}
				outcome = req.Outcome
			}
		default:
			if req.Event == "complete" && (row.State != "running" || (outcome != "issued" && outcome != "acknowledged")) {
				return false, &QueueFailure{409, "desktop task has not been issued"}
			}
			if cleanup, exists := previous["cleanup_confirmed"]; exists {
				var confirmed bool
				if json.Unmarshal(cleanup, &confirmed) == nil && string(cleanup) != "null" {
					row.CleanupConfirmed = &confirmed
				}
			}
			plan, err := decide(row)
			if err != nil {
				return false, err
			}
			state, outcome = plan.State, plan.Outcome
		}
		value["_task_outcome"] = json.RawMessage(strconv.Quote(outcome))
		result, err := json.Marshal(value)
		if err != nil {
			return false, err
		}
		changed, err := tx.ExecContext(ctx, `
			UPDATE tasks SET state=?,result=?,updated=?,error=CASE WHEN ?='fail' THEN ? ELSE error END
			WHERE id=? AND kind=? AND state=? AND result IS ? AND cancel_requested=?`,
			state, string(result), desktopJournalTime(), req.Event, desktopRecordedError(req.Error, req.Cancelled),
			req.TaskID, desktopTaskKind, row.State, saved, cancelled)
		if err != nil {
			return false, err
		}
		n, err := changed.RowsAffected()
		if err != nil {
			return false, err
		}
		if n != 1 {
			return false, errors.New("desktop state changed during its write transaction")
		}
		return true, nil
	})
}

// RecoverDesktop runs before exposing the desktop runtime and before it starts
// any workers. Other execution kinds still need their original recovery owner.
func RecoverDesktop(ctx context.Context, db *sql.Conn) (int, error) {
	return desktopTransaction(ctx, db, func(tx *sql.Tx) (int, error) {
		rows, err := tx.QueryContext(ctx, `
			SELECT id,kind,state,result FROM tasks WHERE state IN ('queued','running')`)
		if err != nil {
			return 0, err
		}
		defer rows.Close()
		type recovery struct {
			id     string
			result string
		}
		var pending []recovery
		for rows.Next() {
			var id string
			row := request{Event: "restart"}
			var saved sql.NullString
			if err := rows.Scan(&id, &row.Kind, &row.State, &saved); err != nil {
				return 0, err
			}
			if row.Kind != desktopTaskKind {
				return 0, &QueueFailure{409, "other unfinished tasks require the original registry owner"}
			}
			value, err := readJournalResult(saved)
			if err != nil {
				return 0, err
			}
			row.Outcome = journalOutcome(value)
			plan, err := decide(row)
			if err != nil {
				return 0, err
			}
			value["_task_outcome"] = json.RawMessage(strconv.Quote(plan.Outcome))
			encoded, err := json.Marshal(value)
			if err != nil {
				return 0, err
			}
			pending = append(pending, recovery{id, string(encoded)})
		}
		if err := rows.Err(); err != nil {
			return 0, err
		}
		if err := rows.Close(); err != nil {
			return 0, err
		}
		now := desktopJournalTime()
		for _, row := range pending {
			if _, err := tx.ExecContext(ctx, `
				UPDATE tasks SET state='interrupted',result=?,updated=?,error=? WHERE id=? AND kind=?`,
				row.result, now, interruptedReason, row.id, desktopTaskKind); err != nil {
				return 0, err
			}
			if _, err := tx.ExecContext(ctx, "UPDATE flash_resource_holds SET state='recovery',updated=? WHERE task_id=? AND state='active'",
				now, row.id); err != nil {
				return 0, err
			}
		}
		return len(pending), nil
	})
}
