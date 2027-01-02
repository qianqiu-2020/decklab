package stationtask

import (
	"bytes"
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"unicode"

	"decklab/mcp-gateway/internal/strictjson"
	"decklab/mcp-gateway/internal/teamrounds"
)

const maxTeamResultBytes = 64 << 10

var invalidTeamRun = &QueueFailure{400, "invalid TitanX team run request"}
var staleTeamRun = &QueueFailure{409, "TitanX team run or platform plan changed"}
var busyTeamRun = &QueueFailure{423, "board operation or recovery hold is active"}

type teamRunRequest struct {
	Batch          teamrounds.Batch    `json:"batch,omitempty"`
	Archive        *teamrounds.Archive `json:"round_archive,omitempty"`
	Action         string              `json:"action"`
	Actor          string              `json:"actor"`
	TaskID         string              `json:"task_id"`
	RequestID      string              `json:"request_id"`
	InputDigest    string              `json:"input_digest"`
	Serial         string              `json:"serial"`
	ConnectionID   string              `json:"connection_id"`
	ClientID       string              `json:"client_id"`
	CaseID         int64               `json:"case_id"`
	Rounds         int                 `json:"rounds"`
	PlatformDevice string              `json:"platform_device"`
	PlatformOrigin string              `json:"platform_origin"`
	Delegated      *bool               `json:"delegated"`
	Active         int                 `json:"active"`
	Limit          int                 `json:"limit"`
	Closing        bool                `json:"closing"`
	Result         json.RawMessage     `json:"result"`
	Progress       json.RawMessage     `json:"progress"`
	PlatformID     int64               `json:"platform_id"`
	PlatformStatus *int                `json:"platform_status"`
	Error          string              `json:"error"`
	Completed      *bool               `json:"completed"`
	Cancelled      bool                `json:"cancelled"`
	AttemptID      string              `json:"attempt_id"`
	Reason         string              `json:"reason"`
	WorkerActive   *bool               `json:"worker_active"`
}

type teamRunReply struct {
	TaskID   *string `json:"task_id"`
	Replayed bool    `json:"replayed,omitempty"`
}

type teamRunDetails struct {
	Archive          *teamrounds.Archive `json:"round_archive,omitempty"`
	AttemptID        string              `json:"attempt_id"`
	NativeTeam       teamRunPlan         `json:"native_team"`
	RecoveryRequired bool                `json:"recovery_required,omitempty"`
}

type teamRunPlan struct {
	Batch          teamrounds.Batch `json:"batch,omitempty"`
	Serial         string           `json:"serial"`
	ConnectionID   string           `json:"connection_id"`
	PlatformDevice string           `json:"platform_device"`
	PlatformOrigin string           `json:"platform_origin"`
	CaseID         int64            `json:"case_id"`
	Rounds         int              `json:"rounds"`
	Delegated      bool             `json:"delegated"`
	Phase          string           `json:"phase"`
	PlatformID     int64            `json:"platform_id,omitempty"`
	PlatformStatus *int             `json:"platform_status,omitempty"`
	CancelSent     bool             `json:"cancel_sent,omitempty"`
}

type teamRunRow struct {
	Details   teamRunDetails
	Actor     string
	State     string
	Kind      string
	Cancelled bool
	Result    map[string]json.RawMessage
}

func teamRunKind(kind string) bool {
	return kind == "team-plan" || kind == shellBoardTask
}

func (d teamRunPlan) kind() string {
	if d.Delegated {
		return "team-plan"
	}
	return shellBoardTask
}

func (d teamRunPlan) resources() []string {
	if d.Delegated {
		return []string{"team-plan:" + d.Serial}
	}
	return []string{"board:" + d.Serial, "team-plan:" + d.Serial}
}

func (d teamRunPlan) valid() bool {
	if !validRegistrySerial(d.Serial) || !teamText(d.ConnectionID, 80) || !teamText(d.PlatformDevice, 512) ||
		!desktopDigest.MatchString(d.PlatformOrigin) || d.Batch == nil && d.CaseID <= 0 || d.Rounds < 1 || d.Rounds > teamrounds.ScriptLimit || d.Rounds > teamrounds.StandardLimit && !d.Delegated {
		return false
	}
	if d.Batch != nil && (d.CaseID != 0 || !d.Delegated || !d.Batch.Valid(d.Rounds, d.Phase == "issued" || d.Phase == "terminal", false)) {
		return false
	}
	switch d.Phase {
	case "pending", "creating":
		return d.PlatformID == 0 && d.PlatformStatus == nil && !d.CancelSent
	case "created":
		return d.PlatformID > 0 && d.PlatformStatus == nil && !d.CancelSent
	case "issued":
		return d.PlatformID > 0 && d.PlatformStatus == nil
	case "terminal":
		return d.PlatformID > 0 && teamTerminalStatus(d.PlatformStatus)
	}
	return false
}

func decodeTeamDetails(raw, kind, serial string) (teamRunDetails, bool) {
	var binding teamRunDetails
	if !teamRunKind(kind) || json.Unmarshal([]byte(raw), &binding) != nil ||
		!requestIDPattern.MatchString(binding.AttemptID) || !binding.NativeTeam.valid() ||
		binding.NativeTeam.kind() != kind || binding.NativeTeam.Serial != serial {
		return binding, false
	}
	return binding, true
}

func teamTerminalStatus(value *int) bool {
	return value != nil && (*value == -3 || *value == -2 || *value == 2)
}

func teamText(value string, limit int) bool {
	return len(value) <= limit && strings.TrimSpace(value) != "" && !strings.ContainsFunc(value, unicode.IsControl)
}

func validateTeamRun(req teamRunRequest) error {
	if req.Actor != "web" && !boardGrantActor.MatchString(req.Actor) || req.Action == "recover" && req.Actor != "web" {
		return &QueueFailure{403, "TitanX team run requires the operator or a registered agent"}
	}
	if req.Batch != nil && req.Action != "accept" || req.Archive != nil && (req.Action != "finish" || req.Result != nil) {
		return invalidTeamRun
	}
	if len(req.Result) > maxTeamResultBytes || len(req.Progress) > 8192 ||
		req.Error != "" && !teamText(req.Error, 2048) || req.ClientID != "" && !teamText(req.ClientID, 80) {
		return invalidTeamRun
	}
	if req.Action == "accept" || req.Action == "match" {
		if !requestIDPattern.MatchString(req.RequestID) || !desktopDigest.MatchString(req.InputDigest) {
			return invalidTeamRun
		}
		if req.Action == "match" {
			return nil
		}
	} else if req.RequestID != "" || req.InputDigest != "" {
		return invalidTeamRun
	}
	if !taskReceiptID.MatchString(req.TaskID) {
		return invalidTeamRun
	}
	switch req.Action {
	case "accept":
		if req.Delegated == nil || req.Active < 0 || req.Limit < 1 || req.Limit > 1024 || !req.plan().valid() {
			return invalidTeamRun
		}
	case "claim", "finish":
	case "creating":
		if len(req.Result) == 0 {
			return invalidTeamRun
		}
	case "created", "issue", "cancel-sent":
		if req.PlatformID <= 0 {
			return invalidTeamRun
		}
	case "progress":
		var p struct {
			Done   *int   `json:"done"`
			Total  *int   `json:"total"`
			Phase  string `json:"phase"`
			Stages []struct {
				Phase    string `json:"phase"`
				At       int64  `json:"at_ms"`
				Endpoint string `json:"endpoint"`
			} `json:"stages"`
		}
		if !canonicalRegistryFields(req.Progress, "") || json.Unmarshal(req.Progress, &p) != nil ||
			p.Done == nil || p.Total == nil || *p.Done < 0 || *p.Done > *p.Total || *p.Total > teamrounds.ScriptLimit ||
			!teamText(p.Phase, 80) || len(p.Stages) > 16 {
			return invalidTeamRun
		}
		for _, stage := range p.Stages {
			if !teamText(stage.Phase, 80) || stage.At <= 0 || stage.Endpoint != "" && !teamText(stage.Endpoint, 80) {
				return invalidTeamRun
			}
		}
	case "terminal":
		if req.PlatformID <= 0 || !teamTerminalStatus(req.PlatformStatus) {
			return invalidTeamRun
		}
	case "recover":
		if req.WorkerActive == nil || *req.WorkerActive || req.PlatformID <= 0 || !teamTerminalStatus(req.PlatformStatus) ||
			!requestIDPattern.MatchString(req.AttemptID) || !teamText(req.Reason, 2048) ||
			!desktopDigest.MatchString(req.PlatformOrigin) {
			return invalidTeamRun
		}
	default:
		return invalidTeamRun
	}
	return nil
}

func (req teamRunRequest) plan() teamRunPlan {
	return teamRunPlan{Batch: req.Batch, Serial: req.Serial, ConnectionID: req.ConnectionID, PlatformOrigin: req.PlatformOrigin,
		PlatformDevice: req.PlatformDevice, CaseID: req.CaseID, Rounds: req.Rounds, Delegated: *req.Delegated, Phase: "pending"}
}

func findTeamRun(ctx context.Context, tx *sql.Tx, req teamRunRequest) (teamRunReply, error) {
	var id, digest, kind string
	var saved, details sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT t.id,r.input_digest,t.kind,t.result,d.document
		FROM flash_requests r JOIN tasks t ON t.id=r.task_id AND t.actor=r.actor
		LEFT JOIN flash_details d ON d.task_id=t.id WHERE r.actor=? AND r.request_id=?`,
		req.Actor, req.RequestID).Scan(&id, &digest, &kind, &saved, &details)
	if errors.Is(err, sql.ErrNoRows) {
		return teamRunReply{}, nil
	}
	if err != nil {
		return teamRunReply{}, err
	}
	if !teamRunKind(kind) || subtle.ConstantTimeCompare([]byte(req.InputDigest), []byte(digest)) != 1 {
		return teamRunReply{}, boardRequestConflict()
	}
	if kind != "team-plan" {
		var binding struct {
			NativeTeam json.RawMessage `json:"native_team"`
			CaseRun    json.RawMessage `json:"case_run"`
			AttemptID  string          `json:"attempt_id"`
		}
		result, err := readJournalResult(saved)
		if err != nil {
			return teamRunReply{}, err
		}
		// Old TitanX tasks saved their source only after their worker started.
		// Bind the older queued format by its original HMAC and attempt.
		if json.Unmarshal([]byte(details.String), &binding) != nil || binding.AttemptID != req.RequestID ||
			len(binding.CaseRun) != 0 && string(binding.CaseRun) != "null" {
			return teamRunReply{}, boardRequestConflict()
		}
		legacy := len(binding.NativeTeam) == 0
		if legacy && len(result["source"]) != 0 && string(result["source"]) != `"titanx"` {
			return teamRunReply{}, boardRequestConflict()
		}
	}
	return teamRunReply{TaskID: &id, Replayed: true}, nil
}

func checkTeamAttachment(ctx context.Context, tx journalReader, p teamRunPlan) error {
	if err := boardValidateTarget(ctx, tx, p.Serial, p.ConnectionID); err != nil {
		return err
	}
	var latest string
	err := tx.QueryRowContext(ctx, `SELECT connection_id FROM connection_identities
		WHERE serial=? ORDER BY identified DESC,rowid DESC LIMIT 1`, p.Serial).Scan(&latest)
	if errors.Is(err, sql.ErrNoRows) || err == nil && latest != p.ConnectionID {
		return &QueueFailure{409, "board connection identity changed"}
	}
	return err
}

func requireTeamBoardIdle(ctx context.Context, tx *sql.Tx, serial, originalTask string) error {
	var busy bool
	err := tx.QueryRowContext(ctx, `SELECT
		EXISTS(SELECT 1 FROM `+executionOwners+` WHERE serial=? AND state<>'released')
		OR EXISTS(SELECT 1 FROM flash_resource_holds h WHERE h.task_id<>? AND (h.resource=? OR EXISTS (
			SELECT 1 FROM task_flash_targets t JOIN flash_targets f ON f.id=t.target_id
			WHERE t.task_id=h.task_id AND (f.serial=? OR f.serial IS NULL OR f.serial=''))))
		OR EXISTS(SELECT 1 FROM tasks t WHERE t.id<>? AND t.state IN ('queued','running') AND t.kind NOT IN ('team-plan','case-plan','command-session')
			AND (EXISTS (SELECT 1 FROM task_targets x LEFT JOIN connection_identities c ON x.connection_id=c.connection_id
				WHERE x.task_id=t.id AND `+boardTaskTarget+` AND (x.serial=? OR c.serial=?))
				OR EXISTS (SELECT 1 FROM task_board_targets x WHERE x.task_id=t.id AND x.serial=?)
				OR EXISTS (SELECT 1 FROM task_flash_targets x JOIN flash_targets f ON f.id=x.target_id
					WHERE x.task_id=t.id AND (f.serial=? OR f.serial IS NULL OR f.serial=''))))`,
		serial, originalTask, "board:"+serial, serial, originalTask, serial, serial, serial, serial).Scan(&busy)
	if err == nil && busy {
		return busyTeamRun
	}
	return err
}

func acceptTeamRun(ctx context.Context, tx *sql.Tx, req teamRunRequest) (teamRunReply, error) {
	if reply, err := findTeamRun(ctx, tx, req); err != nil || reply.TaskID != nil {
		return reply, err
	}
	capacity := workerCapacity{Active: req.Active, Limit: req.Limit, Closing: req.Closing}
	if err := capacity.check(); err != nil {
		return teamRunReply{}, err
	}
	p := req.plan()
	if err := checkTeamAttachment(ctx, tx, p); err != nil {
		return teamRunReply{}, err
	}
	if err := requireTeamBoardIdle(ctx, tx, p.Serial, ""); err != nil {
		return teamRunReply{}, err
	}
	var used bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tasks WHERE id=?)
		OR EXISTS(SELECT 1 FROM flash_resource_holds WHERE resource=?)`,
		req.TaskID, "team-plan:"+p.Serial).Scan(&used); err != nil {
		return teamRunReply{}, err
	}
	if used {
		return teamRunReply{}, busyTeamRun
	}
	client := req.ClientID
	if req.Actor != "web" {
		client = ""
	}
	now := desktopJournalTime()
	document, err := json.Marshal(teamRunDetails{AttemptID: req.RequestID, NativeTeam: p})
	if err != nil {
		return teamRunReply{}, err
	}
	for _, write := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO tasks (id,kind,actor,client_id,state,progress,result,error,created,updated,cancel_requested)
			VALUES(?,?,?,?,'queued','{}','{"_task_outcome":"not-issued"}','',?,?,0)`,
			[]any{req.TaskID, p.kind(), req.Actor, client, now, now}},
		{"INSERT INTO task_board_targets(task_id,serial) VALUES(?,?)", []any{req.TaskID, p.Serial}},
		{"INSERT INTO task_targets(task_id,serial,connection_id) VALUES(?,?,?)", []any{req.TaskID, p.Serial, p.ConnectionID}},
		{"INSERT INTO flash_requests(actor,request_id,input_digest,task_id) VALUES(?,?,?,?)",
			[]any{req.Actor, req.RequestID, req.InputDigest, req.TaskID}},
		{"INSERT INTO flash_details(task_id,document,next_event) VALUES(?,?,0)", []any{req.TaskID, string(document)}},
	} {
		if _, err := tx.ExecContext(ctx, write.query, write.args...); err != nil {
			return teamRunReply{}, err
		}
	}
	for _, resource := range p.resources() {
		if _, err := tx.ExecContext(ctx, `INSERT INTO flash_resource_holds(resource,task_id,state,updated)
			VALUES(?,?,'active',?)`, resource, req.TaskID, now); err != nil {
			return teamRunReply{}, err
		}
	}
	return teamRunReply{TaskID: &req.TaskID}, nil
}

func readTeamRun(ctx context.Context, tx *sql.Tx, id string) (teamRunRow, error) {
	var row teamRunRow
	var saved sql.NullString
	var metadata, serial, connection, attempt string
	err := tx.QueryRowContext(ctx, `SELECT t.kind,t.actor,t.state,t.cancel_requested,t.result,d.document,
		x.serial,x.connection_id,r.request_id FROM tasks t JOIN `+boardSingleTarget+`
		JOIN flash_details d ON d.task_id=t.id JOIN flash_requests r ON r.task_id=t.id AND r.actor=t.actor
		AND r.request_id=json_extract(d.document,'$.attempt_id') WHERE t.id=?`,
		id).Scan(&row.Kind, &row.Actor, &row.State, &row.Cancelled, &saved, &metadata,
		&serial, &connection, &attempt)
	if errors.Is(err, sql.ErrNoRows) {
		return row, &QueueFailure{404, "task not found"}
	}
	if err != nil {
		return row, err
	}
	binding, ok := decodeTeamDetails(metadata, row.Kind, serial)
	if !ok || binding.NativeTeam.ConnectionID != connection || binding.AttemptID != attempt {
		return row, staleTeamRun
	}
	row.Details = binding
	row.Result, err = readJournalResult(saved)
	return row, err
}

// Read the unique hold in the claim transaction. A queued, cancelled,
// completed or unresolved plan cannot delegate desktop access to a new lease.
func issuedVisualTarget(ctx context.Context, tx *sql.Tx, serial, connection string) (string, string) {
	var id string
	if err := tx.QueryRowContext(ctx, `SELECT task_id FROM flash_resource_holds WHERE resource=? AND state='active'`,
		"team-plan:"+serial).Scan(&id); err != nil {
		return "", ""
	}
	row, err := readTeamRun(ctx, tx, id)
	p := row.Details.NativeTeam
	var digest string
	if err != nil || row.Kind != "team-plan" || row.State != "running" || row.Cancelled ||
		!p.Delegated || p.Phase != "issued" || p.Serial != serial || p.ConnectionID != connection ||
		string(row.Result["personal"]) != "true" || string(row.Result["execution_mode"]) != `"ai_visual"` ||
		json.Unmarshal(row.Result["visual_sha256"], &digest) != nil || !desktopDigest.MatchString(digest) {
		return "", ""
	}
	return p.PlatformDevice, p.PlatformOrigin
}

func validateTeamHolds(ctx context.Context, tx *sql.Tx, id string, plan teamRunPlan, state string) error {
	holds, err := manualRecoveryHolds(ctx, tx, id)
	if err != nil {
		return err
	}
	resources := plan.resources()
	if len(holds) != len(resources) {
		return staleTeamRun
	}
	for i, hold := range holds {
		if hold.Resource != resources[i] || hold.State != state {
			return staleTeamRun
		}
	}
	return nil
}

// Keep a small, typed proof of what the collector checked. Never put the
// board model string, raw probe output or an arbitrary map in a receipt.
func validTeamEnvironment(raw json.RawMessage) bool {
	decoded, err := strictjson.Decode(raw)
	evidence, ok := decoded.(map[string]any)
	if err != nil || !ok {
		return false
	}
	boot, _ := evidence["boot_id"].(string)
	debian, osOK := evidence["debian"].(bool)
	_, desktopOK := evidence["gnome"].(bool)
	if !osOK || !desktopOK || !rtcBootID.MatchString(boot) {
		return false
	}
	for k, v := range evidence {
		switch k {
		case "boot_id", "debian", "gnome":
		case "chip":
			if !debian || v != "K1" && v != "K3" {
				return false
			}
		case "memtester":
			if !debian || v != true {
				return false
			}
		case "medium":
			if !debian || !(v == "emmc" && evidence["chip"] == "K1" || v == "ufs" && evidence["chip"] == "K3") {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func updateTeamResult(row *teamRunRow, raw json.RawMessage, creating bool) error {
	if raw == nil {
		return nil
	}
	next, err := readJournalResult(sql.NullString{Valid: true, String: string(raw)})
	if err != nil {
		return invalidTeamRun
	}
	p := row.Details.NativeTeam
	if p.Batch != nil {
		return updateBatchResult(row, next, creating)
	}
	var serialCase, platformID int64
	var source, device, plan string
	if json.Unmarshal(next["source"], &source) != nil || source != "titanx" ||
		json.Unmarshal(next["case_id"], &serialCase) != nil || serialCase != p.CaseID ||
		json.Unmarshal(next["platform_device"], &device) != nil || device != p.PlatformDevice ||
		json.Unmarshal(next["platform_plan"], &plan) != nil || !strings.HasPrefix(plan, "DeckLab-") {
		return invalidTeamRun
	}
	if raw, ok := next["platform_origin"]; ok {
		var origin string
		if json.Unmarshal(raw, &origin) != nil || origin != p.PlatformOrigin {
			return staleTeamRun
		}
	}
	// Old plans did not record the script target. Never infer one from
	// the currently published case or from the board command channel.
	if raw, ok := next["target"]; ok || creating && p.Rounds > teamrounds.StandardLimit {
		var target, digest string
		if json.Unmarshal(raw, &target) != nil || target != "board" && target != "pc" ||
			string(next["personal"]) != "true" || next["visual_sha256"] != nil || next["execution_mode"] != nil ||
			json.Unmarshal(next["script_sha256"], &digest) != nil || !desktopDigest.MatchString(digest) {
			return invalidTeamRun
		}
	}
	id, hasID := next["platform_task_id"]
	if p.PlatformID > 0 && (!hasID || json.Unmarshal(id, &platformID) != nil || platformID != p.PlatformID) ||
		p.PlatformID == 0 && hasID {
		return staleTeamRun
	}
	for key, value := range next {
		switch key {
		case "environment":
			if string(next["personal"]) != "true" || !validTeamEnvironment(value) {
				return invalidTeamRun
			}
			fallthrough
		case "source", "case_id", "case_code", "case_name", "script_url", "script_sha256", "target", "execution_mode", "visual_sha256", "personal", "project", "platform_origin", "platform_device", "platform_plan", "platform_task_id", "retry_of":
			if !creating && !sameTeamJSON(row.Result[key], value) {
				return staleTeamRun
			}
		case "recent_rounds", "completed_rounds":
			if p.Phase != "terminal" || p.PlatformStatus == nil || p.Rounds > teamrounds.StandardLimit ||
				*p.PlatformStatus != 2 && row.Result["target"] == nil {
				return staleTeamRun
			}
		default:
			return invalidTeamRun
		}
		row.Result[key] = value
	}
	return nil
}

func sameTeamJSON(a, b json.RawMessage) bool {
	var one, two bytes.Buffer
	return json.Compact(&one, a) == nil && json.Compact(&two, b) == nil && bytes.Equal(one.Bytes(), two.Bytes())
}

func writeTeamDetails(ctx context.Context, tx *sql.Tx, id string, details teamRunDetails) error {
	document, err := json.Marshal(details)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE flash_details SET document=? WHERE task_id=?", string(document), id)
	return err
}

func writeTeamResult(ctx context.Context, tx *sql.Tx, id string, result map[string]json.RawMessage, now float64) error {
	document, err := json.Marshal(result)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE tasks SET result=?,updated=? WHERE id=?", string(document), now, id)
	return err
}

func finishTeamRun(ctx context.Context, tx *sql.Tx, req teamRunRequest, row teamRunRow, state string, now float64) error {
	p := row.Details.NativeTeam
	clean := p.Phase != "issued"
	outcome := "unknown"
	if p.Phase == "terminal" {
		outcome = "observed"
	} else if p.Phase != "creating" && clean {
		outcome = "not-issued"
	}
	row.Details.RecoveryRequired = !clean
	row.Result["_task_outcome"] = json.RawMessage(strconv.Quote(outcome))
	row.Result["cleanup_confirmed"] = json.RawMessage(strconv.FormatBool(clean))
	// The creating transition commits before calling the platform. This
	// negative receipt cannot be inferred from a missing platform ID alone.
	if p.Delegated && p.Phase == "pending" && p.PlatformID == 0 && (state == "failed" || state == "cancelled") {
		row.Result["platform_created"] = json.RawMessage("false")
		row.Result["source"] = json.RawMessage(`"titanx"`)
		row.Result["personal"] = json.RawMessage("true")
		if p.Batch != nil {
			row.Result["cases"], _ = json.Marshal(p.Batch)
			row.Result["project"], _ = json.Marshal(p.Batch[0].Project)
			row.Result["platform_device"], _ = json.Marshal(p.PlatformDevice)
			row.Result["platform_plan"], _ = json.Marshal("DeckLab-" + req.TaskID)
		} else {
			row.Result["case_id"] = json.RawMessage(strconv.FormatInt(p.CaseID, 10))
		}
		row.Result["total_rounds"] = json.RawMessage(strconv.Itoa(p.Rounds))
	}
	if err := writeTeamDetails(ctx, tx, req.TaskID, row.Details); err != nil {
		return err
	}
	if err := writeTeamResult(ctx, tx, req.TaskID, row.Result, now); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE tasks SET state=?,error=? WHERE id=?", state, req.Error, req.TaskID); err != nil {
		return err
	}
	return finishBoardHolds(ctx, tx, req.TaskID, now, clean)
}

func recoverTeamRun(ctx context.Context, tx *sql.Tx, req teamRunRequest, row teamRunRow, now float64) error {
	p := &row.Details.NativeTeam
	if req.PlatformID != p.PlatformID || req.AttemptID != row.Details.AttemptID ||
		subtle.ConstantTimeCompare([]byte(req.PlatformOrigin), []byte(p.PlatformOrigin)) != 1 ||
		!terminalForRecovery(row.State) {
		return staleTeamRun
	}
	reason := strings.TrimSpace(req.Reason)
	if !row.Details.RecoveryRequired {
		var previous struct {
			Reason string `json:"reason"`
		}
		if p.Phase == "terminal" && *p.PlatformStatus == *req.PlatformStatus &&
			json.Unmarshal(row.Result["recovery_confirmation"], &previous) == nil && previous.Reason == reason {
			return nil
		}
		return staleTeamRun
	}
	if p.Phase != "issued" {
		return staleTeamRun
	}
	if err := validateTeamHolds(ctx, tx, req.TaskID, *p, "recovery"); err != nil {
		return err
	}
	p.Phase, p.PlatformStatus = "terminal", req.PlatformStatus
	row.Details.RecoveryRequired = false
	confirmation, err := json.Marshal(map[string]any{"confirmed_stopped": true, "actor": req.Actor, "reason": reason,
		"confirmed_at": now, "platform_task_id": p.PlatformID, "platform_status": *p.PlatformStatus})
	if err != nil {
		return err
	}
	row.Result["recovery_confirmation"] = confirmation
	if err := writeTeamDetails(ctx, tx, req.TaskID, row.Details); err != nil {
		return err
	}
	if err := writeTeamResult(ctx, tx, req.TaskID, row.Result, now); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM flash_resource_holds WHERE task_id=? AND state='recovery'", req.TaskID); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO events(serial,ts,actor,action,detail) VALUES(?,?,?,?,?)",
		p.Serial, now, req.Actor, "team-run-recovery-confirmed", req.TaskID+": "+reason)
	return err
}

func advanceTeamRun(ctx context.Context, tx *sql.Tx, req teamRunRequest, row teamRunRow) (teamRunReply, error) {
	reply := teamRunReply{TaskID: &req.TaskID}
	now := desktopJournalTime()
	p := &row.Details.NativeTeam
	if req.Action == "recover" {
		return reply, recoverTeamRun(ctx, tx, req, row, now)
	}
	if req.Actor != row.Actor {
		return teamRunReply{}, &QueueFailure{403, "only the original actor may advance the TitanX team run"}
	}
	if req.Action == "claim" && (row.State != "queued" || row.Cancelled) {
		return teamRunReply{}, nil
	}
	if req.Action == "finish" && terminalForRecovery(row.State) {
		return teamRunReply{TaskID: &req.TaskID, Replayed: true}, nil
	}
	if row.State != "running" && (row.State != "queued" || req.Action != "claim" && req.Action != "finish") {
		return teamRunReply{}, staleTeamRun
	}
	if err := validateTeamHolds(ctx, tx, req.TaskID, *p, "active"); err != nil {
		return teamRunReply{}, err
	}
	switch req.Action {
	case "claim":
		if p.Phase != "pending" {
			return teamRunReply{}, staleTeamRun
		}
		_, err := tx.ExecContext(ctx, "UPDATE tasks SET state='running',updated=? WHERE id=?", now, req.TaskID)
		return reply, err
	case "creating", "issue":
		if row.Cancelled {
			return teamRunReply{}, &QueueFailure{409, "task cancelled"}
		}
		if req.Action == "creating" && p.Phase != "pending" ||
			req.Action == "issue" && (p.Phase != "created" || p.PlatformID != req.PlatformID) {
			return teamRunReply{}, staleTeamRun
		}
		if err := checkTeamAttachment(ctx, tx, *p); err != nil {
			return teamRunReply{}, err
		}
		if err := requireTeamBoardIdle(ctx, tx, p.Serial, req.TaskID); err != nil {
			return teamRunReply{}, err
		}
		if req.Action == "creating" {
			if err := updateTeamResult(&row, req.Result, true); err != nil {
				return teamRunReply{}, err
			}
			expected, _ := json.Marshal("DeckLab-" + req.TaskID)
			if !bytes.Equal(row.Result["platform_plan"], expected) {
				return teamRunReply{}, invalidTeamRun
			}
			p.Phase = "creating"
			row.Result["_task_outcome"] = json.RawMessage(`"unknown"`)
		} else {
			if p.Batch != nil {
				if req.Result == nil {
					return teamRunReply{}, invalidTeamRun
				}
				if err := updateTeamResult(&row, req.Result, false); err != nil {
					return teamRunReply{}, err
				}
			} else if req.Result != nil {
				return teamRunReply{}, invalidTeamRun
			}
			p.Phase = "issued"
			row.Result["_task_outcome"] = json.RawMessage(`"issued"`)
		}
	case "created":
		if p.Phase != "creating" {
			if p.PlatformID == req.PlatformID && p.PlatformID > 0 {
				return teamRunReply{TaskID: &req.TaskID, Replayed: true}, nil
			}
			return teamRunReply{}, staleTeamRun
		}
		p.Phase, p.PlatformID = "created", req.PlatformID
		row.Result["platform_task_id"] = json.RawMessage(strconv.FormatInt(req.PlatformID, 10))
		row.Result["_task_outcome"] = json.RawMessage(`"not-issued"`)
	case "cancel-sent":
		if p.Phase != "issued" || p.PlatformID != req.PlatformID || p.CancelSent || !row.Cancelled {
			return teamRunReply{}, staleTeamRun
		}
		p.CancelSent = true
	case "terminal":
		if p.PlatformID != req.PlatformID {
			return teamRunReply{}, staleTeamRun
		}
		if p.Phase == "terminal" && *p.PlatformStatus == *req.PlatformStatus {
			return teamRunReply{TaskID: &req.TaskID, Replayed: true}, nil
		}
		if p.Phase != "issued" {
			return teamRunReply{}, staleTeamRun
		}
		p.Phase, p.PlatformStatus = "terminal", req.PlatformStatus
		row.Result["_task_outcome"] = json.RawMessage(`"observed"`)
		if err := updateTeamResult(&row, req.Result, false); err != nil {
			return teamRunReply{}, err
		}
	case "progress":
		_, err := tx.ExecContext(ctx, "UPDATE tasks SET progress=?,updated=? WHERE id=?", string(req.Progress), now, req.TaskID)
		return reply, err
	case "finish":
		if err := updateTeamResult(&row, req.Result, false); err != nil {
			return teamRunReply{}, err
		}
		if req.Archive != nil {
			if err := row.storeArchive(req.Archive); err != nil {
				return teamRunReply{}, err
			}
		}
		state := "failed"
		success := req.Completed != nil && *req.Completed ||
			req.Completed == nil && req.Error == "" && !req.Cancelled && p.Phase == "terminal" && *p.PlatformStatus == 2
		if success {
			if p.Phase != "terminal" || *p.PlatformStatus != 2 || !row.passed() ||
				req.Cancelled || req.Error != "" {
				return teamRunReply{}, staleTeamRun
			}
			state = "completed"
		} else if req.Cancelled || row.Cancelled && p.Phase != "terminal" {
			state = "cancelled"
		}
		return reply, finishTeamRun(ctx, tx, req, row, state, now)
	}
	if err := writeTeamDetails(ctx, tx, req.TaskID, row.Details); err != nil {
		return teamRunReply{}, err
	}
	return reply, writeTeamResult(ctx, tx, req.TaskID, row.Result, now)
}

// Store long plans in the same transaction as the final state. The public
// result stays bounded even when every round has a log and timestamps.
func (row *teamRunRow) storeArchive(a *teamrounds.Archive) error {
	p := row.Details.NativeTeam
	if p.Phase != "terminal" || !p.Delegated || string(row.Result["personal"]) != "true" ||
		row.Result["target"] == nil || !a.Valid(p.Rounds) {
		return invalidTeamRun
	}
	completed, first := 0, 0
	for i, state := range a.States {
		if state == "passed" {
			completed++
		} else if first == 0 {
			first = i + 1
		}
	}
	recent := make([]map[string]any, 0, teamrounds.Recent)
	for n := p.Rounds - teamrounds.Recent + 1; n <= p.Rounds; n++ {
		recent = append(recent, a.Row(n))
	}
	row.Details.Archive = a
	row.Result["total_rounds"], _ = json.Marshal(p.Rounds)
	row.Result["completed_rounds"], _ = json.Marshal(completed)
	row.Result["recent_rounds"], _ = json.Marshal(recent)
	if first > 0 {
		row.Result["first_issue"], _ = json.Marshal(a.Row(first))
	}
	return nil
}

func (row *teamRunRow) passed() bool {
	expected, result := row.Details.NativeTeam.Rounds, row.Result
	if pin := row.Details.NativeTeam.Batch; pin != nil {
		b, err := teamrounds.DecodeBatch(result["cases"])
		return err == nil && b.Matches(pin, true) && b.Complete() && string(result["completed_rounds"]) == strconv.Itoa(expected)
	}
	if expected > teamrounds.StandardLimit {
		// completed_rounds is computed from every validated archive entry.
		return row.Details.Archive != nil && string(result["completed_rounds"]) == strconv.Itoa(expected)
	}
	var completed int
	var rounds []struct {
		Number int    `json:"round"`
		Status string `json:"status"`
	}
	if json.Unmarshal(result["completed_rounds"], &completed) != nil || completed != expected ||
		json.Unmarshal(result["recent_rounds"], &rounds) != nil || len(rounds) != expected {
		return false
	}
	for i, r := range rounds {
		if r.Status != "passed" || i > 0 && rounds[i-1].Number >= r.Number {
			return false
		}
	}
	return true
}

func teamRunJournal(ctx context.Context, db *sql.Conn, req teamRunRequest) (teamRunReply, error) {
	if req.Limit == 0 {
		req.Limit = 4
	}
	if err := validateTeamRun(req); err != nil {
		return teamRunReply{}, err
	}
	return desktopTransaction(ctx, db, func(tx *sql.Tx) (teamRunReply, error) {
		switch req.Action {
		case "match":
			return findTeamRun(ctx, tx, req)
		case "accept":
			return acceptTeamRun(ctx, tx, req)
		default:
			row, err := readTeamRun(ctx, tx, req.TaskID)
			if err != nil {
				return teamRunReply{}, err
			}
			return advanceTeamRun(ctx, tx, req, row)
		}
	})
}

func restartTeamRun(ctx context.Context, tx *sql.Tx, id string, now float64) error {
	row, err := readTeamRun(ctx, tx, id)
	if err != nil {
		return err
	}
	if err := validateTeamHolds(ctx, tx, id, row.Details.NativeTeam, "active"); err != nil {
		return err
	}
	return finishTeamRun(ctx, tx, teamRunRequest{TaskID: id, Error: interruptedReason}, row, "interrupted", now)
}

func teamRunQueueRow(ctx context.Context, db *sql.Conn, id string) (bool, error) {
	var kind, details, serial string
	err := db.QueryRowContext(ctx, `SELECT t.kind,d.document,x.serial FROM tasks t
		JOIN flash_details d ON d.task_id=t.id JOIN `+boardSingleTarget+` WHERE t.id=?`,
		id).Scan(&kind, &details, &serial)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	_, ok := decodeTeamDetails(details, kind, serial)
	return ok, nil
}
