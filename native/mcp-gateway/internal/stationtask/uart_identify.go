package stationtask

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

const uartIdentifyKind = "identify"

// The collector can report a disabled probe or rejected login, never the raw terminal
// response, account or command in an identification failure.
const ProbeDisabled = "probe disabled"
const SerialLoginRefused = "serial login refused"
const SerialLoginConflict = "serial login system mismatch"
const SerialPromptMissing = "serial shell not ready"

func IdentifyError(message string) bool {
	switch message {
	case SerialLoginRefused, SerialLoginConflict, SerialPromptMissing, ProbeDisabled:
		return true
	}
	return false
}

// Share the public explanations with the pending device card. Never copy
// arbitrary registry errors or another actor's task details into inventory.
const (
	IdentityTaskHeld      = "已读取板卡信息，原任务仍占用设备，暂未更新身份。请查看占用任务。"
	IdentityLeaseRecovery = "已读取板卡信息，原设备的执行占用待恢复。请打开已登记的设备，核实原操作停止后恢复执行占用。"
	IdentityInputHeld     = "已读取板卡信息，原设备仍被其他操作者占用。请在原设备页面查看占用者，释放后再识别。"
)

func pendingUARTTaskKind(kind string) bool {
	return kind == uartIdentifyKind || kind == sshOpenTask
}

func validUARTTaskTarget(kind, serial string, hasLease bool) bool {
	if serial == "" {
		return pendingUARTTaskKind(kind) && !hasLease
	}
	return kind == uartIdentifyKind && validRegistrySerial(serial)
}

var invalidUARTIdentify = &QueueFailure{400, "invalid UART identification"}
var staleUARTIdentify = &QueueFailure{409, "UART identification attachment changed"}
var resetSlotEndpoint = regexp.MustCompile(`^[A-Za-z0-9_.%\-]{1,64}:slot-[0-3]$`)

type uartIdentifyAttachment struct {
	Path       string `json:"path"`
	Device     string `json:"device"`
	BootMarker string `json:"boot_marker,omitempty"`
	ResetSlot  string `json:"reset_slot,omitempty"`
}

func (attachment uartIdentifyAttachment) valid() bool {
	return attachment.Path != "" && attachment.Device != "" && validIdentityPath(attachment.Path) &&
		validIdentityPath(attachment.Device) && !strings.ContainsFunc(attachment.Path, unicode.IsControl) &&
		!strings.ContainsFunc(attachment.Device, unicode.IsControl) &&
		(attachment.BootMarker == "" || bootMarkerPattern.MatchString(attachment.BootMarker)) &&
		(attachment.ResetSlot == "" || attachment.BootMarker == "" && desktopDigest.MatchString(attachment.ResetSlot))
}

func (attachment uartIdentifyAttachment) pathResource() string {
	path := sha256.Sum256([]byte(attachment.Path))
	return "probe-uart:" + hex.EncodeToString(path[:])
}

func (attachment uartIdentifyAttachment) resources(serial, connection string) []string {
	resources := []string{"control-uart:" + connection, attachment.pathResource()}
	if attachment.ResetSlot != "" {
		resources = append(resources, "control-slot:"+attachment.ResetSlot)
	}
	if serial != "" {
		resources = append(resources, "board:"+serial)
	}
	return resources
}

func (binding boardTaskBinding) uartIdentifyResources(serial, connection string) []string {
	if binding.Association != nil {
		serial = binding.Association.Serial
	}
	if serial == "" {
		serial = binding.IdentifiedSerial
	}
	return binding.Identify.resources(serial, connection)
}

type uartIdentifyRow struct {
	Actor      string
	Binding    boardTaskBinding
	Kind       string
	Serial     string
	Connection string
	Client     string
	State      string
	Cancelled  bool
	Progress   string
	Result     map[string]json.RawMessage
}

func readUARTIdentify(ctx context.Context, tx *sql.Tx, id string) (uartIdentifyRow, error) {
	var row uartIdentifyRow
	var document string
	var result sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT t.actor,x.serial,x.connection_id,t.client_id,t.kind,t.state,t.cancel_requested,t.progress,t.result,d.document
		FROM tasks t JOIN `+boardSingleTarget+` JOIN flash_details d ON d.task_id=t.id
		WHERE t.id=? AND t.kind IN (?,?)`, id, uartIdentifyKind, sshOpenTask).
		Scan(&row.Actor, &row.Serial, &row.Connection, &row.Client, &row.Kind, &row.State, &row.Cancelled, &row.Progress, &result, &document)
	if errors.Is(err, sql.ErrNoRows) {
		return row, &QueueFailure{404, "task not found"}
	}
	if err != nil {
		return row, err
	}
	if !taskReceiptID.MatchString(row.Connection) || json.Unmarshal([]byte(document), &row.Binding) != nil ||
		!row.Binding.valid(row.Serial, row.Kind) || row.Binding.Identify == nil ||
		!(row.Actor == "web" && !row.Binding.IdentifyMaintainer || row.Binding.IdentifyMaintainer && boardGrantActor.MatchString(row.Actor)) {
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
		resetStep := step.Phase == "sending-slot-reset" || step.Phase == "waiting-slot-boot"
		if step.At <= 0 || step.Endpoint != "" && (!resetStep || !resetSlotEndpoint.MatchString(step.Endpoint)) {
			return progress, false
		}
		switch step.Phase {
		case "checking-probe-settings", "sending-slot-reset", "waiting-slot-boot",
			"acquiring-console", "checking-shell", "sending-probe", "waiting-probe-response",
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

func validateUARTReprobeLease(ctx context.Context, tx *sql.Tx, row uartIdentifyRow, now float64) error {
	if row.Binding.LeaseID == "" {
		return checkControlLease(ctx, tx, row.Serial, row.Actor, row.Client, nil, now)
	}
	lease, expired, err := readBoardLease(ctx, tx, row.Serial, now)
	if err != nil {
		return err
	}
	if expired {
		return &boardLeaseExpiry{deniedBoardLease("lease-recovery")}
	}
	if lease == nil || lease.State != "active" || lease.ID != row.Binding.LeaseID ||
		lease.Generation != row.Binding.LeaseRevision || lease.Actor != row.Actor || lease.Client != row.Client {
		return deniedBoardLease("stale-lease")
	}
	return nil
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

func bindUARTIdentify(ctx context.Context, tx *sql.Tx, req boardIdentityRequest, now float64) (*boardRegistryRecord, *slotPairingReply, error) {
	id := req.IdentifyTaskID
	row, err := readUARTIdentify(ctx, tx, id)
	if err != nil {
		return nil, nil, err
	}
	binding := row.Binding
	progress, valid := readUARTIdentifyProgress(json.RawMessage(row.Progress))
	if row.Kind == sshOpenTask {
		progress, valid = readTerminalOpenProgress(json.RawMessage(row.Progress), row.Kind, "")
	}
	if row.State != "running" || row.Cancelled || !binding.Issued || binding.IdentifiedSerial != "" ||
		journalOutcome(row.Result) != "issued" || req.ConnectionID == nil || row.Connection != *req.ConnectionID ||
		binding.Identify.Path != req.Path || binding.Identify.Device != req.Device ||
		!valid || progress.Phase != "applying-probe-result" || !completeUARTFrame(progress) {
		return nil, nil, staleUARTIdentify
	}
	if binding.provisionsBootMarker() && !bootMarkerMatchesIdentity(row, req.Info) {
		return nil, nil, staleUARTIdentify
	}
	if (binding.Association == nil) != (req.ConflictResolution == nil) {
		return nil, nil, staleUARTAssociation
	}
	if err := requireFlashTaskHolds(ctx, tx, id, "active", binding.uartIdentifyResources(row.Serial, row.Connection), staleUARTIdentify); err != nil {
		return nil, nil, err
	}
	// A console that was paired without a board serial closes that pairing
	// only on its first identification, and only while the paired target is
	// still the current generation on the same interface.
	var pair *pendingSlotPair
	if row.Serial == "" {
		if pair, err = readPendingSlotPairing(ctx, tx, row.Connection, req.Path); err != nil {
			return nil, nil, err
		}
	}
	if row.Serial == "" {
		if err := validateUnboundUART(ctx, tx, row.Connection, id); err != nil {
			return nil, nil, err
		}
		if binding.Association != nil {
			offer, err := verifyUARTAssociation(ctx, tx, binding.Association, *binding.Identify, row.Connection, row.Client, now)
			if err != nil {
				return nil, nil, err
			}
			if offer.Serial != req.Serial || offer.Conflict != req.ConflictResolution.DetectedAt ||
				binding.Association.Reason != req.ConflictResolution.Reason {
				return nil, nil, staleUARTAssociation
			}
			if err := checkBoardHoldsExcept(ctx, tx, req.Serial, id, row.Connection); err != nil {
				return nil, nil, err
			}
		} else {
			var conflict bool
			if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM identity_conflicts WHERE serial=?)", req.Serial).
				Scan(&conflict); err != nil {
				return nil, nil, err
			}
			if conflict {
				return nil, nil, staleUARTIdentify
			}
			if err := boardLeaseIdle(ctx, tx, req.Serial); err != nil {
				return nil, nil, err
			}
		}
		if err := checkLinkPaths(ctx, tx, req.Serial, linkMaintenance); err != nil {
			return nil, nil, err
		}
		if err := checkControlLease(ctx, tx, req.Serial, row.Actor, "", nil, now); err != nil {
			return nil, nil, err
		}
	} else {
		if row.Serial != req.Serial {
			return nil, nil, staleUARTIdentify
		}
		if err := boardValidateTarget(ctx, tx, row.Serial, row.Connection); err != nil {
			return nil, nil, err
		}
		if err := validateUARTReprobeLease(ctx, tx, row, now); err != nil {
			return nil, nil, err
		}
		// The existing connection already owns its history and artifacts.
		req.ConnectionID = nil
	}
	record, err := upsertBoardIdentity(ctx, tx, req, now)
	if err != nil {
		return nil, nil, err
	}
	binding.IdentifiedSerial = req.Serial
	if err := saveUARTIdentifyBinding(ctx, tx, id, binding); err != nil {
		return nil, nil, err
	}
	if row.Serial == "" {
		if _, err := tx.ExecContext(ctx, "INSERT INTO task_board_targets(task_id,serial) VALUES(?,?)", id, req.Serial); err != nil {
			return nil, nil, err
		}
		if binding.Association == nil {
			if _, err := tx.ExecContext(ctx, "INSERT INTO flash_resource_holds VALUES(?,?,'active',?)", "board:"+req.Serial, id, now); err != nil {
				return nil, nil, err
			}
		}
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO events(serial,ts,actor,action,detail) VALUES(?,?,?,'identified',?)",
		req.Serial, now, row.Actor, req.Path); err != nil {
		return nil, nil, err
	}
	var pairing *slotPairingReply
	if pair != nil {
		if err := closeSlotPairing(ctx, tx, *pair, row.Actor, req.Serial, row.Connection, req.Path, now); err != nil {
			return nil, nil, err
		}
		pairing = &pair.reply
	}
	if binding.provisionsBootMarker() {
		if err := writeBootMarkerAudit(ctx, tx, req.Serial, now); err != nil {
			return nil, nil, err
		}
	}
	var facts map[string]json.RawMessage
	if err := json.Unmarshal(req.Info, &facts); err != nil {
		return nil, nil, err
	}
	result := row.Result
	for _, key := range []string{"hostname", "ips", "sshd", "os_id", "identity_status", "serial_source"} {
		if value, ok := facts[key]; ok {
			result[key] = value
		}
	}
	result["serial"] = json.RawMessage(strconv.Quote(req.Serial))
	result["device_key"] = json.RawMessage(strconv.Quote(record.Label))
	if pairing != nil {
		// Any identification that closes a pairing needs the slot saved by the
		// collector right after this transaction. A pending serial-login task
		// (ssh-connect) has no uartIdentifyKind receipt, so this marker is the
		// only place its slot save outcome can be recorded.
		result["slot_binding"], _ = json.Marshal(map[string]string{"state": slotBindingPending})
	}
	if row.Kind == uartIdentifyKind {
		result["ok"], result["cleanup_confirmed"] = json.RawMessage("true"), json.RawMessage("true")
		result["_task_outcome"] = json.RawMessage(`"observed"`)
	}
	if err := updateUARTIdentifyResult(ctx, tx, id, row.State, "", result, now); err != nil {
		return nil, nil, err
	}
	return record, pairing, nil
}

// pendingSlotPair is one current pair-only record for a console.
type pendingSlotPair struct {
	reply      slotPairingReply
	targetID   string
	generation string
	seen       float64
}

// slotPairingLink is the uart_link shape a pair-only identification writes.
type slotPairingLink struct {
	State            string            `json:"state"`
	Connection       string            `json:"connection_id"`
	ByPath           string            `json:"by_path"`
	TargetGeneration string            `json:"target_generation"`
	Seen             float64           `json:"seen"`
	SlotDigest       string            `json:"slot_digest"`
	Controller       string            `json:"controller"`
	SlotNumber       int               `json:"slot_number"`
	Origin           string            `json:"origin"`
	SlotKey          string            `json:"slot_key"`
	Name             string            `json:"name"`
	Area             string            `json:"area"`
	Entities         *slotPairEntities `json:"entities"`
}

// readPendingSlotPairing returns the pair-only record on the current flash
// target generation of this console, if any. A target that re-enumerated has
// a new generation and a fresh document, so its old pairing is not returned.
func readPendingSlotPairing(ctx context.Context, tx *sql.Tx, connection, path string) (*pendingSlotPair, error) {
	// A registry that has never stored a flash target still has the reduced
	// fixture table; production always has generation and document.
	columns, err := tx.QueryContext(ctx, "PRAGMA table_info(flash_targets)")
	if err != nil {
		return nil, err
	}
	hasDocument, hasGeneration, hasPresent := false, false, false
	for columns.Next() {
		var index int
		var name, kind string
		var notNull int
		var defaultValue sql.NullString
		var primaryKey int
		if err := columns.Scan(&index, &name, &kind, &notNull, &defaultValue, &primaryKey); err != nil {
			columns.Close()
			return nil, err
		}
		switch name {
		case "document":
			hasDocument = true
		case "generation":
			hasGeneration = true
		case "present":
			hasPresent = true
		}
	}
	if err := columns.Close(); err != nil {
		return nil, err
	}
	if !hasDocument || !hasGeneration || !hasPresent {
		return nil, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT f.id,f.generation,f.document FROM flash_targets f
		WHERE f.present=1 AND (f.serial IS NULL OR f.serial='')
		AND json_extract(f.document,'$.uart_link.state')='paired'
		AND json_extract(f.document,'$.uart_link.connection_id')=?`, connection)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var found []pendingSlotPair
	for rows.Next() {
		var id, generation, document string
		if err := rows.Scan(&id, &generation, &document); err != nil {
			return nil, err
		}
		var link slotPairingLink
		var documentFields struct {
			UARTLink json.RawMessage `json:"uart_link"`
		}
		if json.Unmarshal([]byte(document), &documentFields) != nil ||
			json.Unmarshal(documentFields.UARTLink, &link) != nil || link.State != "paired" ||
			link.TargetGeneration != generation || link.Connection != connection || link.ByPath != path ||
			!desktopDigest.MatchString(link.SlotDigest) {
			continue
		}
		found = append(found, pendingSlotPair{targetID: id, generation: generation, seen: link.Seen,
			reply: slotPairingReply{SlotDigest: link.SlotDigest, Origin: link.Origin, SlotKey: link.SlotKey,
				Controller: link.Controller, SlotNumber: link.SlotNumber, ByPath: link.ByPath,
				Name: link.Name, Area: link.Area, Entities: link.Entities}})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// The same console can hold a pairing for the board it was moved to. A
	// new pairing clears the old record, but a record written before that
	// cleanup must not make the binding ambiguous: the newest one wins. Only
	// two records with the same timestamp are truly indistinguishable.
	var chosen *pendingSlotPair
	for index := range found {
		if chosen == nil || found[index].seen > chosen.seen {
			chosen = &found[index]
		} else if found[index].seen == chosen.seen {
			return nil, controlDownloadStale
		}
	}
	return chosen, nil
}

// closeSlotPairing turns the pair-only record into a linked one now that the
// console's board serial is known. The slot is saved by the collector after
// this transaction; the pairing reply names it.
func closeSlotPairing(ctx context.Context, tx *sql.Tx, pair pendingSlotPair, actor, serial, connection, path string, now float64) error {
	link := map[string]any{"state": "linked", "serial": serial, "connection_id": connection,
		"by_path": path, "seen": now, "slot_digest": pair.reply.SlotDigest,
		"controller": pair.reply.Controller, "slot_number": pair.reply.SlotNumber}
	if pair.reply.Origin != "" || pair.reply.SlotKey != "" {
		link["origin"], link["slot_key"] = pair.reply.Origin, pair.reply.SlotKey
		link["name"], link["area"] = pair.reply.Name, pair.reply.Area
	}
	if pair.reply.Entities != nil {
		link["entities"] = pair.reply.Entities
	}
	encoded, err := json.Marshal(link)
	if err != nil {
		return err
	}
	updated, err := tx.ExecContext(ctx, `UPDATE flash_targets SET document=json_set(document,'$.uart_link',json(?)),seen=?
		WHERE id=? AND generation=? AND present=1`, string(encoded), now, pair.targetID, pair.generation)
	if err != nil {
		return err
	}
	if count, err := updated.RowsAffected(); err != nil || count != 1 {
		if err != nil {
			return err
		}
		return controlDownloadStale
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO events(serial,ts,actor,action,detail) VALUES(?,?,?,'identified-usb-link',?)",
		serial, now, actor, path)
	return err
}

func changeUARTIdentify(ctx context.Context, db *sql.Conn, req boardTransition) (bool, error) {
	if !taskReceiptID.MatchString(req.TaskID) || req.Control || req.ShellCase || req.TerminalOpen || req.SerialRescue || req.ArtifactID != "" ||
		req.Proof != nil && req.Event != "issue" || req.Outcome != "" ||
		req.Result != nil && req.Event != "complete" && req.Event != "association-offer" && req.Event != "identity-blocked" &&
			req.Event != "boot-marker-observed" && req.Event != "boot-marker-refused" && req.Event != "slot-binding" ||
		req.Error != "" && (req.Event != "fail" || !IdentifyError(req.Error)) ||
		req.Event != "fail" && (req.Cancelled || req.Entered) || (req.Event == "update") != (req.Progress != nil) {
		return false, invalidUARTIdentify
	}
	return boardTransaction(ctx, db, func(tx *sql.Tx) (bool, error) {
		row, err := readUARTIdentify(ctx, tx, req.TaskID)
		if err != nil {
			return false, err
		}
		if row.Kind != uartIdentifyKind && !(row.Kind == sshOpenTask && req.Event == "slot-binding") {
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
			expectedPhase := "checking-probe-settings"
			if binding.provisionsBootMarker() {
				expectedPhase = "sending-probe"
				if err := validateBootMarkerBoard(ctx, tx, row.Serial, binding.Identify.BootMarker); err != nil {
					return false, err
				}
			}
			if binding.Issued || outcome != "not-issued" || progress.Phase != expectedPhase {
				return false, &QueueFailure{409, "task changed before dispatch"}
			}
			if row.Serial == "" {
				if req.Proof != nil {
					return false, invalidUARTIdentify
				}
				if err := validateUnboundUART(ctx, tx, row.Connection, req.TaskID); err != nil {
					return false, err
				}
				if binding.Association != nil {
					if _, err := verifyUARTAssociation(ctx, tx, binding.Association, *binding.Identify, row.Connection, row.Client, now); err != nil {
						return false, err
					}
					if err := checkControlLease(ctx, tx, binding.Association.Serial, row.Actor, row.Client, nil, now); err != nil {
						return false, err
					}
				}
			} else {
				if req.Proof == nil && binding.LeaseID != "" || req.Proof != nil &&
					(req.Proof.ID != binding.LeaseID || req.Proof.Generation != binding.LeaseRevision) {
					return false, deniedBoardLease("stale-lease")
				}
				if err := boardValidateTarget(ctx, tx, row.Serial, row.Connection); err != nil {
					return false, err
				}
				if err := checkLinkPaths(ctx, tx, row.Serial, "serial"); err != nil {
					return false, err
				}
				if err := checkControlLease(ctx, tx, row.Serial, row.Actor, row.Client, req.Proof, now); err != nil {
					return false, err
				}
			}
			if err := requireFlashTaskHolds(ctx, tx, req.TaskID, "active", binding.uartIdentifyResources(row.Serial, row.Connection), staleUARTIdentify); err != nil {
				return false, err
			}
			binding.Issued = true
			if err := saveUARTIdentifyBinding(ctx, tx, req.TaskID, binding); err != nil {
				return false, err
			}
			outcome, row.Result["cleanup_confirmed"] = "issued", json.RawMessage("false")
		case "update":
			progress, valid := readUARTIdentifyProgress(req.Progress)
			beforeIssue := progress.Phase == "checking-probe-settings"
			if binding.provisionsBootMarker() {
				switch progress.Phase {
				case "acquiring-console", "checking-shell", "sending-probe":
					beforeIssue = true
				}
			}
			resetPhase := progress.Phase == "sending-slot-reset" || progress.Phase == "waiting-slot-boot"
			if !valid || !binding.Issued && !beforeIssue || resetPhase && binding.Identify.ResetSlot == "" {
				return false, invalidUARTIdentify
			}
			_, err := tx.ExecContext(ctx, "UPDATE tasks SET progress=?,updated=? WHERE id=?", string(req.Progress), now, req.TaskID)
			return err == nil, err
		case "boot-marker-observed", "boot-marker-refused":
			outcome, err = recordBootMarkerReceipt(ctx, tx, row, req, progress)
			if err != nil {
				return false, err
			}
		case "mismatch":
			if binding.provisionsBootMarker() || row.Serial == "" || row.Cancelled || !binding.Issued || outcome != "issued" ||
				progress.Phase != "applying-probe-result" || !completeUARTFrame(progress) {
				return false, staleUARTIdentify
			}
			outcome = "observed"
			row.Result["code"] = json.RawMessage(`"identity-mismatch"`)
			row.Result["cleanup_confirmed"] = json.RawMessage("true")
		case "identity-blocked":
			var detail map[string]string
			if binding.provisionsBootMarker() || !binding.Issued || outcome != "issued" ||
				progress.Phase != "applying-probe-result" || !completeUARTFrame(progress) ||
				json.Unmarshal(req.Result, &detail) != nil || len(detail) != 1 {
				return false, staleUARTIdentify
			}
			switch {
			case taskReceiptID.MatchString(detail["blocking_task_id"]) && detail["blocking_task_id"] != req.TaskID:
				row.Result["blocking_task_id"] = json.RawMessage(strconv.Quote(detail["blocking_task_id"]))
				row.Result["code"] = json.RawMessage(`"board-identity-blocked"`)
			case detail["lease_block"] == "lease-recovery":
				row.Result["code"] = json.RawMessage(`"board-identity-lease-recovery"`)
			case detail["lease_block"] == "input-owned":
				row.Result["code"] = json.RawMessage(`"board-identity-input-owned"`)
			default:
				return false, staleUARTIdentify
			}
			row.Result["cleanup_confirmed"] = json.RawMessage("true")
			outcome = "observed"
		case "association-offer":
			if binding.provisionsBootMarker() || row.Serial != "" || row.Cancelled || binding.Association != nil || !binding.Issued || outcome != "issued" ||
				progress.Phase != "applying-probe-result" || !completeUARTFrame(progress) {
				return false, staleUARTAssociation
			}
			if err := validateUnboundUART(ctx, tx, row.Connection, req.TaskID); err != nil {
				return false, err
			}
			if err := requireFlashTaskHolds(ctx, tx, req.TaskID, "active",
				binding.uartIdentifyResources(row.Serial, row.Connection), staleUARTAssociation); err != nil {
				return false, err
			}
			offer, err := decodeUARTAssociationOffer(req.Result, row.Connection, now)
			if err != nil {
				return false, err
			}
			binding.AssociationSnapshot, err = currentUARTAssociationArchive(ctx, tx, offer)
			if err != nil {
				return false, err
			}
			if err := saveUARTIdentifyBinding(ctx, tx, req.TaskID, binding); err != nil {
				return false, err
			}
			row.Result["identity_confirmation"], err = json.Marshal(offer)
			if err != nil {
				return false, err
			}
			row.Result["code"] = json.RawMessage(`"identity-confirmation-required"`)
			row.Result["cleanup_confirmed"] = json.RawMessage("true")
			outcome = "observed"
		case "slot-binding":
			// The collector saves the Home Assistant slot right after this
			// identification and records the result once. A serial-login
			// (ssh-connect) task keeps _task_outcome=issued until its session
			// opens, so the binding itself (IdentifiedSerial) proves the save.
			// The collector sends the receipt under "slot_binding" because the
			// same document becomes the task result; older tests sent it bare.
			payload := req.Result
			var nested struct {
				SlotBinding json.RawMessage `json:"slot_binding"`
			}
			if json.Unmarshal(req.Result, &nested) == nil && len(nested.SlotBinding) != 0 {
				payload = nested.SlotBinding
			}
			var receipt slotBindingRecord
			if binding.IdentifiedSerial == "" || outcome != "observed" && outcome != "issued" || row.Cancelled ||
				json.Unmarshal(payload, &receipt) != nil || !receipt.valid() {
				return false, staleUARTIdentify
			}
			bound, valid := progress, true
			if row.Kind == sshOpenTask {
				bound, valid = readTerminalOpenProgress(json.RawMessage(row.Progress), row.Kind, binding.IdentifiedSerial)
			} else {
				bound, valid = readUARTIdentifyProgress(json.RawMessage(row.Progress))
			}
			if !valid || bound.Phase != "applying-probe-result" || !completeUARTFrame(bound) {
				return false, staleUARTIdentify
			}
			var pending struct {
				State string `json:"state"`
			}
			if json.Unmarshal(row.Result["slot_binding"], &pending) != nil || pending.State != slotBindingPending {
				return false, staleUARTIdentify
			}
			encoded, err := json.Marshal(receipt)
			if err != nil {
				return false, err
			}
			row.Result["slot_binding"] = json.RawMessage(encoded)
		case "complete":
			if progress.Phase != "probe-finished" || !binding.Issued || !completeUARTFrame(progress) {
				return false, staleUARTIdentify
			}
			if binding.IdentifiedSerial == "" {
				var metadata map[string]json.RawMessage
				if binding.provisionsBootMarker() || row.Serial != "" || binding.Association != nil || outcome != "issued" ||
					json.Unmarshal(req.Result, &metadata) != nil ||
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
				progress.Phase == "checking-shell" || progress.Phase == "waiting-slot-boot" ||
				completeUARTFrame(progress) ||
				binding.IdentifiedSerial != ""
			if binding.provisionsBootMarker() {
				clean = !binding.Issued || binding.IdentifiedSerial != "" || row.Result["boot_marker_refusal"] != nil
			}
			decision, err := decide(rowState)
			if err != nil {
				return false, err
			}
			after, outcome, finished = decision.State, decision.Outcome, true
			if binding.IdentifiedSerial != "" {
				outcome = "observed"
			}
			message = "识别设备失败，请核对原串口连接和执行步骤"
			if !rowState.Cancelled && !binding.Issued && progress.Phase == "checking-probe-settings" && req.Error == ProbeDisabled {
				row.Result["code"] = json.RawMessage(`"probe-disabled"`)
				message = "此串口已禁用设备识别。请在「设备 → 探测设置」选择内置 Linux 探测或自定义命令，保存后再识别。"
			}
			if !rowState.Cancelled && progress.Phase == "checking-shell" && req.Error == SerialLoginRefused {
				row.Result["code"] = json.RawMessage(`"serial-login-refused"`)
				message = "板卡拒绝串口登录。请在「设备 → 探测设置」核对账号来源或选择本次登录系统，也可手动登录后再识别。"
			}
			if !rowState.Cancelled && progress.Phase == "checking-shell" && req.Error == SerialLoginConflict {
				row.Result["code"] = json.RawMessage(`"serial-login-os-mismatch"`)
				message = "本次选择与串口显示的系统不一致，未发送账号。请核对系统或手动登录后再识别。"
			}
			if !rowState.Cancelled && progress.Phase == "checking-shell" && req.Error == SerialPromptMissing {
				row.Result["code"] = json.RawMessage(`"serial-prompt-missing"`)
				message = "未看到登录或 Shell 提示符。请核对串口输出，看到空闲提示符后再识别。"
			}
			if progress.Phase == "sending-slot-reset" {
				message = "未收到串口控制器的复位确认，请核对原任务和板卡状态"
			}
			if progress.Phase == "waiting-slot-boot" {
				message = "串口控制器已确认复位，但原串口未收到系统启动输出"
			}
			if !clean && progress.Phase == "waiting-probe-response" {
				message = "未收到完整的识别结果，串口仍被保留。请核实原操作已停止，再在任务详情中确认停止并释放串口。"
			}
			if !clean && progress.Phase == "sending-probe" {
				message = "识别命令传输未确认，串口仍被保留。请核实原操作已停止，再在任务详情中确认停止并释放串口。"
			}
			if string(row.Result["code"]) == `"identity-mismatch"` {
				outcome = "observed"
				message = "当前串口未核实为已登记板卡，请核对接线后重新识别"
			}
			if string(row.Result["code"]) == `"identity-confirmation-required"` {
				outcome = "observed"
				message = "该序列号已确认不唯一，请核实后确认关联原档案"
			}
			switch string(row.Result["code"]) {
			case `"board-identity-blocked"`:
				message = IdentityTaskHeld
			case `"board-identity-lease-recovery"`:
				message = IdentityLeaseRecovery
			case `"board-identity-input-owned"`:
				message = IdentityInputHeld
			}
			if binding.provisionsBootMarker() {
				if row.Result["boot_marker_refusal"] != nil {
					message = "原串口确认未写入 /boot 标记"
				} else if binding.Issued && !clean {
					message = "无法确认原串口 /boot 标记写入或设备身份，请核对后恢复"
				}
			}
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
