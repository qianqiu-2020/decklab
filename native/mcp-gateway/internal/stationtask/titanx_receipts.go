package stationtask

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"

	"decklab/mcp-gateway/internal/stationshell"
	"decklab/mcp-gateway/internal/teamrounds"
)

const commandTarget = `(EXISTS (SELECT 1 FROM task_board_targets b WHERE b.task_id=t.owner_id AND b.serial=?) OR
	EXISTS (SELECT 1 FROM task_targets d WHERE d.task_id=t.owner_id AND d.serial=?))`

const titanxTaskTarget = `(EXISTS (SELECT 1 FROM task_board_targets b WHERE b.task_id=t.id AND b.serial=?) OR
	EXISTS (SELECT 1 FROM task_targets d WHERE d.task_id=t.id AND d.serial=?))`

var titanxScriptPath = regexp.MustCompile(`^/tmp/shell-cases/[A-Za-z0-9_.-]+\.sh$`)

// PCRound is an internal receipt for a published host script started on
// TitanX. A different execution UUID or a new board lease is not a new round.
type PCRound struct {
	Origin   string `json:"origin"`
	PlanID   int64  `json:"plan_id"`
	JobID    string `json:"job_id"`
	CaseRef  string `json:"case_ref"`
	CaseCode string `json:"case_code"`
	Round    int    `json:"round"`
	Digest   string `json:"digest"`
}

func (r *PCRound) valid() bool {
	return r != nil && desktopDigest.MatchString(r.Origin) && desktopDigest.MatchString(r.Digest) &&
		r.PlanID > 0 && serialCaseIdentifier.MatchString(r.JobID) && serialCaseIdentifier.MatchString(r.CaseRef) &&
		serialCaseIdentifier.MatchString(r.CaseCode) && r.Round >= 1 && r.Round <= teamrounds.ScriptLimit
}

// Store the single-use receipt in the same transaction as the lease check.
// Keep DeckLab-created plans on their exact, owner-approved path even after
// cancellation, a worker restart, or a change to the published script.
func claimPCRound(ctx context.Context, tx *sql.Tx, req boardLeaseRequest, now float64) error {
	if err := boardValidateTarget(ctx, tx, req.Serial, req.ConnectionID); err != nil {
		return err
	}
	r := req.PCRound
	key := fmt.Sprintf("%s/%s/%s/%d ", r.Origin, r.JobID, r.CaseRef, r.Round)
	var used bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tasks WHERE kind='team-plan'
		AND json_extract(result,'$.platform_task_id')=? AND json_extract(result,'$.platform_origin')=?)
		OR EXISTS(SELECT 1 FROM events WHERE action='titanx-pc-round' AND instr(detail,?)=1)`,
		r.PlanID, r.Origin, key).Scan(&used)
	if err != nil {
		return err
	}
	if used {
		return &QueueFailure{409, "请核对 DeckLab 原计划或已领取的上位机轮次"}
	}
	return boardLeaseEvent(ctx, tx, req, now, "titanx-pc-round", key+r.CaseCode+" "+r.Digest)
}

type titanxReservation struct {
	Lease string  `json:"lease"`
	Actor string  `json:"actor"`
	Start float64 `json:"start"`
	End   float64 `json:"end"`
}

func (scope *titanxReservation) valid() bool {
	return scope != nil && validRegistrySerial(scope.Actor) && len(scope.Actor) <= 80 &&
		scope.Start >= 0 && scope.End >= scope.Start
}

type titanxEvidenceRequest struct {
	Action      string             `json:"action"`
	Serial      string             `json:"serial"`
	Origin      string             `json:"origin,omitempty"`
	PlanID      int64              `json:"plan_id,omitempty"`
	CaseRef     string             `json:"case_ref,omitempty"`
	JobID       string             `json:"job_id"`
	CaseCode    string             `json:"case_code"`
	Round       int                `json:"round"`
	Kind        string             `json:"kind"`
	Reservation *titanxReservation `json:"reservation"`
	ScriptPath  string             `json:"script_path"`
	// Only the collector sets this interval from an original multi-case
	// child. Filter before LIMIT so job-level probes cannot hide a case.
	BatchWindow *[2]float64 `json:"batch_window,omitempty"`
}

type titanxCommandReceipt struct {
	ID        string  `json:"id"`
	State     string  `json:"state"`
	Created   float64 `json:"created"`
	ExitCode  *int    `json:"exit_code"`
	CommandID *string `json:"command_id"`
	CaseCode  *string `json:"case_code"`
	Round     *int    `json:"round"`
}

type titanxEvidenceReply struct {
	Receipts *[]titanxCommandReceipt `json:"receipts,omitempty"`
	Script   map[string]any          `json:"script,omitempty"`
	Target   string                  `json:"target,omitempty"`
}

func readTitanxEvidence(ctx context.Context, db *sql.Conn, req titanxEvidenceRequest) (titanxEvidenceReply, error) {
	invalid := &QueueFailure{400, "invalid TitanX evidence query"}
	if !validRegistrySerial(req.Serial) || req.BatchWindow != nil &&
		(req.Action != "receipts" || req.Reservation != nil || req.CaseCode == "" ||
			req.BatchWindow[0] <= 0 || req.BatchWindow[1] < req.BatchWindow[0]) {
		return titanxEvidenceReply{}, invalid
	}
	switch req.Action {
	case "target":
		if !desktopDigest.MatchString(req.Origin) || req.PlanID <= 0 || !serialCaseIdentifier.MatchString(req.CaseRef) ||
			!serialCaseIdentifier.MatchString(req.JobID) || !serialCaseIdentifier.MatchString(req.CaseCode) ||
			req.Round < 1 || req.Round > 1000000 || req.Kind != "" || req.Reservation != nil || req.ScriptPath != "" {
			return titanxEvidenceReply{}, invalid
		}
		return readTitanxTarget(ctx, db, req)
	case "receipts":
		if !serialCaseIdentifier.MatchString(req.JobID) || req.CaseCode != "" && !serialCaseIdentifier.MatchString(req.CaseCode) ||
			req.Round < 1 || req.Round > 1000000 || req.ScriptPath != "" ||
			req.Reservation != nil && (!req.Reservation.valid() || !boardLeaseID.MatchString(req.Reservation.Lease)) {
			return titanxEvidenceReply{}, invalid
		}
		return readTitanxCommandReceipts(ctx, db, req)
	case "script":
		if req.Kind != "" || req.Round != 0 || req.CaseCode != "" || req.JobID != "" ||
			len(req.ScriptPath) > 1024 || !titanxScriptPath.MatchString(req.ScriptPath) ||
			!req.Reservation.valid() || req.Reservation.Lease != "" {
			return titanxEvidenceReply{}, invalid
		}
		return readTitanxScript(ctx, db, req)
	default:
		return titanxEvidenceReply{}, invalid
	}
}

// A command channel alone cannot tell us where the script ran. Use the
// immutable plan target or, for an external host script, the claim made by
// this station for this exact job, case and round. Never read today's script.
func readTitanxTarget(ctx context.Context, db *sql.Conn, q titanxEvidenceRequest) (titanxEvidenceReply, error) {
	var target string
	err := db.QueryRowContext(ctx, `SELECT CASE WHEN json_extract(t.result,'$.execution_mode')='ai_visual'
		THEN 'desktop' ELSE COALESCE(json_extract(t.result,'$.target'),'') END
		FROM tasks t WHERE t.kind='team-plan' AND `+titanxTaskTarget+`
		AND json_extract(t.result,'$.personal')=1 AND json_extract(t.result,'$.platform_origin')=?
		AND json_extract(t.result,'$.platform_task_id')=? AND json_extract(t.result,'$.case_code')=? LIMIT 1`,
		q.Serial, q.Serial, q.Origin, q.PlanID, q.CaseCode).Scan(&target)
	if errors.Is(err, sql.ErrNoRows) {
		err = db.QueryRowContext(ctx, `SELECT json_extract(m.value,'$.target')
			FROM tasks t, json_each(t.result,'$.cases') m WHERE t.kind='team-plan' AND `+titanxTaskTarget+`
			AND json_extract(t.result,'$.personal')=1 AND json_extract(t.result,'$.platform_origin')=?
			AND json_extract(t.result,'$.platform_task_id')=? AND json_extract(m.value,'$.case_code')=?
			AND json_extract(m.value,'$.job_id')=? AND CAST(json_extract(m.value,'$.task_case_id') AS TEXT)=?
			AND json_extract(m.value,'$.total_rounds')>=? LIMIT 1`,
			q.Serial, q.Serial, q.Origin, q.PlanID, q.CaseCode, q.JobID, q.CaseRef, q.Round).Scan(&target)
	}
	if errors.Is(err, sql.ErrNoRows) {
		key := fmt.Sprintf("%s/%s/%s/%d %s ", q.Origin, q.JobID, q.CaseRef, q.Round, q.CaseCode)
		var claimed bool
		err = db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM events WHERE serial=?
			AND action='titanx-pc-round' AND instr(detail,?)=1)`, q.Serial, key).Scan(&claimed)
		if claimed {
			target = "pc"
		}
	}
	if target != "pc" && target != "board" && target != "desktop" {
		target = ""
	}
	return titanxEvidenceReply{Target: target}, err
}

func readTitanxCommandReceipts(ctx context.Context, db *sql.Conn, req titanxEvidenceRequest) (titanxEvidenceReply, error) {
	var root string
	switch req.Kind {
	case "adb-command":
		root = "$.adb_receipt"
	case "ssh-command":
		root = "$.ssh_receipt"
	case "serial-command":
		root = "$.serial_receipt"
	default:
		return titanxEvidenceReply{}, &QueueFailure{400, "invalid TitanX evidence query"}
	}
	// The receipt key comes only from the fixed kinds above. Scope values and
	// job/case identifiers are bound data, including when reading older rows.
	field := func(name string) string { return "json_extract(t.result,'" + root + "." + name + "')" }
	job, code, round := field("titanx.job_id"), field("titanx.case_code"), field("titanx.round")
	args := []any{req.Kind, req.Serial, req.Serial}
	matches := job + "=?"
	if scope := req.Reservation; scope != nil {
		matches = job + " IS NULL AND " + field("reservation_id") + "=? AND (" +
			field("stdin_sha256") + " IS NULL OR " + field("stdin_role") + "='command') AND t.actor=? AND t.created BETWEEN ? AND ?"
		args = append(args, scope.Lease, scope.Actor, scope.Start, scope.End)
	} else {
		args = append(args, req.JobID)
	}
	where := " AND (" + code + " IS NULL OR upper(" + code + ")=upper(?)) AND (" + round + " IS NULL OR " + round + "=?)"
	args = append(args, req.CaseCode, req.Round)
	if w := req.BatchWindow; w != nil {
		where = " AND " + code + "=? AND " + round + "=? AND t.created BETWEEN ? AND ?"
		args = append(args, w[0], w[1])
	}
	rows, err := db.QueryContext(ctx, `SELECT t.id,t.state,t.created,`+field("exit_code")+","+field("titanx.command_id")+
		","+code+","+round+` FROM `+commandHistory+` t WHERE t.kind=? AND `+commandTarget+` AND `+matches+
		where+" ORDER BY t.created DESC,t.id DESC LIMIT 20", args...)
	if err != nil {
		return titanxEvidenceReply{}, err
	}
	defer rows.Close()
	found := make([]titanxCommandReceipt, 0)
	for rows.Next() {
		var receipt titanxCommandReceipt
		if err := rows.Scan(&receipt.ID, &receipt.State, &receipt.Created, &receipt.ExitCode,
			&receipt.CommandID, &receipt.CaseCode, &receipt.Round); err != nil {
			return titanxEvidenceReply{}, err
		}
		found = append(found, receipt)
	}
	return titanxEvidenceReply{Receipts: &found}, rows.Err()
}

func readTitanxScript(ctx context.Context, db *sql.Conn, req titanxEvidenceRequest) (titanxEvidenceReply, error) {
	scope := req.Reservation
	rows, err := db.QueryContext(ctx, `WITH uploads AS (
		SELECT t.id,t.kind,t.created,t.state,json_extract(t.result,'$._task_outcome') AS outcome,
			coalesce(json_extract(t.result,'$.adb_receipt'), json_extract(t.result,'$.ssh_receipt'),
						json_extract(t.result,'$.serial_receipt')) AS receipt
		FROM `+commandHistory+` t WHERE t.actor=? AND t.created BETWEEN ? AND ?
		AND `+commandTarget+`)
		SELECT id,kind,created,state,outcome,receipt FROM uploads WHERE instr(json_extract(receipt,'$.command'), ?)=1
		AND json_extract(receipt,'$.stdin_sha256') IS NOT NULL ORDER BY created DESC,id DESC LIMIT 2`,
		scope.Actor, scope.Start, scope.End, req.Serial, req.Serial, "file='"+req.ScriptPath+"'\n")
	if err != nil {
		return titanxEvidenceReply{}, err
	}
	defer rows.Close()
	empty := titanxEvidenceReply{Script: map[string]any{}}
	if !rows.Next() {
		return empty, rows.Err()
	}
	var id, kind, state, receipt string
	var outcome *string
	var created float64
	if err := rows.Scan(&id, &kind, &created, &state, &outcome, &receipt); err != nil {
		return titanxEvidenceReply{}, err
	}
	if rows.Next() {
		return empty, nil
	}
	if err := rows.Err(); err != nil {
		return titanxEvidenceReply{}, err
	}
	if err := rows.Close(); err != nil {
		return titanxEvidenceReply{}, err
	}

	var values map[string]json.RawMessage
	if err := json.Unmarshal([]byte(receipt), &values); err != nil {
		return titanxEvidenceReply{}, err
	}
	hideWirelessEvidence(values)
	upload := map[string]any{"id": id, "kind": kind, "created": created, "state": state, "outcome": outcome, "path": req.ScriptPath}
	for _, name := range []string{"command", "identity_channel", "exit_code", "stdout", "stderr",
		"stdout_truncated_bytes", "stderr_truncated_bytes"} {
		upload[name] = values[name]
	}
	for _, name := range []string{"command_redacted", "output_redacted"} {
		if value, exists := values[name]; exists {
			upload[name] = value
		}
	}
	script := map[string]any{"upload": upload}
	for _, name := range []string{"stdin_sha256", "stdin_size", "script_preview"} {
		if value, ok := values[name]; ok {
			script[name] = value
		}
	}
	var size int64
	var digest string
	// LocalRegistry returns this map directly, before JSON serialization.
	// Expose a typed digest so the collector can bind the upload to a member.
	if json.Unmarshal(values["stdin_sha256"], &digest) == nil && digest != "" {
		script["stdin_sha256"] = digest
	}
	if _, hasPreview := script["script_preview"]; !hasPreview &&
		json.Unmarshal(values["stdin_size"], &size) == nil && size > 0 && size <= 65536 &&
		desktopDigest.MatchString(digest) {
		var preview string
		err := db.QueryRowContext(ctx, `SELECT json_extract(t.result,'$.adb_receipt.script_preview')
			FROM task_board_targets b JOIN `+commandHistory+` t ON t.owner_id=b.task_id
			WHERE b.serial=? AND t.kind='adb-command' AND t.actor=?
			AND json_extract(t.result,'$.adb_receipt.stdin_sha256')=?
			AND json_extract(t.result,'$.adb_receipt.script_preview') IS NOT NULL LIMIT 1`,
			req.Serial, scope.Actor, digest).Scan(&preview)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return titanxEvidenceReply{}, err
		}
		hash := sha256.Sum256([]byte(preview))
		if err == nil && hex.EncodeToString(hash[:]) == digest {
			script["script_preview"], script["matched_digest"] = stationshell.WirelessPreview(preview), true
		}
	}
	return titanxEvidenceReply{Script: script}, nil
}
