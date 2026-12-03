package stationtask

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"unicode"
)

const uartIdentifyKind = "identify"

func pendingUARTTaskKind(kind string) bool {
	return kind == uartIdentifyKind || kind == sshOpenTask
}

var invalidUARTIdentify = &QueueFailure{400, "invalid pending UART identification"}
var staleUARTIdentify = &QueueFailure{409, "pending UART identification attachment changed"}

type uartIdentifyAttachment struct {
	Path   string `json:"path"`
	Device string `json:"device"`
}

func (attachment uartIdentifyAttachment) valid() bool {
	return attachment.Path != "" && attachment.Device != "" && validIdentityPath(attachment.Path) &&
		validIdentityPath(attachment.Device) && !strings.ContainsFunc(attachment.Path, unicode.IsControl) &&
		!strings.ContainsFunc(attachment.Device, unicode.IsControl)
}

func (attachment uartIdentifyAttachment) resources(connection string) []string {
	path := sha256.Sum256([]byte(attachment.Path))
	return []string{"control-uart:" + connection, "probe-uart:" + hex.EncodeToString(path[:])}
}

func (binding boardTaskBinding) uartIdentifyResources(connection string) []string {
	resources := binding.Identify.resources(connection)
	if binding.IdentifiedSerial != "" {
		resources = append(resources, "board:"+binding.IdentifiedSerial)
	}
	return resources
}

type uartIdentifyRow struct {
	Binding    boardTaskBinding
	Kind       string
	Connection string
	State      string
	Cancelled  bool
	Progress   string
	Result     map[string]json.RawMessage
}

func readUARTIdentify(ctx context.Context, tx *sql.Tx, id string) (uartIdentifyRow, error) {
	var row uartIdentifyRow
	var original, document string
	var result sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT x.serial,x.connection_id,t.kind,t.state,t.cancel_requested,t.progress,t.result,d.document
		FROM tasks t JOIN `+boardSingleTarget+` JOIN flash_details d ON d.task_id=t.id
		WHERE t.id=? AND t.kind IN (?,?) AND t.actor='web'`, id, uartIdentifyKind, sshOpenTask).
		Scan(&original, &row.Connection, &row.Kind, &row.State, &row.Cancelled, &row.Progress, &result, &document)
	if errors.Is(err, sql.ErrNoRows) {
		return row, &QueueFailure{404, "task not found"}
	}
	if err != nil {
		return row, err
	}
	if !taskReceiptID.MatchString(row.Connection) || json.Unmarshal([]byte(document), &row.Binding) != nil ||
		!row.Binding.valid(original, row.Kind) || row.Binding.Identify == nil {
		return row, staleUARTIdentify
	}
	row.Result, err = readJournalResult(result)
	return row, err
}

func readUARTIdentifyProgress(raw json.RawMessage) (terminalOpenProgress, bool) {
	var progress terminalOpenProgress
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if len(raw) > 4096 || d.Decode(&progress) != nil || progress.Total != 1 || len(progress.Stages) == 0 ||
		len(progress.Stages) > 16 || progress.Phase != progress.Stages[len(progress.Stages)-1].Phase ||
		progress.Done < 0 || progress.Done > 1 || (progress.Phase == "probe-finished") != (progress.Done == 1) {
		return progress, false
	}
	for _, step := range progress.Stages {
		if step.At <= 0 || step.Endpoint != "" {
			return progress, false
		}
		switch step.Phase {
		case "checking-probe-settings", "acquiring-console", "checking-shell", "sending-probe", "waiting-probe-response",
			"reading-probe-result", "applying-probe-result", "probe-finished":
		default:
			return progress, false
		}
	}
	return progress, true
}

func completeUARTFrame(progress terminalOpenProgress) bool {
	for _, step := range progress.Stages {
		if step.Phase == "reading-probe-result" {
			return true
		}
	}
	return false
}

func pendingUARTProbePhase(phase string) bool {
	switch phase {
	case "acquiring-console", "checking-shell", "sending-probe", "waiting-probe-response",
		"reading-probe-result", "applying-probe-result":
		return true
	default:
		return false
	}
}

func pendingUARTProbeUnconfirmed(progress terminalOpenProgress) bool {
	switch progress.Phase {
	case "checking-shell", "sending-probe", "waiting-probe-response":
		return true
	default:
		return false
	}
}

func saveUARTIdentifyBinding(ctx context.Context, tx *sql.Tx, id string, binding boardTaskBinding) error {
	document, err := json.Marshal(binding)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE flash_details SET document=? WHERE task_id=?", string(document), id)
	return err
}

func updateUARTIdentifyResult(ctx context.Context, tx *sql.Tx, id, state, message string,
	result map[string]json.RawMessage, now float64) error {
	encoded, err := json.Marshal(result)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE tasks SET state=?,result=?,updated=?,error=? WHERE id=?",
		state, string(encoded), now, message, id)
	return err
}

func bindUARTIdentify(ctx context.Context, tx *sql.Tx, req boardIdentityRequest, now float64) (*boardRegistryRecord, error) {
	id := req.IdentifyTaskID
	row, err := readUARTIdentify(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	binding := row.Binding
	progress, valid := readUARTIdentifyProgress(json.RawMessage(row.Progress))
	if row.Kind == sshOpenTask {
		progress, valid = readTerminalOpenProgress(json.RawMessage(row.Progress), row.Kind, "")
	}
	if row.State != "running" || row.Cancelled || !binding.Issued || binding.IdentifiedSerial != "" ||
		journalOutcome(row.Result) != "issued" || row.Connection != *req.ConnectionID ||
		binding.Identify.Path != req.Path || binding.Identify.Device != req.Device ||
		!valid || progress.Phase != "applying-probe-result" || !completeUARTFrame(progress) {
		return nil, staleUARTIdentify
	}
	if err := validateUnboundUART(ctx, tx, row.Connection, id); err != nil {
		return nil, err
	}
	if err := requireFlashTaskHolds(ctx, tx, id, "active", binding.uartIdentifyResources(row.Connection), staleUARTIdentify); err != nil {
		return nil, err
	}
	var conflict bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM identity_conflicts WHERE serial=?)", req.Serial).
		Scan(&conflict); err != nil {
		return nil, err
	}
	if conflict {
		return nil, staleUARTIdentify
	}
	if err := boardLeaseIdle(ctx, tx, req.Serial); err != nil {
		return nil, err
	}
	if err := checkControlLease(ctx, tx, req.Serial, "web", "", nil, now); err != nil {
		return nil, err
	}
	record, err := upsertBoardIdentity(ctx, tx, req, now)
	if err != nil {
		return nil, err
	}
	binding.IdentifiedSerial = req.Serial
	if err := saveUARTIdentifyBinding(ctx, tx, id, binding); err != nil {
		return nil, err
	}
	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{"INSERT INTO task_board_targets(task_id,serial) VALUES(?,?)", []any{id, req.Serial}},
		{"INSERT INTO flash_resource_holds VALUES(?,?,'active',?)", []any{"board:" + req.Serial, id, now}},
		{"INSERT INTO events(serial,ts,actor,action,detail) VALUES(?,?,'web','identified',?)", []any{req.Serial, now, req.Path}},
	} {
		if _, err := tx.ExecContext(ctx, stmt.sql, stmt.args...); err != nil {
			return nil, err
		}
	}
	var facts map[string]json.RawMessage
	if err := json.Unmarshal(req.Info, &facts); err != nil {
		return nil, err
	}
	result := row.Result
	for _, key := range []string{"hostname", "ips", "sshd", "identity_status", "serial_source"} {
		if value, ok := facts[key]; ok {
			result[key] = value
		}
	}
	result["serial"] = json.RawMessage(strconv.Quote(req.Serial))
	result["device_key"] = json.RawMessage(strconv.Quote(record.Label))
	if row.Kind == uartIdentifyKind {
		result["ok"], result["cleanup_confirmed"] = json.RawMessage("true"), json.RawMessage("true")
		result["_task_outcome"] = json.RawMessage(`"observed"`)
	}
	if err := updateUARTIdentifyResult(ctx, tx, id, row.State, "", result, now); err != nil {
		return nil, err
	}
	return record, nil
}

func changeUARTIdentify(ctx context.Context, db *sql.Conn, req boardTransition) (bool, error) {
	if !taskReceiptID.MatchString(req.TaskID) || req.Control || req.ShellCase || req.TerminalOpen || req.ArtifactID != "" ||
		req.Proof != nil || req.Outcome != "" || req.Result != nil && req.Event != "complete" || req.Error != "" ||
		req.Event != "fail" && (req.Cancelled || req.Entered) || (req.Event == "update") != (req.Progress != nil) {
		return false, invalidUARTIdentify
	}
	return boardTransaction(ctx, db, func(tx *sql.Tx) (bool, error) {
		row, err := readUARTIdentify(ctx, tx, req.TaskID)
		if err != nil {
			return false, err
		}
		if row.Kind != uartIdentifyKind {
			return false, invalidUARTIdentify
		}
		if row.State != "running" && (row.State != "queued" || req.Event != "fail") {
			return false, nil
		}
		binding := row.Binding
		after, outcome := row.State, journalOutcome(row.Result)
		progress, _ := readUARTIdentifyProgress(json.RawMessage(row.Progress))
		clean, finished, message := false, false, ""
		now := desktopJournalTime()
		switch req.Event {
		case "issue":
			if row.Cancelled {
				return false, &QueueFailure{409, "task cancelled"}
			}
			if binding.Issued || outcome != "not-issued" || progress.Phase != "checking-probe-settings" {
				return false, &QueueFailure{409, "task changed before dispatch"}
			}
			if err := validateUnboundUART(ctx, tx, row.Connection, req.TaskID); err != nil {
				return false, err
			}
			if err := requireFlashTaskHolds(ctx, tx, req.TaskID, "active", binding.uartIdentifyResources(row.Connection), staleUARTIdentify); err != nil {
				return false, err
			}
			binding.Issued = true
			if err := saveUARTIdentifyBinding(ctx, tx, req.TaskID, binding); err != nil {
				return false, err
			}
			outcome, row.Result["cleanup_confirmed"] = "issued", json.RawMessage("false")
		case "update":
			progress, valid := readUARTIdentifyProgress(req.Progress)
			if !valid || !binding.Issued && progress.Phase != "checking-probe-settings" {
				return false, invalidUARTIdentify
			}
			_, err := tx.ExecContext(ctx, "UPDATE tasks SET progress=?,updated=? WHERE id=?", string(req.Progress), now, req.TaskID)
			return err == nil, err
		case "complete":
			if progress.Phase != "probe-finished" || !binding.Issued || !completeUARTFrame(progress) {
				return false, staleUARTIdentify
			}
			if binding.IdentifiedSerial == "" {
				var metadata map[string]json.RawMessage
				if outcome != "issued" || json.Unmarshal(req.Result, &metadata) != nil ||
					len(metadata) != 1 || string(metadata["identified"]) != "false" {
					return false, staleUARTIdentify
				}
				outcome = "observed"
				row.Result["ok"], row.Result["identified"], row.Result["cleanup_confirmed"] =
					json.RawMessage("true"), json.RawMessage("false"), json.RawMessage("true")
			} else if outcome != "observed" || req.Result != nil {
				return false, staleUARTIdentify
			}
			after, clean, finished = "completed", true, true
		case "fail":
			rowState := request{Event: req.Event, Kind: uartIdentifyKind, State: row.State, Outcome: outcome,
				Cancelled: req.Cancelled || row.Cancelled, Entered: req.Entered, CleanupConfirmed: boardCleanup(row.Result)}
			clean = !binding.Issued || progress.Phase == "checking-probe-settings" || progress.Phase == "acquiring-console" ||
				completeUARTFrame(progress) ||
				binding.IdentifiedSerial != ""
			decision, err := decide(rowState)
			if err != nil {
				return false, err
			}
			after, outcome, finished = decision.State, decision.Outcome, true
			if binding.IdentifiedSerial != "" {
				outcome = "observed"
			}
			message = "识别设备失败，请核对原串口连接和执行步骤"
			if rowState.Cancelled {
				message = "task cancelled"
			}
			row.Result["cleanup_confirmed"] = json.RawMessage(strconv.FormatBool(clean))
		default:
			return false, invalidUARTIdentify
		}
		row.Result["_task_outcome"] = json.RawMessage(strconv.Quote(outcome))
		if err := updateUARTIdentifyResult(ctx, tx, req.TaskID, after, message, row.Result, now); err != nil {
			return false, err
		}
		if finished {
			return true, finishBoardHolds(ctx, tx, req.TaskID, now, clean)
		}
		return true, nil
	})
}
