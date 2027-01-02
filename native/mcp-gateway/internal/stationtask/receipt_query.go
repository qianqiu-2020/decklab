package stationtask

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationshell"
)

type ReceiptQuery struct {
	// A live collector snapshot, never read from a request or persisted.
	PendingImages map[string]bool `json:"-"`
	// Only the in-process, board-scoped round reader needs the full history.
	TeamArchive         bool    `json:"-"`
	Actor               string  `json:"actor"`
	TaskID              *string `json:"task_id"`
	RequestID           *string `json:"request_id"`
	Serial              *string `json:"serial"`
	ConnectionID        *string `json:"connection_id"`
	TargetID            *string `json:"target_id"`
	TargetSerial        *string `json:"target_serial"`
	Limit               int     `json:"limit"`
	Offset              int64   `json:"offset"`
	HideBatches         bool    `json:"hide_batches,omitempty"`
	FlashHistory        bool    `json:"flash_history"`
	FlashEventsAfter    *int64  `json:"flash_events_after"`
	CommandsAfter       *int64  `json:"commands_after,omitempty"`
	CommandsLimit       int     `json:"commands_limit,omitempty"`
	CaseHistory         bool    `json:"case_history,omitempty"`
	ActiveCases         bool    `json:"active_cases,omitempty"`
	FileTransferHistory bool    `json:"file_transfer_history"`
	ConnectionScope     bool    `json:"connection_scope"`
}

type taskTarget struct {
	Serial         string  `json:"serial"`
	ConnectionID   string  `json:"connection_id"`
	ResolvedSerial *string `json:"resolved_serial,omitempty"`
}

type flashTarget struct {
	TargetID   string `json:"target_id"`
	Generation string `json:"generation"`
}

type TaskReceipt struct {
	ImageRecoveryPending bool `json:"image_recovery_pending,omitempty"`

	LeaseChannel      string          `json:"lease_channel,omitempty"`
	LeaseGeneration   int64           `json:"lease_generation,omitempty"`
	SessionName       string          `json:"session_name,omitempty"`
	CommandSessionID  string          `json:"command_session_id,omitempty"`
	CommandIndex      int64           `json:"command_index,omitempty"`
	ID                string          `json:"id"`
	Kind              string          `json:"kind"`
	Actor             string          `json:"actor"`
	ClientID          string          `json:"client_id"`
	State             string          `json:"state"`
	Progress          json.RawMessage `json:"progress"`
	Result            json.RawMessage `json:"result"`
	Error             string          `json:"error"`
	Created           float64         `json:"created"`
	Updated           float64         `json:"updated"`
	CancelRequested   bool            `json:"cancel_requested"`
	CancelRequestedAt *float64        `json:"cancel_requested_at,omitempty"`
	CancelEffective   bool            `json:"cancel_effective"`
	CancelWaitSeconds *int64          `json:"cancel_wait_seconds,omitempty"`
	CancelHint        string          `json:"cancel_hint,omitempty"`
	ElapsedSeconds    int64           `json:"elapsed_seconds"`
	RequestID         *string         `json:"request_id"`
	Outcome           json.RawMessage `json:"outcome"`
	Targets           []taskTarget    `json:"targets"`
	BoardTargets      []string        `json:"board_targets,omitempty"`
	FlashTargets      []flashTarget   `json:"flash_targets,omitempty"`
	Flash             json.RawMessage `json:"flash,omitempty"`
}

type ReceiptReply struct {
	connectionErr error              // Internal only. A lost pinned connection invalidates the owner.
	Status        int                `json:"status"`
	Detail        string             `json:"detail,omitempty"`
	Task          *TaskReceipt       `json:"task,omitempty"`
	Tasks         *[]json.RawMessage `json:"tasks,omitempty"`
	FlashEvents   *flashEventsPage   `json:"flash_events,omitempty"`
	CommandPage   *commandPage       `json:"command_page,omitempty"`
}

const MaxReceiptBytes = 20 << 20

var (
	taskReceiptID    = regexp.MustCompile(`^[0-9a-f]{24}$`)
	requestIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{8,100}$`)
)

func readFailure(status int, detail string) ReceiptReply {
	return ReceiptReply{Status: status, Detail: detail}
}

func receiptUnavailable(err error, detail string) ReceiptReply {
	reply := readFailure(503, detail)
	if errors.Is(err, ErrJournalConnection) || errors.Is(err, sql.ErrConnDone) {
		reply.connectionErr = err
	}
	return reply
}

func validOptional(value *string, limit int) bool {
	return value == nil || len(*value) > 0 && len(*value) <= limit
}

func validConnection(value *string) bool {
	return value == nil || len(*value) > 0 && utf8.RuneCountInString(*value) <= 80
}

// ReadReceipt is a typed read on the owner's pinned SQLite connection. The
// authenticated HTTP caller supplies the actor and scope over its private pipe.
func ReadReceipt(ctx context.Context, conn *sql.Conn, req ReceiptQuery) ReceiptReply {
	if req.Actor == "" || utf8.RuneCountInString(req.Actor) > 80 {
		return readFailure(400, "invalid task actor")
	}
	if req.FlashEventsAfter != nil && (req.TaskID == nil || *req.FlashEventsAfter < 0) {
		return readFailure(400, "invalid flash event cursor")
	}
	if req.CommandsAfter != nil && (req.TaskID == nil || req.FlashEventsAfter != nil || *req.CommandsAfter < 0 ||
		req.CommandsLimit < 1 || req.CommandsLimit > 100) {
		return readFailure(400, "invalid command cursor")
	}
	if req.RequestID != nil {
		if req.TaskID != nil {
			return readFailure(400, "select a task ID or request ID, not both")
		}
		if !requestIDPattern.MatchString(*req.RequestID) {
			return readFailure(400, "invalid flash request ID")
		}
		var taskID, digest, kind string
		err := conn.QueryRowContext(ctx, boardSavedRequest, req.Actor, *req.RequestID).Scan(&taskID, &digest, &kind)
		if errors.Is(err, sql.ErrNoRows) {
			return readFailure(404, "task not found")
		}
		if err != nil {
			return receiptUnavailable(err, "task receipt unavailable")
		}
		req.TaskID = &taskID
	}
	if req.TaskID != nil {
		return queryOne(ctx, conn, req)
	}
	return queryList(ctx, conn, req)
}

func queryOne(ctx context.Context, conn *sql.Conn, req ReceiptQuery) ReceiptReply {
	if !taskReceiptID.MatchString(*req.TaskID) || !validOptional(req.Serial, 100) ||
		!validConnection(req.ConnectionID) {
		return readFailure(404, "task not found")
	}
	record, err := readTask(ctx, conn, *req.TaskID, req.Actor, req.HideBatches, req.TeamArchive)
	if errors.Is(err, sql.ErrNoRows) {
		return readFailure(404, "task not found")
	}
	if err != nil {
		return receiptUnavailable(err, "task receipt unavailable")
	}
	if !visibleReceipt(record, req) {
		return readFailure(404, "task not found")
	}
	if req.RequestID != nil {
		// Cached downloads can bind several request IDs to the same task.
		// A lookup by request returns the identity that resolved this receipt.
		record.RequestID = req.RequestID
	}
	record.ImageRecoveryPending = req.PendingImages[record.ID]
	reply := ReceiptReply{Status: 200, Task: &record}
	if req.CommandsAfter != nil {
		if record.Kind != commandSessionKind {
			return readFailure(404, "command session not found")
		}
		reply.CommandPage, err = readCommandPage(ctx, conn, record.ID, *req.CommandsAfter, req.CommandsLimit)
		if err != nil {
			return receiptUnavailable(err, "command session unavailable")
		}
	}
	if req.FlashEventsAfter != nil {
		if !record.IsFlashTask() || req.ConnectionID != nil || req.ConnectionScope {
			return readFailure(404, "task not found")
		}
		events, err := readFlashEvents(ctx, conn, record.ID, *req.FlashEventsAfter)
		if err != nil {
			return receiptUnavailable(err, "flash events unavailable")
		}
		reply.FlashEvents = &events
	}
	return reply
}

type flashEventsPage struct {
	Events []json.RawMessage `json:"events"`
	Next   int64             `json:"next_cursor"`
	More   bool              `json:"has_more"`
	Gap    bool              `json:"gap"`
}

type journalReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// IsFlashTask identifies the receipts used by flash history and support logs.
func (t *TaskReceipt) IsFlashTask() bool {
	switch t.Kind {
	case flashPrepareKind, flashProbeKind, ramBootKind, flashPreviewKind:
		return len(t.Flash) != 0
	}
	return false
}

func readFlashEvents(ctx context.Context, db journalReader, id string, after int64) (flashEventsPage, error) {
	result := flashEventsPage{Events: []json.RawMessage{}, Next: after}
	if after < 0 {
		return result, &QueueFailure{400, "invalid flash event cursor"}
	}
	var first sql.NullInt64
	if err := db.QueryRowContext(ctx, "SELECT min(cursor) FROM flash_events WHERE task_id=?", id).Scan(&first); err != nil {
		return result, err
	}
	result.Gap = first.Valid && after < first.Int64-1
	rows, err := db.QueryContext(ctx, `SELECT cursor,json_set(document,'$.cursor',cursor) FROM flash_events
		WHERE task_id=? AND cursor>? ORDER BY cursor LIMIT 101`, id, after)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	for rows.Next() {
		if len(result.Events) == 100 {
			result.More = true
			break
		}
		var row string
		if err := rows.Scan(&result.Next, &row); err != nil {
			return result, err
		}
		result.Events = append(result.Events, json.RawMessage(row))
	}
	return result, rows.Err()
}

func visibleReceipt(record TaskReceipt, req ReceiptQuery) bool {
	if req.TargetID != nil {
		found := false
		for _, target := range record.FlashTargets {
			found = found || target.TargetID == *req.TargetID
		}
		if !found {
			return false
		}
	}
	if req.ConnectionID != nil {
		if len(record.Targets) == 0 {
			return false
		}
		for _, target := range record.Targets {
			if target.ConnectionID != *req.ConnectionID {
				return false
			}
		}
	}
	if req.Serial == nil {
		return true
	}
	if len(record.BoardTargets) != 0 {
		for _, serial := range record.BoardTargets {
			if serial != *req.Serial {
				return false
			}
		}
		return true
	}
	if len(record.FlashTargets) != 0 || len(record.Targets) == 0 {
		return false
	}
	for _, target := range record.Targets {
		serial := target.Serial
		if target.ResolvedSerial != nil {
			serial = *target.ResolvedSerial
		} else if len(record.Targets) == 1 && serial == "" && record.Kind == "identify" {
			var legacy struct {
				Serial string `json:"serial"`
			}
			if json.Unmarshal(record.Result, &legacy) == nil {
				serial = legacy.Serial
			}
		}
		if serial != *req.Serial {
			return false
		}
	}
	return true
}

func queryList(ctx context.Context, conn *sql.Conn, req ReceiptQuery) ReceiptReply {
	if req.Limit < 1 || req.Limit > 100 || req.Offset < 0 {
		return readFailure(400, "invalid task pagination")
	}
	if req.TargetID != nil && !taskReceiptID.MatchString(*req.TargetID) {
		return readFailure(400, "invalid flash target filter")
	}
	if !validOptional(req.TargetSerial, 100) || !validOptional(req.Serial, 100) {
		return readFailure(400, "invalid task target serial")
	}
	if !validConnection(req.ConnectionID) {
		return readFailure(400, "invalid task connection")
	}
	var clauses []string
	var args []any
	// A command requiring recovery remains directly visible to its operator.
	clauses = append(clauses, `(NOT EXISTS(SELECT 1 FROM command_steps c WHERE c.id=tasks.id)
		OR EXISTS(SELECT 1 FROM flash_resource_holds h WHERE h.task_id=tasks.id AND h.state='recovery'))`)
	// Apply the same scope before pagination as for individual receipts.
	if req.HideBatches {
		clauses = append(clauses, outsideIdentificationBatch)
	}
	if req.FlashHistory {
		clauses = append(clauses, "kind IN ('flash','flash-inspect','flash-preview','ram-boot')")
	}
	if req.CaseHistory {
		// Do this before LIMIT. The commands executed by a single long plan
		// can otherwise displace every plan from the recent task list.
		clauses = append(clauses, "(kind IN ('board-test','team-plan','case-plan') OR (kind='serial-command' AND json_type(result,'$.serial_receipt.local_case')='object'))")
		if req.ActiveCases {
			clauses = append(clauses, "state IN ('queued','running')")
		}
	}
	if req.FileTransferHistory {
		clauses = append(clauses, "kind IN ('file-copy','file-upload','file-download')")
	}
	if req.Actor != "web" {
		clauses = append(clauses, "actor=?")
		args = append(args, req.Actor)
	}
	const effective = "COALESCE((SELECT serial FROM connection_identities c WHERE c.connection_id=t.connection_id)," +
		"NULLIF(t.serial,''),CASE WHEN tasks.kind='identify' AND " +
		"(SELECT COUNT(*) FROM task_targets WHERE task_id=tasks.id)=1 THEN json_extract(tasks.result,'$.serial') END,'')"
	if req.Serial != nil {
		clauses = append(clauses,
			"(EXISTS (SELECT 1 FROM task_targets t WHERE t.task_id=tasks.id) "+
				"OR EXISTS (SELECT 1 FROM task_board_targets b WHERE b.task_id=tasks.id))",
			"NOT EXISTS (SELECT 1 FROM task_targets t WHERE t.task_id=tasks.id AND "+effective+"<>?)",
			"NOT EXISTS (SELECT 1 FROM task_flash_targets f WHERE f.task_id=tasks.id "+
				"AND NOT EXISTS (SELECT 1 FROM task_board_targets b WHERE b.task_id=tasks.id))",
			"NOT EXISTS (SELECT 1 FROM task_board_targets b WHERE b.task_id=tasks.id AND b.serial<>?)")
		args = append(args, *req.Serial, *req.Serial)
	}
	if req.TargetSerial != nil {
		clauses = append(clauses, "(EXISTS (SELECT 1 FROM task_targets t WHERE t.task_id=tasks.id AND "+effective+"=?) "+
			"OR EXISTS (SELECT 1 FROM task_board_targets b WHERE b.task_id=tasks.id AND b.serial=?))")
		args = append(args, *req.TargetSerial, *req.TargetSerial)
	}
	if req.ConnectionID != nil {
		clauses = append(clauses, "EXISTS (SELECT 1 FROM task_targets WHERE task_id=tasks.id AND connection_id=?)")
		args = append(args, *req.ConnectionID)
		if req.ConnectionScope {
			clauses = append(clauses, "NOT EXISTS (SELECT 1 FROM task_targets WHERE task_id=tasks.id AND connection_id!=?)")
			args = append(args, *req.ConnectionID)
		}
	}
	if req.TargetID != nil {
		clauses = append(clauses, "EXISTS (SELECT 1 FROM task_flash_targets f WHERE f.task_id=tasks.id AND target_id=?)")
		args = append(args, *req.TargetID)
	}
	statement := "SELECT id FROM tasks"
	if len(clauses) != 0 {
		statement += " WHERE " + strings.Join(clauses, " AND ")
	}
	statement += " ORDER BY created DESC,id DESC LIMIT ? OFFSET ?"
	ids, err := readStrings(ctx, conn, statement, append(args, req.Limit, req.Offset)...)
	if err != nil {
		return receiptUnavailable(err, "task receipts unavailable")
	}
	result := make([]json.RawMessage, 0, len(ids))
	replyBytes := len(`{"status":200,"tasks":[]}`)
	for _, id := range ids {
		record, err := readTask(ctx, conn, id, req.Actor, false, false)
		if err != nil {
			return receiptUnavailable(err, "task receipts unavailable")
		}
		record.ImageRecoveryPending = req.PendingImages[record.ID]
		encoded, err := json.Marshal(record)
		if err != nil {
			return receiptUnavailable(err, "task receipts unavailable")
		}
		if len(result) != 0 {
			replyBytes++
		}
		replyBytes += len(encoded)
		if replyBytes > MaxReceiptBytes {
			return readFailure(413, "task query response too large")
		}
		result = append(result, encoded)
	}
	return ReceiptReply{Status: 200, Tasks: &result}
}

func readStrings(ctx context.Context, conn journalReader, statement string, args ...any) ([]string, error) {
	rows, err := conn.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []string
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			return nil, err
		}
		result = append(result, value)
	}
	return result, rows.Err()
}

// A batch may keep only its saved plan after interruption. Match its
// per-slot readers by batchReaderRequest, not by the parent ID alone.
// These predicates also guard request-ID lookups and flash event pages.
const outsideIdentificationBatch = `(kind!='hardware-enter-download' OR (
	json_extract(result,'$.operation') IS NOT 'identify-batch'
	AND NOT EXISTS (SELECT 1 FROM flash_details d WHERE d.task_id=tasks.id
		AND json_type(d.document,'$.identify_batch')='object')))
	AND (kind!='flash-inspect' OR NOT EXISTS (SELECT 1 FROM flash_details d
		JOIN flash_requests r ON r.task_id=d.task_id WHERE d.task_id=tasks.id
		AND r.request_id GLOB ('identify-usb-'||json_extract(d.document,'$.parent_task_id')||'-slot[0-3]')))`

func readTask(ctx context.Context, conn *sql.Conn, id, actor string, hideBatches, teamArchive bool) (TaskReceipt, error) {
	const detailQuery = "SELECT id,kind,actor,client_id,state,progress,result,error,created,updated,cancel_requested," +
		"CASE WHEN kind<>'command-session' THEN (SELECT request_id FROM flash_requests r WHERE r.task_id=tasks.id) END," +
		"(SELECT CASE WHEN tasks.kind='team-plan' AND NOT ? THEN json_remove(document,'$.round_archive') ELSE document END FROM flash_details d WHERE d.task_id=tasks.id) " +
		"FROM tasks WHERE id=?"
	statement := detailQuery
	if hideBatches {
		statement += " AND " + outsideIdentificationBatch
	}
	args := []any{teamArchive, id}
	if actor != "web" {
		statement += " AND actor=?"
		args = append(args, actor)
	}
	var record TaskReceipt
	var result, flash sql.NullString
	var progress string
	err := conn.QueryRowContext(ctx, statement, args...).Scan(&record.ID, &record.Kind, &record.Actor,
		&record.ClientID, &record.State, &progress, &result, &record.Error, &record.Created,
		&record.Updated, &record.CancelRequested, &record.RequestID, &flash)
	targetID := id
	if errors.Is(err, sql.ErrNoRows) {
		err = conn.QueryRowContext(ctx, `SELECT c.id,c.kind,t.actor,t.client_id,c.progress,c.result,c.created,c.updated,c.request_id,
			json_set(c.document,'$.command_session_id',c.session_id,'$.command_index',c.seq,'$.attempt_id',c.request_id,
				'$.board_lease_id',json_extract(t.result,'$.reservation_id'),'$.board_lease_generation',json_extract(t.result,'$.lease_generation')),
			c.session_id,c.seq
			FROM command_steps c JOIN tasks t ON t.id=c.session_id
			WHERE c.id=? AND c.result IS NOT NULL AND t.kind='command-session' AND (?='web' OR t.actor=?)`,
			id, actor, actor).Scan(&record.ID, &record.Kind, &record.Actor, &record.ClientID, &progress, &result, &record.Created,
			&record.Updated, &record.RequestID, &flash, &record.CommandSessionID, &record.CommandIndex)
		record.State = "completed"
		targetID = record.CommandSessionID
	}
	if err != nil {
		return record, err
	}
	if record.CancelRequested {
		// Old receipts carry only the flag. Do not infer a timestamp from
		// the latest progress update.
		err = conn.QueryRowContext(ctx, "SELECT requested_at FROM task_cancellations WHERE task_id=?", record.ID).Scan(&record.CancelRequestedAt)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return record, err
		}
	}
	record.Progress = json.RawMessage(progress)
	if flash.Valid && !transferTaskKind(record.Kind) {
		record.Flash = json.RawMessage(flash.String)
		if record.Kind == serialBoardTask || remoteBoardCommand(record.Kind) {
			var binding boardTaskBinding
			if json.Unmarshal(record.Flash, &binding) == nil {
				record.LeaseChannel = binding.LeaseChannel
				if binding.LeaseChannel != "" {
					record.LeaseGeneration, record.SessionName = binding.LeaseRevision, binding.SessionName
				}
				record.CommandSessionID, record.CommandIndex = binding.CommandSessionID, binding.CommandIndex
			}
		}
	}
	if err := attachOutcome(&record, result); err != nil {
		return record, err
	}
	if err := readTargets(ctx, conn, &record, targetID); err != nil {
		return record, err
	}
	if record.Kind == commandSessionKind {
		if err := sessionSummary(ctx, conn, &record); err != nil {
			return record, err
		}
	}
	record.setTiming(desktopJournalTime())
	return record, nil
}

// HTTP and MCP expose the same receipt. Cancellation is cooperative:
// the final state and any irreversible board effects are independent.
func (r *TaskReceipt) setTiming(now float64) {
	end := r.Updated
	if r.State == "queued" || r.State == "running" {
		end = now
		if r.CancelRequested {
			r.CancelHint = "Cancellation is pending. Wait for this task to finish. If progress stays stuck, ask a maintainer to inspect the worker before recovery. Do not repeat writes."
			if r.CancelRequestedAt != nil {
				wait := int64(max(0, now-*r.CancelRequestedAt))
				r.CancelWaitSeconds = &wait
			}
		}
	}
	r.CancelEffective = r.State == "cancelled"
	r.ElapsedSeconds = int64(max(0, end-r.Created))
}

func attachOutcome(record *TaskReceipt, result sql.NullString) error {
	record.Outcome = json.RawMessage(`"unknown"`)
	if result.Valid {
		record.Result = json.RawMessage(result.String)
	}
	if !bytes.HasPrefix(bytes.TrimSpace(record.Result), []byte("{")) {
		if record.State == "queued" {
			record.Outcome = json.RawMessage(`"not-issued"`)
		}
		return nil
	}
	var values map[string]json.RawMessage
	if err := json.Unmarshal(record.Result, &values); err != nil {
		return err
	}
	if saved, exists := values["_task_outcome"]; exists {
		record.Outcome = saved
		delete(values, "_task_outcome")
	}
	if record.Kind == serialBoardTask || remoteBoardCommand(record.Kind) {
		key := boardReceiptKey(record.Kind)
		if raw := values[key]; len(raw) != 0 {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(raw, &fields); err != nil {
				return err
			}
			if hideWirelessEvidence(fields) {
				filtered, err := json.Marshal(fields)
				if err != nil {
					return err
				}
				values[key] = filtered
			}
		}
	}
	record.Result = nil
	if len(values) != 0 {
		encoded, err := json.Marshal(values)
		if err != nil {
			return err
		}
		record.Result = encoded
	}
	return nil
}

// Project older command receipts without changing their journal entries.
// Output can be a shell echo, including in an archived stream.
func hideWirelessEvidence(fields map[string]json.RawMessage) bool {
	hidden := false
	for _, key := range []string{"command", "script_preview", "stdout", "stderr"} {
		var value string
		if raw := fields[key]; len(raw) != 0 && (json.Unmarshal(raw, &value) != nil ||
			value == stationshell.HiddenWirelessCommand || stationshell.WirelessCredentials(value)) {
			fields[key], _ = json.Marshal(stationshell.HiddenWirelessCommand)
			if key == "command" {
				fields["command_redacted"] = json.RawMessage("true")
			}
			hidden = true
		}
	}
	if hidden {
		fields["output_redacted"] = json.RawMessage("true")
		if _, exists := fields["script_preview"]; exists {
			fields["script_preview"], _ = json.Marshal(stationshell.HiddenWirelessCommand)
		}
		for _, stream := range []string{"stdout", "stderr"} {
			if _, exists := fields[stream]; exists {
				fields[stream] = json.RawMessage("\"\"")
			}
			delete(fields, stream+"_artifact_id")
		}
	}
	return hidden
}

func readTargets(ctx context.Context, conn *sql.Conn, record *TaskReceipt, targetID string) error {
	rows, err := conn.QueryContext(ctx,
		"SELECT t.serial,t.connection_id,c.serial FROM task_targets t "+
			"LEFT JOIN connection_identities c ON c.connection_id=t.connection_id "+
			"WHERE task_id=? ORDER BY t.serial,t.connection_id", targetID)
	if err != nil {
		return err
	}
	record.Targets = make([]taskTarget, 0)
	for rows.Next() {
		var target taskTarget
		if err := rows.Scan(&target.Serial, &target.ConnectionID, &target.ResolvedSerial); err != nil {
			_ = rows.Close()
			return err
		}
		record.Targets = append(record.Targets, target)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	record.BoardTargets, err = readStrings(ctx, conn,
		"SELECT serial FROM task_board_targets WHERE task_id=? ORDER BY serial", targetID)
	if err != nil {
		return err
	}
	flash, err := conn.QueryContext(ctx,
		"SELECT target_id,generation FROM task_flash_targets WHERE task_id=? ORDER BY target_id", targetID)
	if err != nil {
		return err
	}
	defer flash.Close()
	for flash.Next() {
		var target flashTarget
		if err := flash.Scan(&target.TargetID, &target.Generation); err != nil {
			return err
		}
		record.FlashTargets = append(record.FlashTargets, target)
	}
	return flash.Err()
}
