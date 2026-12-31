package stationtask

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/serialdriver"
	"decklab/mcp-gateway/internal/strictjson"
)

func controlTaskKind(kind string) bool {
	return kind == "hardware-driver" || standardControlTask(kind)
}

// Only standard actions can target an offline board or a port-mode attachment.
// A custom action always requires the original live board connection.
func standardControlTask(kind string) bool {
	switch kind {
	case "hardware-reset", "hardware-power-on", "hardware-power-off", "hardware-wake", "hardware-enter-download", "hardware-flash":
		return true
	default:
		return false
	}
}

func validateControlAttachment(ctx context.Context, tx journalReader, serial, connection string, offline bool) error {
	if !offline {
		return boardValidateTarget(ctx, tx, serial, connection)
	}
	var registered int
	err := tx.QueryRowContext(ctx, `SELECT 1 FROM boards WHERE serial=?
		AND NOT EXISTS (SELECT 1 FROM identity_conflicts WHERE serial=?)`, serial, serial).Scan(&registered)
	if errors.Is(err, sql.ErrNoRows) {
		return &QueueFailure{409, "hardware target connection or identity changed"}
	}
	return err
}

func checkControlLease(ctx context.Context, tx *sql.Tx, serial, actor, client string, proof *boardLeaseProof, now float64) error {
	if proof != nil {
		return requireBoardLease(ctx, tx, serial, actor, client, proof, now)
	}
	if err := checkChannelOwners(ctx, tx, serial); err != nil {
		return err
	}
	return checkExclusiveOwner(ctx, tx, serial, now)
}

func checkExclusiveOwner(ctx context.Context, tx *sql.Tx, serial string, now float64) error {
	row, expired, err := readBoardLease(ctx, tx, serial, now)
	if err != nil || row == nil || row.State == "released" {
		return err
	}
	if row.State == "recovery" {
		denied := deniedBoardLease("lease-recovery")
		if expired {
			return &boardLeaseExpiry{denied}
		}
		return denied
	}
	return deniedBoardLease("input-owned")
}

type controlReceipt struct {
	Provider          string `json:"provider"`
	Observation       string `json:"observation"`
	Unit              *int   `json:"unit"`
	Slot              *int   `json:"slot"`
	Controller        string `json:"controller,omitempty"`
	Driver            string `json:"driver"`
	DriverAction      string `json:"driver_action,omitempty"`
	DriverActionLabel string `json:"driver_action_label,omitempty"`
	Acknowledged      bool   `json:"acknowledged"`
	DriverID          string `json:"driver_receipt_id,omitempty"`
	Transport         string `json:"transport,omitempty"`
	SerialWritten     bool   `json:"serial_written,omitempty"`
}

type controlResult struct {
	Action        string          `json:"action"`
	Control       controlReceipt  `json:"control"`
	ControlResult string          `json:"control_result"`
	Duration      *int            `json:"duration_ms"`
	Driver        string          `json:"driver"`
	DriverID      string          `json:"driver_receipt_id"`
	ExitCode      *int            `json:"exit_code"`
	HTTPStatus    *int            `json:"http_status"`
	OK            bool            `json:"ok"`
	Provider      string          `json:"provider"`
	Slot          *int            `json:"slot"`
	Unit          *int            `json:"unit"`
	Reading       json.RawMessage `json:"reading,omitempty"`
	// Diagnosis is the slot identification's wiring evidence chain; it may
	// appear on any update and stays in the final result.
	Diagnosis json.RawMessage `json:"diagnosis,omitempty"`
	notSent   bool
}

var controlIdentifier = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,100}$`)

func readControlResult(raw json.RawMessage) (controlResult, bool) {
	var result controlResult
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if len(raw) > 8192 || dec.Decode(&result) != nil || !result.validFields(raw) {
		return result, false
	}
	if result.Diagnosis != nil {
		diagnosis, ok := decodeWiringDiagnosis(result.Diagnosis)
		if !ok {
			return result, false
		}
		result.notSent = diagnosis.Code == "control-not-sent"
	}
	r := result.Control
	expectedResult := ""
	if r.Acknowledged {
		expectedResult = "acknowledged"
	} else if r.SerialWritten {
		expectedResult = "written"
	}
	if r.Observation != "not-checked" || strings.ContainsFunc(r.Controller, unicode.IsControl) ||
		utf8.RuneCountInString(r.Controller) > 2048 ||
		(r.DriverID != "" && (!r.Acknowledged || r.Provider != "external" || !controlIdentifier.MatchString(r.DriverID))) ||
		result.ControlResult != expectedResult ||
		(r.Provider != "esphome-board" && (r.Transport != "" || r.SerialWritten)) {
		return result, false
	}
	switch r.Provider {
	case "external":
		if r.Unit != nil || r.Slot == nil || *r.Slot < 0 || *r.Slot > 65536 ||
			!controlIdentifier.MatchString(r.Driver) || r.Controller != "" {
			return result, false
		}
	case "serial-driver":
		if !serialdriver.ValidID(r.Driver) || !serialdriver.ValidActionID(r.DriverAction) ||
			r.Slot == nil || *r.Slot < 0 || *r.Slot > 255 || r.Unit == nil || *r.Unit < 0 || *r.Unit > 255 {
			return result, false
		}
	case "serial-relay":
		if r.Unit == nil || *r.Unit < 1 || *r.Unit > 247 || r.Slot == nil || *r.Slot < 1 || *r.Slot > 65536 ||
			r.Driver != "" || r.Controller != "" {
			return result, false
		}
	case "home-assistant":
		if r.Unit != nil || r.Driver != "" || (r.Slot != nil && (*r.Slot < 0 || *r.Slot > 65535)) {
			return result, false
		}
	case "esphome-board":
		if r.Unit != nil || r.Driver != "" || r.Slot == nil || *r.Slot < 0 || *r.Slot > 3 ||
			!controlIdentifier.MatchString(r.Controller) ||
			(r.Transport != "" && r.Transport != "serial" && r.Transport != "home-assistant") ||
			(r.SerialWritten && r.Transport != "serial") || (r.Acknowledged && r.Transport == "") {
			return result, false
		}
	case "command", "bmc", "redfish":
		if r.Unit != nil || r.Slot != nil || r.Driver != "" || r.Controller != "" {
			return result, false
		}
	default:
		return result, false
	}
	return result, true
}

// The serial driver records a completed exchange, never a bare UART write.
// Check field presence as well as decoded values: a false serial_written or
// empty driver_receipt_id would otherwise be indistinguishable from absence.
func (result controlResult) validFields(raw json.RawMessage) bool {
	doc, err := strictjson.Decode(raw)
	fields, _ := doc.(map[string]any)
	control, _ := fields["control"].(map[string]any)
	if err != nil || control == nil {
		return false
	}
	serial := result.Control.Provider == "serial-driver"
	for _, object := range []map[string]any{fields, control} {
		for name, value := range object {
			if !canonicalRegistryField(name) || !serial && name == "driver_action" {
				return false
			}
			if name == "driver_action_label" && (!serial || !serialdriver.ValidCustomActionID(result.Control.DriverAction) ||
				!serialdriver.ValidActionLabel(result.Control.DriverActionLabel)) {
				return false
			}
			if !serial {
				continue
			}
			switch name {
			case "driver_receipt_id", "serial_written", "controller", "transport", "diagnosis", "exit_code", "http_status":
				return false
			}
			if value == nil || (name == "driver" || name == "provider") && value == "" {
				return false
			}
		}
	}
	if result.Reading == nil {
		return true
	}
	reading, _ := fields["reading"].(map[string]any)
	value, _ := reading["value"].(string)
	unit, _ := reading["unit"].(string)
	return serial && result.Action == "driver" && result.OK && result.Control.Acknowledged &&
		result.Control.supportsAction("driver") && len(reading) == 2 && serialdriver.ValidReading(value, unit)
}

// A custom action must not substitute for one of the standard hardware tasks
// or acquire a storage-write or download capability by changing its name.
func (r controlReceipt) supportsAction(action string) bool {
	if r.Provider != "serial-driver" {
		return action != "driver"
	}
	if action == "driver" {
		return serialdriver.ValidCustomActionID(r.DriverAction)
	}
	return action == r.DriverAction && action != "flash"
}

func canonicalRegistryFields(raw json.RawMessage, nested string) bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return false
	}
	for key, field := range fields {
		if !canonicalRegistryField(key) || (key == nested && !canonicalRegistryFields(field, "")) {
			return false
		}
	}
	return true
}

func sameControlBinding(before, after controlReceipt) bool {
	before.Acknowledged, after.Acknowledged = false, false
	before.DriverID, after.DriverID = "", ""
	before.Transport, after.Transport = "", ""
	before.SerialWritten, after.SerialWritten = false, false
	return reflect.DeepEqual(before, after)
}

func (r controlReceipt) dispatched(outcome string) bool {
	return r.Acknowledged && outcome == "acknowledged" || r.SerialWritten && outcome == "issued"
}

func (r controlReceipt) rejectedPowerPress(action, errorCode string) bool {
	if action != "power-on" && action != "power-off" && action != "wake" {
		return false
	}
	return errorCode == "esphome-power-key-busy" && r.Provider == "esphome-board" &&
		r.Transport == "serial" && r.Slot != nil && *r.Slot == 0 && r.SerialWritten && !r.Acknowledged
}

func (value controlResult) completed(action string) bool {
	receipt := value.Control
	return value.OK && value.Action == action && receipt.supportsAction(action) && (receipt.Acknowledged || receipt.SerialWritten) &&
		(value.Provider == "" || value.Provider == receipt.Provider) &&
		(value.Driver == "" || value.Driver == receipt.Driver) &&
		(value.DriverID == "" || value.DriverID == receipt.DriverID) &&
		(value.Slot == nil || reflect.DeepEqual(value.Slot, receipt.Slot)) &&
		(value.Unit == nil || reflect.DeepEqual(value.Unit, receipt.Unit)) &&
		(value.ExitCode == nil || receipt.Provider == "command" && *value.ExitCode == 0) &&
		(value.HTTPStatus == nil || receipt.Provider == "redfish" && *value.HTTPStatus >= 200 && *value.HTTPStatus < 300) &&
		(value.Duration == nil || *value.Duration >= 0)
}

type controlProgress struct {
	Phase  string        `json:"phase"`
	Done   int           `json:"done"`
	Total  int           `json:"total"`
	Stages []controlStep `json:"stages"`
}

type controlStep struct {
	Phase    string `json:"phase"`
	At       int64  `json:"at_ms"`
	Endpoint string `json:"endpoint,omitempty"`
}

var controlProgressEndpoint = regexp.MustCompile(`^[A-Za-z0-9.:_%\-]{1,80}$`)

func validControlPhase(phase string) bool {
	switch phase {
	case "checking-board-control-target", "preparing-board-controller", "sending-board-control",
		"board-controller-acknowledged", "board-control-finished", "recording-existing-usb-targets", "checking-usb-identity",
		"board-usb-identity-verified", "reading-board-serial", slotUSBObservationStopped,
		"observing-boot-output", "checking-new-usb", "checking-uart-echo", "pairing-usb-uart",
		"classifying-wiring", "wiring-paired-pending-serial", "wiring-identified":
		return true
	default:
		return false
	}
}

func validControlProgress(raw json.RawMessage) bool {
	var p controlProgress
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if len(raw) > 4096 || dec.Decode(&p) != nil || !validControlPhase(p.Phase) || p.Done < 0 ||
		p.Total < p.Done || len(p.Stages) > 16 {
		return false
	}
	for _, step := range p.Stages {
		if !validControlPhase(step.Phase) || step.At <= 0 {
			return false
		}
		if step.Endpoint != "" && ((step.Phase != "sending-board-control" && step.Phase != "board-controller-acknowledged") ||
			!controlProgressEndpoint.MatchString(step.Endpoint)) {
			return false
		}
	}
	return true
}

func changeControlTask(ctx context.Context, db *sql.Conn, req boardTransition) (bool, error) {
	invalid := &QueueFailure{400, "invalid hardware task transition"}
	if !taskReceiptID.MatchString(req.TaskID) || req.ArtifactID != "" ||
		(req.Event != "fail" && (req.Error != "" || req.Cancelled || req.Entered)) ||
		(req.Event != "issue" && req.Proof != nil) ||
		(req.Progress != nil && (req.Event != "update" || req.Result != nil || req.Outcome != "")) {
		return false, invalid
	}
	var after controlResult
	if req.Result != nil {
		var ok bool
		after, ok = readControlResult(req.Result)
		if !ok || (req.Event != "complete" && (after.OK || after.Action != "" || after.Provider != "" || after.Reading != nil ||
			after.Duration != nil || after.Driver != "" || after.DriverID != "" || after.ExitCode != nil ||
			after.HTTPStatus != nil || after.Slot != nil || after.Unit != nil)) {
			return false, invalid
		}
	}
	if req.Progress != nil && !validControlProgress(req.Progress) {
		return false, invalid
	}
	return boardTransaction(ctx, db, func(tx *sql.Tx) (bool, error) {
		var row request
		var actor, client, serial, connection, bindingJSON string
		var saved sql.NullString
		var cancelled bool
		err := tx.QueryRowContext(ctx, `SELECT t.kind,t.state,t.actor,t.client_id,x.serial,x.connection_id,
			d.document,t.result,t.cancel_requested FROM tasks t JOIN `+boardSingleTarget+`
			JOIN flash_details d ON d.task_id=t.id WHERE t.id=?`, req.TaskID).
			Scan(&row.Kind, &row.State, &actor, &client, &serial, &connection, &bindingJSON, &saved, &cancelled)
		if errors.Is(err, sql.ErrNoRows) || err == nil && !controlTaskKind(row.Kind) {
			return false, &QueueFailure{404, "task not found"}
		}
		if err != nil {
			return false, err
		}
		if row.State != "running" && (row.State != "queued" || req.Event != "fail") {
			return false, nil
		}
		var binding boardTaskBinding
		if json.Unmarshal([]byte(bindingJSON), &binding) != nil || !binding.valid(serial, row.Kind) {
			return false, &QueueFailure{409, "hardware task requires original registry owner"}
		}
		if binding.Batch != nil {
			return false, &QueueFailure{409, "identification batch uses its own registry operation"}
		}
		value, err := readJournalResult(saved)
		if err != nil {
			return false, err
		}
		if req.Progress != nil {
			_, err := tx.ExecContext(ctx, "UPDATE tasks SET progress=?,updated=? WHERE id=?",
				string(req.Progress), desktopJournalTime(), req.TaskID)
			return err == nil, err
		}
		// A diagnosis cannot contradict a durable dispatch or survive a
		// later dispatch after a refusal.
		if binding.Issued && after.notSent {
			return false, invalid
		}
		if req.Result != nil && binding.SlotControl != nil && !binding.SlotControl.matchesReceipt(after.Control) {
			return false, invalid
		}
		var before controlReceipt
		hasControl := value["control"] != nil
		if hasControl && json.Unmarshal(value["control"], &before) != nil {
			return false, invalid
		}
		if req.Result != nil && hasControl && (!sameControlBinding(before, after.Control) ||
			before.Acknowledged && !after.Control.Acknowledged || before.DriverID != "" && before.DriverID != after.Control.DriverID ||
			before.SerialWritten && !after.Control.SerialWritten ||
			(before.Transport != "" || binding.Issued) && before.Transport != after.Control.Transport) {
			return false, &QueueFailure{409, "hardware controller receipt changed"}
		}
		action := strings.TrimPrefix(row.Kind, "hardware-")
		if req.Result != nil || req.Event == "issue" {
			receipt := after.Control
			if req.Event == "issue" {
				receipt = before
			}
			if !receipt.supportsAction(action) || binding.Port != nil && receipt.Provider == "serial-driver" {
				return false, invalid
			}
		}
		state, outcome := row.State, journalOutcome(value)
		now := desktopJournalTime()
		var terminal, release bool
		var audit, message string
		switch req.Event {
		case "issue":
			if cancelled {
				return false, &QueueFailure{409, "task cancelled"}
			}
			if saved := value["diagnosis"]; saved != nil {
				if diagnosis, ok := decodeWiringDiagnosis(saved); !ok || diagnosis.Code == "control-not-sent" {
					return false, invalid
				}
			}
			if !hasControl || req.Result != nil || req.Outcome != "" || binding.Issued || binding.ControlCleanupFailed || outcome != "not-issued" {
				return false, &QueueFailure{409, "hardware task cannot be dispatched again"}
			}
			if before.Provider == "esphome-board" && before.Transport == "" {
				return false, invalid
			}
			if binding.LeaseID == "" && req.Proof != nil || binding.LeaseID != "" &&
				(req.Proof == nil || req.Proof.ID != binding.LeaseID || req.Proof.Generation != binding.LeaseRevision) {
				return false, deniedBoardLease("stale-lease")
			}
			if binding.Port != nil {
				if err := binding.Port.validate(ctx, tx, connection, req.TaskID, row.Kind); err != nil {
					return false, err
				}
				if err := validateControlDownloadHolds(ctx, tx, req.TaskID, serial, connection, binding); err != nil {
					return false, err
				}
			} else if binding.SlotControl != nil {
				if err := binding.SlotControl.validateTarget(ctx, tx, connection, req.TaskID); err != nil {
					return false, err
				}
				if binding.SlotControl.AnyUART {
					if err := requireExclusiveSlotEnumeration(ctx, tx, req.TaskID); err != nil {
						return false, err
					}
				}
				if err := validateControlDownloadHolds(ctx, tx, req.TaskID, serial, connection, binding); err != nil {
					return false, err
				}
				if !binding.SlotControl.ControlOnly {
					baseline, err := controlDownloadBaseline(ctx, tx, "", nil)
					if err != nil {
						return false, err
					}
					if err := saveSlotControlEvidence(ctx, tx, req.TaskID, &slotControlEvidence{
						IssuedAt: now, Baseline: baseline}); err != nil {
						return false, err
					}
				}
			} else {
				if err := validateControlAttachment(ctx, tx, serial, connection, binding.Offline || binding.USBOnly); err != nil {
					return false, err
				}
				if err := checkLinkPaths(ctx, tx, serial, linkTaskPaths(row.Kind)...); err != nil {
					return false, err
				}
				if err := checkControlLease(ctx, tx, serial, actor, client, req.Proof, now); err != nil {
					return false, err
				}
				var held int
				err := tx.QueryRowContext(ctx, `SELECT 1 FROM flash_resource_holds
					WHERE resource=? AND task_id=? AND state='active'`, "board:"+serial, req.TaskID).Scan(&held)
				if errors.Is(err, sql.ErrNoRows) {
					return false, &QueueFailure{423, "hardware task no longer owns its board"}
				}
				if err != nil {
					return false, err
				}
			}
			if binding.ResolveDownload {
				if err := issueControlDownload(ctx, tx, req.TaskID, serial, connection, binding, now); err != nil {
					return false, err
				}
			}
			if _, err := tx.ExecContext(ctx, `UPDATE flash_details SET document=json_set(document,
				'$.board_dispatch_issued',json('true')) WHERE task_id=?`, req.TaskID); err != nil {
				return false, err
			}
			outcome = "issued"
			value["cleanup_confirmed"] = json.RawMessage("false")
		case "update":
			switch req.Outcome {
			case "acknowledged":
				if outcome != "issued" || req.Result == nil || !after.Control.Acknowledged ||
					after.Control.Provider == "esphome-board" && after.Control.Transport == "serial" && !before.SerialWritten {
					return false, invalid
				}
				outcome = "acknowledged"
			case "unknown":
				if !binding.Issued || req.Result != nil {
					return false, invalid
				}
				outcome = "unknown"
			case "":
				if req.Result == nil || (!hasControl && after.Control.Acknowledged) ||
					(after.Control.SerialWritten && !before.SerialWritten && (!binding.Issued || outcome != "issued")) ||
					(hasControl && before.Acknowledged != after.Control.Acknowledged) {
					return false, invalid
				}
				if !hasControl {
					audit = "hardware-start"
					// A supervisor interruption before the provider returns cannot
					// prove that its preparation process relinquished its handles.
					value["cleanup_confirmed"] = json.RawMessage("false")
				}
			default:
				return false, invalid
			}
		case "retain":
			if req.Result != nil || req.Outcome != "" {
				return false, invalid
			}
			value["cleanup_confirmed"] = json.RawMessage("false")
			if _, err := tx.ExecContext(ctx, `UPDATE flash_details SET document=json_set(document,
				'$.control_cleanup_failed',json('true')) WHERE task_id=?`, req.TaskID); err != nil {
				return false, err
			}
		case "complete":
			if binding.SlotControl != nil && !binding.SlotControl.ControlOnly || req.Result == nil || req.Outcome != "" || !before.dispatched(outcome) ||
				binding.ControlCleanupFailed || !after.completed(action) || before.SerialWritten != after.Control.SerialWritten ||
				before.Acknowledged != after.Control.Acknowledged {
				return false, &QueueFailure{409, "hardware task has no matching dispatch receipt"}
			}
			if binding.ResolveDownload {
				var target controlDownloadTarget
				if binding.Download == nil || !binding.Download.Published || json.Unmarshal(value["flash_target"], &target) != nil ||
					target.Serial != serial || target.TargetID != binding.Download.Candidate.TargetID ||
					target.Generation != binding.Download.Candidate.Generation {
					return false, controlDownloadStale
				}
				outcome = "observed"
			}
			terminal, release = true, true
			state, audit = "completed", "hardware-complete"
			value["cleanup_confirmed"] = json.RawMessage("true")
		case "fail":
			if req.Result != nil || req.Outcome != "" {
				return false, invalid
			}
			terminal = true
			release = !binding.Issued && !binding.ControlCleanupFailed
			if release {
				value["cleanup_confirmed"] = json.RawMessage("true")
			}
			state, audit = "failed", "hardware-stopped"
			if req.Cancelled {
				state = "cancelled"
			}
			if binding.Issued {
				if outcome == "issued" && !binding.ControlCleanupFailed && before.rejectedPowerPress(action, req.Error) {
					release, outcome = true, "not-issued"
					message = "电源键仍在执行上一次操作，请等按键释放后再试。"
					value["cleanup_confirmed"] = json.RawMessage("true")
					break
				}
				acknowledged := outcome == "acknowledged" && before.Acknowledged
				outcome, message = "unknown", "board control outcome unknown; inspect the original task and board before another action"
				if binding.SlotControl != nil && !binding.SlotControl.ControlOnly && before.Acknowledged {
					message = "控制器已确认请求，但尚未核实 USB 与原串口的板卡身份，请查看原任务和读取回执"
					if req.Entered && acknowledged && !binding.ControlCleanupFailed {
						stopped, err := stoppedSlotIdentification(ctx, tx, req.TaskID, binding.SlotEvidence)
						if err != nil {
							return false, err
						}
						if stopped {
							release, outcome = true, "acknowledged"
							value["cleanup_confirmed"] = json.RawMessage("true")
						}
					}
				}
				if binding.Download != nil && binding.Download.Stopped && !binding.ControlCleanupFailed && before.Acknowledged {
					release = true
					outcome = stoppedControlDownloadOutcome(*binding.Download)
					value["cleanup_confirmed"] = json.RawMessage(`true`)
					message = "download controller acknowledged; USB observation did not complete"
					// Keep the collector's reason so a caller can tell a held,
					// ambiguous or vanished target from a missing device.
					if reason := boundedControlError(req.Error, 400); reason != "" {
						message += ": " + reason
						value["download_error"], _ = json.Marshal(reason)
					}
					var observation string
					if json.Unmarshal(value["download_observation"], &observation) == nil {
						switch observation {
						case downloadOriginalADB:
							message = "控制器已确认请求，等待结束时原 ADB USB 仍保持同一次枚举。请检查板卡控制线和下载模式。"
						case downloadNoMatch:
							message = "控制器已确认请求，但在等待时间内未发现匹配的 USB 下载设备。请检查刷机 USB 接线。"
						}
					}
				}
			} else {
				message = controlPreflightError(ctx, tx, req, binding.SlotControl)
			}
		default:
			return false, invalid
		}
		if req.Result != nil {
			var received map[string]json.RawMessage
			if err := json.Unmarshal(req.Result, &received); err != nil {
				return false, invalid
			}
			for key, field := range received {
				value[key] = field
			}
		}
		if state == "completed" && binding.ResolveDownload {
			after.Control.Observation = "usb-identity-verified"
			value["control"], err = json.Marshal(after.Control)
			if err != nil {
				return false, err
			}
		}
		value["_task_outcome"] = json.RawMessage(strconv.Quote(outcome))
		encoded, err := json.Marshal(value)
		if err != nil {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE tasks SET state=?,result=?,updated=?,error=? WHERE id=?",
			state, string(encoded), now, message, req.TaskID); err != nil {
			return false, err
		}
		if audit != "" && serial != "" {
			if err := boardLeaseEvent(ctx, tx, boardLeaseRequest{Serial: serial, Actor: actor}, now, audit, action); err != nil {
				return false, err
			}
		}
		if terminal {
			if err := finishBoardHolds(ctx, tx, req.TaskID, now, release); err != nil {
				return false, err
			}
		}
		return true, nil
	})
}

// boundedControlError returns a single-line, bounded copy of a collector
// failure for the hardware task receipt.
func boundedControlError(text string, limit int) string {
	text = strings.Join(strings.FieldsFunc(text, func(r rune) bool {
		return unicode.IsControl(r) || r == '\u2028' || r == '\u2029'
	}), " ")
	text = strings.TrimSpace(text)
	if runes := []rune(text); len(runes) > limit {
		text = string(runes[:limit]) + "…"
	}
	return text
}

var controlPreflightMessages = map[string]string{
	"BMC control preflight failed; no control request sent":             "BMC 控制器预检未通过，未发出控制请求。",
	"BMC board mapping changed; no control request sent":                "BMC 槽位映射已变化，未发出控制请求。",
	"BMC observation failed":                                            "BMC 状态读取失败，未发出控制请求。",
	"Redfish control preflight failed; no control request sent":         "Redfish 控制器预检未通过，未发出控制请求。",
	"Redfish system or chassis mapping changed":                         "Redfish 系统或机箱映射已变化，未发出控制请求。",
	"external control driver preflight failed; no control request sent": "外部控制器预检未通过，未发出控制请求。",
}

func controlPreflightError(ctx context.Context, tx *sql.Tx, req boardTransition, slot *slotControlAdmission) string {
	if req.Cancelled {
		return "任务已取消，未向控制器发出指令。"
	}
	// The slot is owner-only. A task reference in its error must name an
	// actual control on the prior board, never an arbitrary ID from text.
	reason, tail, found := strings.Cut(req.Error, "（阻塞任务：")
	suffix := ""
	if found && slot != nil && slot.PriorSerial != "" {
		id, closed := strings.CutSuffix(tail, "）")
		if closed && taskReceiptID.MatchString(id) && id != req.TaskID {
			var kind string
			err := tx.QueryRowContext(ctx, "SELECT t.kind FROM tasks t JOIN "+boardSingleTarget+
				" WHERE t.id=? AND t.state='running' AND x.serial=?", id, slot.PriorSerial).Scan(&kind)
			if err == nil && controlTaskKind(kind) {
				suffix = "（阻塞任务：" + id + "）"
			}
		}
	}
	reason = boundedControlError(reason, 400-utf8.RuneCountInString(suffix))
	if translated, ok := controlPreflightMessages[reason]; ok {
		reason = translated
	}
	if reason == "" {
		reason = "发送前检查未通过，没有向控制器发出请求。请查看任务记录。"
	}
	return reason + suffix
}
