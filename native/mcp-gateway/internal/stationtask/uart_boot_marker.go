package stationtask

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"

	"decklab/mcp-gateway/internal/strictjson"
)

const bootMarkerPath = "/boot/decklab-id"

var bootMarkerPattern = regexp.MustCompile(`^boot-[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

type uartBootMarkerReceipt struct {
	Status string `json:"status"`
	Marker string `json:"marker"`
}

func (binding boardTaskBinding) provisionsBootMarker() bool {
	return binding.Identify != nil && binding.Identify.BootMarker != ""
}

func validateBootMarkerBoard(ctx context.Context, tx *sql.Tx, serial, marker string) error {
	if serial == "" {
		return nil
	}
	var source sql.NullString
	err := tx.QueryRowContext(ctx, "SELECT json_extract(info,'$.serial_source') FROM boards WHERE serial=?", serial).Scan(&source)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (serial != marker || source.String != "boot-marker") {
		return &QueueFailure{409, "only a board already identified by its boot marker may initialize that marker"}
	}
	return err
}

func checkBootMarkerSerialAccess(ctx context.Context, tx *sql.Tx, req boardLeaseRequest) error {
	var mismatch bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tasks t JOIN flash_details d ON d.task_id=t.id
		WHERE t.id=? AND t.kind=? AND json_type(d.document,'$.identify_attachment.boot_marker')='text' AND
		(t.state!='running' OR json_extract(d.document,'$.identify_attachment.path')!=? OR NOT EXISTS(
			SELECT 1 FROM task_targets x WHERE x.task_id=t.id AND x.serial=? AND x.connection_id=?)))`,
		req.TaskID, uartIdentifyKind, req.UARTPath, req.Serial, req.ConnectionID).Scan(&mismatch)
	if err != nil {
		return err
	}
	if mismatch {
		return &QueueFailure{423, "original boot marker UART attachment is required"}
	}
	return nil
}

func matchBootMarkerReplay(ctx context.Context, tx *sql.Tx, id string, req boardAdmission) error {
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
	proposed := req.Identify.BootMarker != ""
	var previous boardTaskBinding
	if saved.Valid && json.Unmarshal([]byte(saved.String), &previous) != nil {
		return boardRequestConflict()
	}
	if !proposed && !previous.provisionsBootMarker() {
		return nil
	}
	if serial != req.Serial || connection != req.ConnectionID {
		return boardRequestConflict()
	}
	if !saved.Valid {
		// Old tasks did not have this typed record. Admission only returns the
		// previous exact request and schedules no new worker.
		return nil
	}
	if !previous.valid(serial, uartIdentifyKind) || !proposed || !previous.provisionsBootMarker() ||
		previous.Identify.Path != req.Identify.Path || previous.Identify.Device != req.Identify.Device {
		return boardRequestConflict()
	}
	return nil
}

func readBootMarkerDocument(raw json.RawMessage, target any) bool {
	if len(raw) == 0 || len(raw) > 512 {
		return false
	}
	record, err := strictjson.Decode(raw)
	_, object := record.(map[string]any)
	if err != nil || !object || !canonicalBoardReceiptFields(raw) {
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	return decoder.Decode(target) == nil
}

func (receipt uartBootMarkerReceipt) matches(row uartIdentifyRow) bool {
	if !row.Binding.provisionsBootMarker() || !bootMarkerPattern.MatchString(receipt.Marker) {
		return false
	}
	switch receipt.Status {
	case "created":
		return row.Serial == "" && receipt.Marker == row.Binding.Identify.BootMarker
	case "retained":
		return row.Serial == "" || receipt.Marker == row.Serial
	default:
		return false
	}
}

func recordBootMarkerReceipt(ctx context.Context, tx *sql.Tx, row uartIdentifyRow,
	req boardTransition, progress terminalOpenProgress) (string, error) {
	binding := row.Binding
	if !binding.provisionsBootMarker() || !binding.Issued || row.Cancelled ||
		journalOutcome(row.Result) != "issued" || progress.Phase != "reading-probe-result" ||
		row.Result["boot_marker_receipt"] != nil || row.Result["boot_marker_refusal"] != nil {
		return "", staleUARTIdentify
	}
	if err := requireFlashTaskHolds(ctx, tx, req.TaskID, "active",
		binding.uartIdentifyResources(row.Serial, row.Connection), staleUARTIdentify); err != nil {
		return "", err
	}
	if req.Event == "boot-marker-refused" {
		var refusal struct {
			Reason string `json:"reason"`
		}
		if !readBootMarkerDocument(req.Result, &refusal) ||
			(refusal.Reason != "not-a-regular-file" && refusal.Reason != "invalid-existing-marker" &&
				(refusal.Reason != "registered-marker-missing" || row.Serial == "")) {
			return "", invalidUARTIdentify
		}
		raw, err := json.Marshal(refusal)
		if err != nil {
			return "", err
		}
		row.Result["boot_marker_refusal"] = raw
		row.Result["cleanup_confirmed"] = json.RawMessage("true")
		return "not-issued", nil
	}
	var receipt uartBootMarkerReceipt
	if !readBootMarkerDocument(req.Result, &receipt) || !receipt.matches(row) {
		return "", staleUARTIdentify
	}
	raw, err := json.Marshal(receipt)
	if err != nil {
		return "", err
	}
	row.Result["boot_marker_receipt"] = raw
	// Only an identity commit can clear recovery if binding later fails.
	return "issued", nil
}

func bootMarkerMatchesIdentity(row uartIdentifyRow, info json.RawMessage) bool {
	var receipt uartBootMarkerReceipt
	var facts struct {
		Marker string `json:"boot_marker"`
	}
	return readBootMarkerDocument(row.Result["boot_marker_receipt"], &receipt) && receipt.matches(row) &&
		json.Unmarshal(info, &facts) == nil && facts.Marker == receipt.Marker
}

func writeBootMarkerAudit(ctx context.Context, tx *sql.Tx, serial string, now float64) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO events(serial,ts,actor,action,detail)
		VALUES(?,?,'web','boot-marker-initialized',?)`, serial, now, bootMarkerPath)
	return err
}
