package stationtask

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"decklab/mcp-gateway/internal/stationuart"
	"decklab/mcp-gateway/internal/strictjson"
)

const serialRescueKind = "serial-rescue"

var (
	invalidSerialRescue = &QueueFailure{400, "invalid serial rescue operation"}
	staleSerialRescue   = &QueueFailure{409, "original serial rescue attachment changed"}
	serialRescueTTY     = regexp.MustCompile(`^/dev/tty[A-Za-z0-9_-]{1,64}$`)
	serialRescueTTYID   = regexp.MustCompile(`^[0-9]{1,20}:[0-9]{1,20}:[0-9a-f]{1,8}:[0-9a-f]{1,8}$`)
	serialRescueUSBID   = regexp.MustCompile(`^[0-9]{1,20}:[0-9]{1,20}:[0-9]{1,20}$`)
	serialRescueUSBPort = regexp.MustCompile(`^[1-9][0-9]*-[1-9][0-9]*(\.[1-9][0-9]*)*$`)
)

type serialRescueAttachment struct {
	uartIdentifyAttachment
	USBPort     string `json:"usb_port"`
	TTYIdentity string `json:"tty_identity"`
	USBIdentity string `json:"usb_identity"`
}

func (binding serialRescueAttachment) valid() bool {
	return binding.uartIdentifyAttachment.valid() &&
		(serialRescueTTY.MatchString(binding.Device) || stationuart.MacCallout(binding.Device)) && len(binding.USBPort) <= 80 &&
		serialRescueUSBPort.MatchString(binding.USBPort) &&
		serialRescueTTYID.MatchString(binding.TTYIdentity) && serialRescueUSBID.MatchString(binding.USBIdentity)
}

func (binding serialRescueAttachment) endpoint() string {
	return strings.Replace(binding.USBPort, "-", ".", 1)
}

func (binding serialRescueAttachment) resources(serial, connection string) []string {
	return append(binding.uartIdentifyAttachment.resources(serial, connection),
		"flash-usb:local:"+binding.endpoint())
}

func (binding boardTaskBinding) validSerialRescue(serial, kind string) bool {
	leaseBound := boardLeaseID.MatchString(binding.LeaseID) && binding.LeaseRevision > 0
	return kind == serialRescueKind && (serial == "" || validRegistrySerial(serial)) &&
		binding.SerialRescue != nil && binding.SerialRescue.valid() && requestIDPattern.MatchString(binding.Attempt) &&
		(binding.LeaseID == "" && binding.LeaseRevision == 0 || serial != "" && leaseBound) &&
		binding.Remote == nil && binding.CaseRun == nil && binding.InputArtifact == "" && binding.SlotControl == nil &&
		binding.SlotEvidence == nil && binding.Identify == nil && binding.IdentifiedSerial == "" &&
		binding.USBPort == "" && !binding.Offline && !binding.ResolveDownload && binding.Download == nil &&
		!binding.ControlCleanupFailed && !binding.RecoveryRequired
}

func validateSerialRescueAdmission(req boardAdmission) error {
	if req.Kind != serialRescueKind || req.SerialRescue == nil || !req.SerialRescue.valid() ||
		!taskReceiptID.MatchString(req.ConnectionID) || req.Serial == "" && req.Proof != nil ||
		req.Serial != "" && !validRegistrySerial(req.Serial) || req.USBPort != "" || req.Offline ||
		req.ResolveDownload || req.Remote != nil || req.SlotControl != nil || req.CaseRun != nil || req.Identify != nil {
		return invalidSerialRescue
	}
	if req.Actor != "web" {
		return &QueueFailure{403, "only the web owner can start serial rescue"}
	}
	return nil
}

func matchSerialRescueReplay(ctx context.Context, tx *sql.Tx, id string, req boardAdmission) error {
	var serial, connection string
	var saved sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT x.serial,x.connection_id,d.document FROM tasks t
		JOIN `+boardSingleTarget+` LEFT JOIN flash_details d ON d.task_id=t.id WHERE t.id=?`, id).
		Scan(&serial, &connection, &saved)
	if errors.Is(err, sql.ErrNoRows) {
		return boardRequestConflict()
	}
	if err != nil {
		return err
	}
	if serial != req.Serial || connection != req.ConnectionID {
		return boardRequestConflict()
	}
	// The predecessor stored no detailed attachment but still bound the
	// original UART connection and idempotency digest.
	if !saved.Valid {
		return nil
	}
	var bound boardTaskBinding
	if json.Unmarshal([]byte(saved.String), &bound) != nil || !bound.validSerialRescue(serial, serialRescueKind) ||
		*bound.SerialRescue != *req.SerialRescue {
		return boardRequestConflict()
	}
	return nil
}

func serialRescueBusy(ctx context.Context, tx *sql.Tx, port, currentTask string) error {
	err := flashEndpointAvailable(ctx, tx, port, currentTask)
	if errors.Is(err, flashPrepareBusy) {
		return &QueueFailure{423, "original serial rescue USB port is occupied"}
	}
	return err
}

type serialRescueResult struct {
	OK            *bool  `json:"ok"`
	Recovered     *bool  `json:"recovered"`
	Mode          string `json:"mode"`
	Status        string `json:"status"`
	Note          string `json:"note,omitempty"`
	Hint          string `json:"hint,omitempty"`
	RequiresSetup bool   `json:"requires_setup"`
}

func readSerialRescueResult(raw json.RawMessage) (serialRescueResult, error) {
	var result serialRescueResult
	if len(raw) == 0 || len(raw) > 8192 {
		return result, invalidSerialRescue
	}
	if _, err := strictjson.Decode(raw); err != nil {
		return result, invalidSerialRescue
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&result) != nil || result.OK == nil || result.Recovered == nil || result.Mode != "rebind" ||
		len(result.Note) > 4096 || len(result.Hint) > 2048 ||
		strings.ContainsFunc(result.Note, unicode.IsControl) || strings.ContainsFunc(result.Hint, unicode.IsControl) {
		return result, invalidSerialRescue
	}
	switch result.Status {
	case "rebound":
		if *result.OK && !result.RequiresSetup {
			return result, nil
		}
	case "not-issued":
		if !*result.OK && !*result.Recovered {
			return result, nil
		}
	case "unknown":
		if !*result.OK && !*result.Recovered && !result.RequiresSetup {
			return result, nil
		}
	}
	return result, invalidSerialRescue
}

func writeSerialRescueResult(fields map[string]json.RawMessage, result serialRescueResult) error {
	encoded, err := json.Marshal(result)
	if err != nil {
		return err
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &payload); err != nil {
		return err
	}
	for key, value := range payload {
		fields[key] = value
	}
	return nil
}

func serialRescueFailure(issued bool) serialRescueResult {
	no := false
	result := serialRescueResult{OK: &no, Recovered: &no, Mode: "rebind", Status: "not-issued",
		Note: "未发出串口重连指令"}
	if issued {
		result.Status = "unknown"
		result.Note = "原串口重连结果未确认"
	}
	return result
}

type serialRescueRow struct {
	Serial     string
	Connection string
	Client     string
	State      string
	Cancelled  bool
}

func changeSerialRescue(ctx context.Context, db *sql.Conn, req boardTransition) (bool, error) {
	if !taskReceiptID.MatchString(req.TaskID) || req.Control || req.Identify || req.TerminalOpen || req.ShellCase ||
		req.ArtifactID != "" || req.Progress != nil || req.Outcome != "" ||
		(req.Event != "issue" && req.Proof != nil) || (req.Event == "complete") != (req.Result != nil) ||
		req.Event != "fail" && (req.Cancelled || req.Entered || req.Error != "") {
		return false, invalidSerialRescue
	}
	var result serialRescueResult
	if req.Event == "complete" {
		var err error
		result, err = readSerialRescueResult(req.Result)
		if err != nil {
			return false, err
		}
	}
	return boardTransaction(ctx, db, func(tx *sql.Tx) (bool, error) {
		var row serialRescueRow
		var document string
		var saved sql.NullString
		err := tx.QueryRowContext(ctx, `SELECT x.serial,x.connection_id,t.client_id,t.state,t.cancel_requested,t.result,d.document
			FROM tasks t JOIN `+boardSingleTarget+` JOIN flash_details d ON d.task_id=t.id
			WHERE t.id=? AND t.kind=? AND t.actor='web'`, req.TaskID, serialRescueKind).
			Scan(&row.Serial, &row.Connection, &row.Client, &row.State, &row.Cancelled, &saved, &document)
		if errors.Is(err, sql.ErrNoRows) {
			return false, &QueueFailure{404, "task not found"}
		}
		if err != nil {
			return false, err
		}
		var binding boardTaskBinding
		if !taskReceiptID.MatchString(row.Connection) || json.Unmarshal([]byte(document), &binding) != nil ||
			!binding.validSerialRescue(row.Serial, serialRescueKind) {
			return false, staleSerialRescue
		}
		if row.State != "running" && (row.State != "queued" || req.Event != "fail") {
			return false, nil
		}
		fields, err := readJournalResult(saved)
		if err != nil {
			return false, err
		}
		now := desktopJournalTime()
		keys := binding.SerialRescue.resources(row.Serial, row.Connection)
		if err := requireFlashTaskHolds(ctx, tx, req.TaskID, "active", keys, staleSerialRescue); err != nil {
			return false, err
		}
		after, outcome, message := row.State, journalOutcome(fields), ""
		switch req.Event {
		case "issue":
			if row.Cancelled {
				return false, &QueueFailure{409, "task cancelled"}
			}
			if binding.Issued || outcome != "not-issued" {
				return false, &QueueFailure{409, "task changed before dispatch"}
			}
			if err := validateSerialRescueDispatch(ctx, tx, req, row, binding, now); err != nil {
				return false, err
			}
			binding.Issued = true
			if err := saveUARTIdentifyBinding(ctx, tx, req.TaskID, binding); err != nil {
				return false, err
			}
			if row.Serial != "" {
				if _, err := tx.ExecContext(ctx, `INSERT INTO events(serial,ts,actor,action,detail)
					VALUES(?,?,'web','rescue',?)`, row.Serial, now, req.TaskID); err != nil {
					return false, err
				}
			}
			fields["cleanup_confirmed"], fields["_task_outcome"] = json.RawMessage("false"), json.RawMessage(`"issued"`)
			return true, updateUARTIdentifyResult(ctx, tx, req.TaskID, after, "", fields, now)
		case "complete":
			if !binding.Issued && result.Status != "not-issued" ||
				binding.Issued && outcome != "issued" || !binding.Issued && outcome != "not-issued" {
				return false, staleSerialRescue
			}
			after = "failed"
			if result.Status == "rebound" {
				after, outcome = "completed", "acknowledged"
			} else {
				outcome, message = result.Status, serialRescueFailure(result.Status == "unknown").Note
			}
		case "fail":
			result = serialRescueFailure(binding.Issued)
			after, outcome, message = "failed", result.Status, result.Note
			if req.Cancelled || row.Cancelled {
				after, message = "cancelled", "task cancelled"
			}
		default:
			return false, invalidSerialRescue
		}
		clean := outcome != "unknown"
		if err := writeSerialRescueResult(fields, result); err != nil {
			return false, err
		}
		fields["_task_outcome"] = json.RawMessage(strconv.Quote(outcome))
		fields["cleanup_confirmed"] = json.RawMessage(strconv.FormatBool(clean))
		if err := updateUARTIdentifyResult(ctx, tx, req.TaskID, after, message, fields, now); err != nil {
			return false, err
		}
		return true, finishBoardHolds(ctx, tx, req.TaskID, now, clean)
	})
}

func validateSerialRescueDispatch(ctx context.Context, tx *sql.Tx, req boardTransition, row serialRescueRow,
	binding boardTaskBinding, now float64) error {
	if row.Serial == "" {
		if req.Proof != nil {
			return invalidSerialRescue
		}
		if err := validateUnboundUART(ctx, tx, row.Connection, req.TaskID); err != nil {
			return err
		}
	} else {
		if req.Proof == nil && binding.LeaseID != "" || req.Proof != nil &&
			(req.Proof.ID != binding.LeaseID || req.Proof.Generation != binding.LeaseRevision) {
			return deniedBoardLease("stale-lease")
		}
		if err := boardValidateTarget(ctx, tx, row.Serial, row.Connection); err != nil {
			return err
		}
		if err := checkLinkPaths(ctx, tx, row.Serial, "serial"); err != nil {
			return err
		}
		if err := checkControlLease(ctx, tx, row.Serial, "web", row.Client, req.Proof, now); err != nil {
			return err
		}
	}
	return serialRescueBusy(ctx, tx, binding.SerialRescue.endpoint(), req.TaskID)
}

func serialRescueBlockedPaths(ctx context.Context, conn *sql.Conn) (*[]string, error) {
	rows, err := conn.QueryContext(ctx, `SELECT x.serial,x.connection_id,d.document,h.resource FROM tasks t
		LEFT JOIN `+boardSingleTarget+` LEFT JOIN flash_details d ON d.task_id=t.id
		JOIN flash_resource_holds h ON h.task_id=t.id
		WHERE t.kind=? AND h.state IN ('active','recovery')`, serialRescueKind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	set := make(map[string]struct{})
	for rows.Next() {
		var serial, connection, saved sql.NullString
		var resource string
		if err := rows.Scan(&serial, &connection, &saved, &resource); err != nil {
			return nil, err
		}
		var binding boardTaskBinding
		if !saved.Valid || !serial.Valid || !taskReceiptID.MatchString(connection.String) ||
			json.Unmarshal([]byte(saved.String), &binding) != nil ||
			!binding.validSerialRescue(serial.String, serialRescueKind) ||
			!slices.Contains(binding.SerialRescue.resources(serial.String, connection.String), resource) {
			return nil, &QueueFailure{503, "cannot verify serial rescue hold"}
		}
		set[binding.SerialRescue.Path] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	paths := make([]string, 0, len(set))
	for path := range set {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	return &paths, nil
}
