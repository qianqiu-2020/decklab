package stationtask

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Batch identification ("批量识别") resets the boards of one ESPHome
// controller slot by slot and identifies each one by the unique new USB
// enumeration after the acknowledgement, the EEPROM serial its child reader
// verified, and the one UART that echoed the link token.
//
// It runs in two passes. Pass 1 ("probe") records only evidence in the task
// document; it writes no identity, connection or port interval. The commit
// step marks serials that occur twice in the batch as identity conflicts.
// Pass 2 ("bind") binds each remaining slot in its own transaction, after the
// collector confirms the echo console is still live.
//
// Rollback to v1.19.184: that release recovers only task kinds it knows and
// counts every flash_resource_holds row of a task. The batch therefore keeps
// the tasks row as a pending slot identification (controlDownloadKind,
// serial "", slot_control set, one task_targets row whose connection_id is
// the task ID). While it works on a slot it holds exactly the resources of
// that slot_control: control-uart:<task ID>, control-slot:<digest> and
// board:<prior serial>. The control-uart name never matches a real UART; it is
// only there so the older recovery sees the hold set it expects. The batch
// state itself lives in the document's identify_batch field, which older
// releases ignore. The exclusive enumeration lock is in its own table.
// cleanup_confirmed is false exactly while slot holds exist, so an older
// release either releases nothing or offers its manual recovery for them.

const identifyBatchKind = "identify-batch"
const identifyBatchMarker = "native-identify-batch-v1"

const (
	maxBatchReceiptBytes   = 2 << 10
	maxBatchDiagnosisBytes = 4 << 10
	maxBatchResultBytes    = 48 << 10
	maxBatchProgressBytes  = 4 << 10
	maxBatchSlots          = 4
)

var identifyBatchInvalid = &QueueFailure{400, "invalid identification batch request"}
var identifyBatchStale = &QueueFailure{409, "identification batch or slot state changed"}
var identifyBatchCancelled = &QueueFailure{409, "task cancelled"}

type identifyBatchSlotPlan struct {
	Slot        int    `json:"slot"`
	SlotDigest  string `json:"slot_digest"`
	PriorSerial string `json:"prior_serial,omitempty"`
}

// identifyBatchCurrent is the slot that pass 1 is working on.
type identifyBatchCurrent struct {
	Slot           int                       `json:"slot"`
	StartedAt      float64                   `json:"started_at"`
	Baseline       []flashTarget             `json:"baseline"`
	Controller     string                    `json:"controller_result,omitempty"`
	IssuedAt       float64                   `json:"issued_at,omitempty"`
	AcknowledgedAt float64                   `json:"acknowledged_at,omitempty"`
	Reader         string                    `json:"reader,omitempty"`
	USB            *controlDownloadCandidate `json:"usb,omitempty"`
	Serial         string                    `json:"serial,omitempty"`
	Echo           string                    `json:"echo_connection_id,omitempty"`
	EchoAt         float64                   `json:"echo_at,omitempty"`
}

// identifyBatchEvidence is what pass 1 proved for one slot.
type identifyBatchEvidence struct {
	Slot   int                       `json:"slot"`
	Reader string                    `json:"reader"`
	Serial string                    `json:"serial"`
	Echo   string                    `json:"echo_connection_id"`
	USB    *controlDownloadCandidate `json:"usb"`
}

type identifyBatchState struct {
	Marker     string                  `json:"marker"`
	Controller string                  `json:"controller"`
	Slots      []identifyBatchSlotPlan `json:"slots"`
	AllowAgent bool                    `json:"allow_agent"`
	RestoreOS  bool                    `json:"restore_os"`
	Phase      string                  `json:"phase"`
	Current    *identifyBatchCurrent   `json:"current,omitempty"`
	Evidence   []identifyBatchEvidence `json:"evidence"`
}

func (b *identifyBatchState) valid() bool {
	if b.Marker != identifyBatchMarker || !controlIdentifier.MatchString(b.Controller) ||
		len(b.Slots) == 0 || len(b.Slots) > maxBatchSlots || len(b.Evidence) > len(b.Slots) ||
		b.Phase != "probe" && b.Phase != "bind" || b.Phase == "bind" && b.Current != nil {
		return false
	}
	for index, slot := range b.Slots {
		if slot.Slot < 0 || slot.Slot > 3 || !desktopDigest.MatchString(slot.SlotDigest) ||
			slot.PriorSerial != "" && !validRegistrySerial(slot.PriorSerial) {
			return false
		}
		for _, other := range b.Slots[:index] {
			if other.Slot == slot.Slot || other.SlotDigest == slot.SlotDigest {
				return false
			}
		}
	}
	if current := b.Current; current != nil {
		if b.plan(current.Slot) == nil || current.StartedAt <= 0 || current.Baseline == nil ||
			len(current.Baseline) > maxFlashObservations ||
			current.Reader != "" && !taskReceiptID.MatchString(current.Reader) ||
			current.USB != nil && (current.Reader == "" || !taskReceiptID.MatchString(current.Echo)) {
			return false
		}
	}
	return true
}

func (b *identifyBatchState) plan(slot int) *identifyBatchSlotPlan {
	for index := range b.Slots {
		if b.Slots[index].Slot == slot {
			return &b.Slots[index]
		}
	}
	return nil
}

func (b *identifyBatchState) evidence(slot int) *identifyBatchEvidence {
	for index := range b.Evidence {
		if b.Evidence[index].Slot == slot {
			return &b.Evidence[index]
		}
	}
	return nil
}

type identifyBatchTiming struct {
	StartedAt      float64 `json:"started_at,omitempty"`
	IssuedAt       float64 `json:"issued_at,omitempty"`
	AcknowledgedAt float64 `json:"acknowledged_at,omitempty"`
	EchoAt         float64 `json:"echo_at,omitempty"`
	BoundAt        float64 `json:"bound_at,omitempty"`
	FinishedAt     float64 `json:"finished_at,omitempty"`
}

type identifyBatchRotation struct {
	Checked           bool     `json:"checked"`
	Applied           bool     `json:"applied"`
	PreviousSerial    string   `json:"previous_serial,omitempty"`
	PreviousSource    string   `json:"previous_serial_source,omitempty"`
	BlockedBy         []string `json:"blocked_by,omitempty"`
	ConnectionRetired bool     `json:"connection_retired,omitempty"`
	USBForgotten      int      `json:"usb_targets_forgotten,omitempty"`
}

type identifyBatchUSB struct {
	TargetID   string `json:"target_id"`
	Generation string `json:"target_generation"`
	Endpoint   string `json:"endpoint"`
	Linked     bool   `json:"linked"`
}

type identifyBatchIdentity struct {
	Serial       string `json:"serial"`
	ConnectionID string `json:"connection_id"`
}

// identifyBatchSlotBinding is pending-save after bind-slot and the
// collector's save outcome afterwards (slotBindingRecord).
type identifyBatchSlotBinding struct {
	State    string `json:"state"`
	Reason   string `json:"reason,omitempty"`
	Revision string `json:"revision,omitempty"`
}

// identifyBatchRestore is one bound slot's reset back to its OS after the
// batch (restore_os). It never changes the identification.
type identifyBatchRestore struct {
	Requested    bool    `json:"requested"`
	Result       string  `json:"result"`
	Error        string  `json:"error,omitempty"`
	StartedAt    float64 `json:"started_at,omitempty"`
	FinishedAt   float64 `json:"finished_at,omitempty"`
	Verified     bool    `json:"verified"`
	Verification string  `json:"verification,omitempty"`
	VerifiedAt   float64 `json:"verified_at,omitempty"`
}

func (r identifyBatchRestore) valid(progress bool) bool {
	if len(r.Error) > 512 || strings.ContainsFunc(r.Error, unicode.IsControl) || r.StartedAt < 0 {
		return false
	}
	if r.Verification == "waiting" {
		return progress && r.Result == "reset" && r.Requested && !r.Verified && r.VerifiedAt == 0 && r.FinishedAt == 0
	}
	if r.FinishedAt < r.StartedAt {
		return false
	}
	if r.Verification == "linux" {
		return r.Result == "reset" && r.Requested && r.Verified && r.VerifiedAt > 0 &&
			r.VerifiedAt >= r.StartedAt && r.VerifiedAt <= r.FinishedAt
	}
	if r.Verified || r.VerifiedAt != 0 {
		return false
	}
	switch r.Result {
	case "reset":
		// Old receipts have no verification fields.
		return r.Verification == "" || r.Requested && slices.Contains([]string{"timeout", "uart-changed", "not-watched", "cancelled"}, r.Verification)
	case "failed", "skipped", "cancelled":
		return r.Verification == ""
	}
	return false
}

// identifyBatchReceipt is one slot's archived result. Its JSON, apart from the
// diagnosis object, stays within maxBatchReceiptBytes.
type identifyBatchReceipt struct {
	Slot           int                       `json:"slot"`
	Controller     string                    `json:"controller"`
	Status         string                    `json:"status"`
	Code           string                    `json:"code,omitempty"`
	Message        string                    `json:"message,omitempty"`
	PriorSerial    string                    `json:"prior_serial,omitempty"`
	Serial         string                    `json:"serial,omitempty"`
	Identity       *identifyBatchIdentity    `json:"identity,omitempty"`
	UARTConnection string                    `json:"uart_connection_id,omitempty"`
	Port           string                    `json:"port,omitempty"`
	PortAlias      string                    `json:"port_alias,omitempty"`
	USB            *identifyBatchUSB         `json:"usb,omitempty"`
	IdentityTaskID string                    `json:"identity_task_id,omitempty"`
	BlockedBy      []string                  `json:"blocked_by,omitempty"`
	BlockingTaskID string                    `json:"blocking_task_id,omitempty"`
	Rotation       *identifyBatchRotation    `json:"rotation,omitempty"`
	SlotBinding    *identifyBatchSlotBinding `json:"slot_binding,omitempty"`
	Restore        *identifyBatchRestore     `json:"restore,omitempty"`
	Timing         identifyBatchTiming       `json:"timing"`
	Diagnosis      json.RawMessage           `json:"diagnosis,omitempty"`
}

// A refusal after probing has a slot code, not a wiring failure. Older
// clients fall back to that code only for unknown. Keep the probe checks.
func (r *identifyBatchReceipt) finishProbe(status, code string) {
	r.Status, r.Code = status, code
	if code == "" {
		return
	}
	if d, ok := decodeWiringDiagnosis(r.Diagnosis); ok && d.Code == "ready" {
		d.Code, d.Severity, d.Actions = "unknown", "error", wiringDiagnosisActions["unknown"]
		// The optional snapshot must not prevent a refusal or cancellation
		// from being recorded if the longer fallback exceeds the limit.
		r.Diagnosis = nil
		if raw, err := json.Marshal(d); err == nil && len(raw) <= maxBatchDiagnosisBytes {
			r.Diagnosis = raw
		}
	}
}

type identifyBatchSummary struct {
	Planned  int `json:"planned"`
	Probed   int `json:"probed"`
	Bound    int `json:"bound"`
	Rotated  int `json:"rotated"`
	Mismatch int `json:"mismatch"`
	Skipped  int `json:"skipped"`
	Failed   int `json:"failed"`
	Conflict int `json:"conflict"`
	NotRun   int `json:"not_run"`
}

type identifyBatchResult struct {
	Outcome    string                 `json:"_task_outcome"`
	Cleanup    *bool                  `json:"cleanup_confirmed,omitempty"`
	Operation  string                 `json:"operation"`
	Controller string                 `json:"controller"`
	AllowAgent bool                   `json:"allow_agent"`
	RestoreOS  bool                   `json:"restore_os"`
	Slots      []identifyBatchReceipt `json:"slots"`
	Conflicts  []string               `json:"identity_conflicts,omitempty"`
	Summary    *identifyBatchSummary  `json:"summary,omitempty"`
	// Manual recovery appends its confirmation; keep it when re-encoding.
	Recovery json.RawMessage `json:"recovery_confirmation,omitempty"`
}

func (r *identifyBatchResult) receipt(slot int) *identifyBatchReceipt {
	for index := range r.Slots {
		if r.Slots[index].Slot == slot {
			return &r.Slots[index]
		}
	}
	return nil
}

func (r *identifyBatchResult) summarize(planned int) *identifyBatchSummary {
	summary := &identifyBatchSummary{Planned: planned}
	for _, receipt := range r.Slots {
		switch receipt.Status {
		case "probed":
			summary.Probed++
		case "bound":
			summary.Bound++
		case "rotated":
			summary.Rotated++
		case "mismatch":
			summary.Mismatch++
		case "skipped":
			summary.Skipped++
		case "failed":
			summary.Failed++
		case "conflict":
			summary.Conflict++
		case "not-run":
			summary.NotRun++
		}
	}
	return summary
}

type identifyBatchSlotRequest struct {
	Slot        int    `json:"slot"`
	SlotDigest  string `json:"slot_digest"`
	PriorSerial string `json:"prior_serial"`
}

type identifyBatchRequest struct {
	Action      string                     `json:"action"`
	TaskID      string                     `json:"task_id"`
	Actor       string                     `json:"actor"`
	ClientID    string                     `json:"client_id"`
	RequestID   string                     `json:"request_id"`
	InputDigest string                     `json:"input_digest"`
	Capacity    *workerCapacity            `json:"worker_capacity"`
	Controller  string                     `json:"controller"`
	Slots       []identifyBatchSlotRequest `json:"slots"`
	// AllowAgent defaults to true when omitted: a board new to its slot gets
	// AI access unless the caller explicitly says no.
	AllowAgent *bool `json:"allow_agent"`
	RestoreOS  bool  `json:"restore_os"`

	Slot          int             `json:"slot"`
	Result        string          `json:"controller_result"`
	TargetID      string          `json:"target_id"`
	Generation    string          `json:"target_generation"`
	Status        string          `json:"status"`
	Code          string          `json:"code"`
	Diagnosis     json.RawMessage `json:"diagnosis"`
	SlotSave      json.RawMessage `json:"slot_binding"`
	LiveConsoles  []string        `json:"live_console_ids"`
	Path          string          `json:"path"`
	Device        string          `json:"device"`
	PortAlias     string          `json:"port_alias"`
	Info          json.RawMessage `json:"info"`
	Pending       string          `json:"pending_connection_id"`
	Progress      json.RawMessage `json:"progress"`
	Restore       json.RawMessage `json:"restore"`
	Error         string          `json:"error"`
	CleanupStated *bool           `json:"cleanup_confirmed"`
}

type identifyBatchReply struct {
	TaskID    *string               `json:"task_id,omitempty"`
	Replayed  *bool                 `json:"replayed,omitempty"`
	Proceed   *bool                 `json:"proceed,omitempty"`
	Receipt   *identifyBatchReceipt `json:"receipt,omitempty"`
	Conflicts []string              `json:"identity_conflicts,omitempty"`
	Changed   *bool                 `json:"changed,omitempty"`
}

type identifyBatchTask struct {
	ID, State, Client string
	Cancelled         bool
	Binding           boardTaskBinding
	Batch             *identifyBatchState
	Result            identifyBatchResult
}

func validBatchResultSize(result identifyBatchResult) ([]byte, error) {
	for _, receipt := range result.Slots {
		if len(receipt.Diagnosis) > maxBatchDiagnosisBytes {
			return nil, &QueueFailure{413, "identification batch diagnosis is too large"}
		}
		receipt.Diagnosis = nil
		encoded, err := json.Marshal(receipt)
		if err != nil {
			return nil, err
		}
		if len(encoded) > maxBatchReceiptBytes {
			return nil, &QueueFailure{413, "identification batch slot receipt is too large"}
		}
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	if len(encoded) > maxBatchResultBytes {
		return nil, &QueueFailure{413, "identification batch result is too large"}
	}
	return encoded, nil
}

func validBatchDiagnosis(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return true
	}
	var fields map[string]json.RawMessage
	trimmed := bytes.TrimSpace(raw)
	return len(raw) <= maxBatchDiagnosisBytes && len(trimmed) > 0 && trimmed[0] == '{' &&
		json.Unmarshal(raw, &fields) == nil && fields != nil
}

// validBatchCode keeps receipt codes short machine identifiers.
func validBatchCode(code string) bool {
	return code == "" || len(code) <= 64 && controlIdentifier.MatchString(code)
}

func batchSlotResources(taskID string, plan identifyBatchSlotPlan) []string {
	return slotControlAdmission{SlotDigest: plan.SlotDigest, PriorSerial: plan.PriorSerial}.resources(taskID)
}

func batchSlotControl(controller string, plan identifyBatchSlotPlan) *slotControlAdmission {
	return &slotControlAdmission{SlotDigest: plan.SlotDigest, PriorSerial: plan.PriorSerial,
		Controller: controller, SlotNumber: plan.Slot}
}

func readIdentifyBatch(ctx context.Context, tx *sql.Tx, id string) (identifyBatchTask, error) {
	task := identifyBatchTask{ID: id}
	var document, connection, serial string
	var result sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT t.state,t.client_id,t.cancel_requested,d.document,t.result,x.serial,x.connection_id
		FROM tasks t JOIN `+boardSingleTarget+` JOIN flash_details d ON d.task_id=t.id
		WHERE t.id=? AND t.kind=? AND t.actor='web'`, id, controlDownloadKind).
		Scan(&task.State, &task.Client, &task.Cancelled, &document, &result, &serial, &connection)
	if errors.Is(err, sql.ErrNoRows) {
		return task, &QueueFailure{404, "task not found"}
	}
	if err != nil {
		return task, err
	}
	if json.Unmarshal([]byte(document), &task.Binding) != nil || task.Binding.Batch == nil ||
		!task.Binding.valid(serial, controlDownloadKind) || connection != id {
		return task, &QueueFailure{404, "task not found"}
	}
	task.Batch = task.Binding.Batch
	if result.Valid && json.Unmarshal([]byte(result.String), &task.Result) != nil {
		return task, identifyBatchStale
	}
	return task, nil
}

func readRunningIdentifyBatch(ctx context.Context, tx *sql.Tx, id string, allowCancelled bool) (identifyBatchTask, error) {
	task, err := readIdentifyBatch(ctx, tx, id)
	if err != nil {
		return task, err
	}
	if task.State != "running" {
		return task, identifyBatchStale
	}
	if task.Cancelled && !allowCancelled {
		return task, identifyBatchCancelled
	}
	return task, nil
}

func saveIdentifyBatch(ctx context.Context, tx *sql.Tx, task *identifyBatchTask, now float64) error {
	if !task.Batch.valid() {
		return identifyBatchStale
	}
	task.Binding.Batch = task.Batch
	document, err := json.Marshal(task.Binding)
	if err != nil {
		return err
	}
	result, err := validBatchResultSize(task.Result)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE flash_details SET document=? WHERE task_id=?", string(document), task.ID); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE tasks SET result=?,updated=? WHERE id=?", string(result), now, task.ID)
	return err
}

func identifyBatchAccept(ctx context.Context, db *sql.Conn, req identifyBatchRequest) (identifyBatchReply, error) {
	if req.Actor != "web" {
		return identifyBatchReply{}, &QueueFailure{403, "only the station owner may identify boards in a batch"}
	}
	if req.ClientID == "" || utf8.RuneCountInString(req.ClientID) > 80 || !requestIDPattern.MatchString(req.RequestID) ||
		!desktopDigest.MatchString(req.InputDigest) || !controlIdentifier.MatchString(req.Controller) ||
		len(req.Slots) == 0 || len(req.Slots) > maxBatchSlots || req.Capacity == nil {
		return identifyBatchReply{}, identifyBatchInvalid
	}
	allowAgent := true
	if req.AllowAgent != nil {
		allowAgent = *req.AllowAgent
	}
	batch := &identifyBatchState{Marker: identifyBatchMarker, Controller: req.Controller, AllowAgent: allowAgent,
		RestoreOS: req.RestoreOS, Phase: "probe", Evidence: []identifyBatchEvidence{}}
	for _, slot := range req.Slots {
		batch.Slots = append(batch.Slots, identifyBatchSlotPlan(slot))
	}
	if !batch.valid() {
		return identifyBatchReply{}, identifyBatchInvalid
	}
	return boardTransaction(ctx, db, func(tx *sql.Tx) (identifyBatchReply, error) {
		snapshot := admissionSnapshot{Active: req.Capacity.Active, Limit: req.Capacity.Limit,
			Closing: req.Capacity.Closing, SubmittedDigest: req.InputDigest}
		var savedKind string
		err := tx.QueryRowContext(ctx, boardSavedRequest, req.Actor, req.RequestID).
			Scan(&snapshot.ExistingID, &snapshot.ExistingDigest, &savedKind)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return identifyBatchReply{}, err
		}
		if req.Capacity.Limit < 1 {
			return identifyBatchReply{}, &QueueFailure{400, "invalid worker capacity"}
		}
		plan, err := admit(snapshot)
		if err != nil {
			return identifyBatchReply{}, err
		}
		switch plan.Action {
		case "replay":
			if _, err := readIdentifyBatch(ctx, tx, plan.TaskID); savedKind != controlDownloadKind || err != nil {
				return identifyBatchReply{}, boardRequestConflict()
			}
			replayed := true
			return identifyBatchReply{TaskID: &plan.TaskID, Replayed: &replayed}, nil
		case "conflict":
			return identifyBatchReply{}, boardRequestConflict()
		case "stopping":
			return identifyBatchReply{}, &QueueFailure{503, "collector is stopping"}
		case "busy":
			return identifyBatchReply{}, &QueueFailure{429, "too many active tasks"}
		}
		binding := boardTaskBinding{Attempt: req.RequestID, SlotControl: batchSlotControl(req.Controller, batch.Slots[0]),
			Batch: batch}
		document, err := json.Marshal(binding)
		if err != nil {
			return identifyBatchReply{}, err
		}
		result, err := json.Marshal(identifyBatchResult{Outcome: "not-issued", Operation: identifyBatchKind,
			Controller: req.Controller, AllowAgent: allowAgent, RestoreOS: req.RestoreOS,
			Slots: []identifyBatchReceipt{}})
		if err != nil {
			return identifyBatchReply{}, err
		}
		now := desktopJournalTime()
		for _, statement := range []struct {
			query string
			args  []any
		}{
			{`INSERT INTO tasks (id,kind,actor,client_id,state,progress,result,error,created,updated,cancel_requested)
				VALUES (?,?,'web',?,'queued','{}',?,'',?,?,0)`,
				[]any{plan.TaskID, controlDownloadKind, req.ClientID, string(result), now, now}},
			{"INSERT INTO task_targets (task_id,serial,connection_id) VALUES (?,'',?)", []any{plan.TaskID, plan.TaskID}},
			{"INSERT INTO flash_requests (actor,request_id,input_digest,task_id) VALUES ('web',?,?,?)",
				[]any{req.RequestID, req.InputDigest, plan.TaskID}},
			{"INSERT INTO flash_details (task_id,document,next_event) VALUES (?,?,0)", []any{plan.TaskID, string(document)}},
		} {
			if _, err := tx.ExecContext(ctx, statement.query, statement.args...); err != nil {
				return identifyBatchReply{}, err
			}
		}
		if err := claimUSBEnumeration(ctx, tx, plan.TaskID, "", true, now); err != nil {
			return identifyBatchReply{}, err
		}
		replayed := false
		return identifyBatchReply{TaskID: &plan.TaskID, Replayed: &replayed}, nil
	})
}

// batchBoardBlockers lists why a board cannot be reset or rotated now. It
// ignores this batch's own task and holds.
func batchBoardBlockers(ctx context.Context, tx *sql.Tx, serial, taskID string) ([]string, string, error) {
	var blockers []string
	blocking := ""
	var leased bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM board_input_owners
		WHERE serial=? AND state!='released')`, serial).Scan(&leased); err != nil {
		return nil, "", err
	}
	if leased {
		blockers = append(blockers, "lease")
	}
	if err := boardLeaseIdleExcept(ctx, tx, serial, taskID); err != nil {
		var conflict *resourceTaskConflict
		if !errors.As(err, &conflict) {
			return nil, "", err
		}
		blockers, blocking = append(blockers, "task"), conflict.TaskID
	}
	center, err := boardCenterHold(ctx, tx, serial, "")
	if err != nil {
		return nil, "", err
	}
	if center {
		blockers = append(blockers, "center-allocation")
	}
	return blockers, blocking, nil
}

func identifyBatchPrepare(ctx context.Context, tx *sql.Tx, req identifyBatchRequest, now float64) (identifyBatchReply, error) {
	task, err := readRunningIdentifyBatch(ctx, tx, req.TaskID, false)
	if err != nil {
		return identifyBatchReply{}, err
	}
	batch := task.Batch
	plan := batch.plan(req.Slot)
	if batch.Phase != "probe" || batch.Current != nil || plan == nil || task.Result.receipt(req.Slot) != nil {
		return identifyBatchReply{}, identifyBatchStale
	}
	receipt := identifyBatchReceipt{Slot: plan.Slot, Controller: batch.Controller, PriorSerial: plan.PriorSerial,
		Timing: identifyBatchTiming{StartedAt: now}}
	skip := func(code string, blockers []string, blocking string) (identifyBatchReply, error) {
		receipt.Status, receipt.Code, receipt.BlockedBy, receipt.BlockingTaskID = "skipped", code, blockers, blocking
		receipt.Timing.FinishedAt = now
		task.Result.Slots = append(task.Result.Slots, receipt)
		proceed := false
		return identifyBatchReply{Proceed: &proceed, Receipt: &receipt}, saveIdentifyBatch(ctx, tx, &task, now)
	}
	resources := batchSlotResources(task.ID, *plan)
	for _, resource := range resources {
		var holder string
		err := tx.QueryRowContext(ctx, "SELECT task_id FROM flash_resource_holds WHERE resource=?", resource).Scan(&holder)
		if err == nil {
			return skip("resource-held", []string{"resource"}, holder)
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return identifyBatchReply{}, err
		}
	}
	if plan.PriorSerial != "" {
		var known bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM boards WHERE serial=?
			AND NOT EXISTS(SELECT 1 FROM identity_conflicts WHERE serial=?))`,
			plan.PriorSerial, plan.PriorSerial).Scan(&known); err != nil {
			return identifyBatchReply{}, err
		}
		if !known {
			return skip("prior-board-changed", nil, "")
		}
		blockers, blocking, err := batchBoardBlockers(ctx, tx, plan.PriorSerial, task.ID)
		if err != nil {
			return identifyBatchReply{}, err
		}
		if len(blockers) != 0 {
			return skip("prior-board-busy", blockers, blocking)
		}
	}
	baseline, err := controlDownloadBaseline(ctx, tx, "", nil)
	if err != nil {
		return identifyBatchReply{}, err
	}
	for _, resource := range resources {
		if _, err := tx.ExecContext(ctx, "INSERT INTO flash_resource_holds VALUES (?,?,'active',?)", resource, task.ID, now); err != nil {
			return identifyBatchReply{}, err
		}
	}
	batch.Current = &identifyBatchCurrent{Slot: plan.Slot, StartedAt: now, Baseline: baseline}
	task.Binding.SlotControl = batchSlotControl(batch.Controller, *plan)
	// Before the first command of the batch, cleanup_confirmed stays absent:
	// startup recovery of this and older releases then releases the slot
	// holds. After any command it is false, so the holds wait for recovery.
	// For slots after the first, outcome has advanced past "not-issued", so
	// set false here too: v1.19.184 recovery uses outcome=="not-issued" to
	// decide to release, but this code's recovery looks at Controller=="".
	task.Result.Cleanup = nil
	if task.Result.Outcome != "not-issued" {
		cleanup := false
		task.Result.Cleanup = &cleanup
	}
	proceed := true
	return identifyBatchReply{Proceed: &proceed}, saveIdentifyBatch(ctx, tx, &task, now)
}

func identifyBatchController(ctx context.Context, tx *sql.Tx, req identifyBatchRequest, now float64) error {
	task, err := readRunningIdentifyBatch(ctx, tx, req.TaskID, false)
	if err != nil {
		return err
	}
	current := task.Batch.Current
	order := map[string]int{"not-issued": 0, "issued": 1, "written": 2, "acknowledged": 3}
	next, ok := order[req.Result]
	if current == nil || current.Slot != req.Slot || !ok || current.Reader != "" {
		return identifyBatchStale
	}
	if previous := order[current.Controller]; current.Controller != "" && next < previous {
		return identifyBatchStale
	}
	if current.Controller == req.Result {
		return nil
	}
	current.Controller = req.Result
	if next >= 1 {
		cleanup := false
		task.Result.Cleanup = &cleanup
	}
	if next >= 1 && current.IssuedAt == 0 {
		current.IssuedAt = now
		// Only an enumeration seen after the command can be this board.
		baseline, err := controlDownloadBaseline(ctx, tx, "", nil)
		if err != nil {
			return err
		}
		current.Baseline = baseline
	}
	if req.Result == "acknowledged" {
		current.AcknowledgedAt = now
		task.Result.Outcome = "acknowledged"
	} else if next >= 1 && task.Result.Outcome == "not-issued" {
		task.Result.Outcome = "issued"
	}
	return saveIdentifyBatch(ctx, tx, &task, now)
}

func identifyBatchDiscard(ctx context.Context, tx *sql.Tx, req identifyBatchRequest, now float64) error {
	task, err := readRunningIdentifyBatch(ctx, tx, req.TaskID, false)
	if err != nil {
		return err
	}
	current := task.Batch.Current
	if current == nil || current.Slot != req.Slot || current.Reader != "" || current.AcknowledgedAt == 0 ||
		!taskReceiptID.MatchString(req.TargetID) || !taskReceiptID.MatchString(req.Generation) {
		return identifyBatchStale
	}
	attachment := flashTarget{TargetID: req.TargetID, Generation: req.Generation}
	if slices.Contains(current.Baseline, attachment) {
		return nil
	}
	if len(current.Baseline) >= maxFlashObservations {
		return controlDownloadExhausted
	}
	current.Baseline = append(current.Baseline, attachment)
	return saveIdentifyBatch(ctx, tx, &task, now)
}

// prepareBatchEEPROM admits the batch's own EEPROM child reader. The reader
// must target the one new enumeration seen after the acknowledgement.
func prepareBatchEEPROM(ctx context.Context, tx *sql.Tx, req flashPrepareRequest) error {
	task, err := readRunningIdentifyBatch(ctx, tx, req.ParentTaskID, false)
	if err != nil {
		return err
	}
	current := task.Batch.Current
	if current == nil || current.Reader != "" || current.AcknowledgedAt == 0 || task.Client != req.ClientID ||
		req.RequestID != batchReaderRequest(task.ID, current.Slot) {
		return controlDownloadStale
	}
	baseline := controlDownloadBinding{Ports: []string{}, Baseline: current.Baseline, IssuedAt: current.IssuedAt}
	row, _, err := matchingDownloadTarget(ctx, tx, baseline, true)
	if err != nil {
		return err
	}
	if row == nil || row.ID != req.TargetID || row.Generation != req.Generation {
		return controlDownloadStale
	}
	current.Reader = req.TaskID
	return saveIdentifyBatch(ctx, tx, &task, desktopJournalTime())
}

func batchReaderRequest(taskID string, slot int) string {
	return "identify-usb-" + taskID + "-slot" + string(rune('0'+slot))
}

// finishBatchEEPROM records the verified serial and the one UART that echoed.
// It writes no identity and moves no holds; the reader releases its own.
func finishBatchEEPROM(ctx context.Context, tx *sql.Tx, d flashEEPROMBinding, evidence json.RawMessage, serial string) error {
	task, err := readRunningIdentifyBatch(ctx, tx, d.Parent, true)
	if err != nil {
		return controlDownloadStale
	}
	current := task.Batch.Current
	if current == nil || current.Reader != d.Attempt || current.USB != nil {
		return controlDownloadIdentity
	}
	var link slotUARTObservation
	if json.Unmarshal(evidence, &link) != nil || !taskReceiptID.MatchString(link.Connection) || link.Serial != serial {
		return controlDownloadIdentity
	}
	finalGeneration, fingerprint := d.attachment()
	device, digest, err := flashEEPROMSelector(string(link.Device))
	if err != nil || digest != fingerprint || device.Endpoint != d.Endpoint {
		return controlDownloadStale
	}
	now := desktopJournalTime()
	current.USB = &controlDownloadCandidate{TargetID: d.Target, Generation: finalGeneration, Endpoint: d.Endpoint,
		Fingerprint: fingerprint, RequireUART: true}
	current.Serial, current.Echo, current.EchoAt = serial, link.Connection, now
	return saveIdentifyBatch(ctx, tx, &task, now)
}

func batchReaderStopped(ctx context.Context, tx *sql.Tx, reader string) (bool, error) {
	if reader == "" {
		return true, nil
	}
	var stopped bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tasks t WHERE t.id=?
		AND t.state IN ('completed','failed','cancelled','interrupted')
		AND json_type(t.result,'$.cleanup_confirmed')='true')
		AND NOT EXISTS(SELECT 1 FROM flash_resource_holds WHERE task_id=?)`, reader, reader).Scan(&stopped)
	return stopped, err
}

// strongBatchSerial rejects placeholder serials. Only a serial the EEPROM
// writer itself would accept can bind or rotate a slot.
func strongBatchSerial(serial string) bool {
	return validFlashEEPROMChange("serial", serial)
}

func releaseBatchSlot(ctx context.Context, tx *sql.Tx, task *identifyBatchTask, plan identifyBatchSlotPlan) error {
	for _, resource := range batchSlotResources(task.ID, plan) {
		result, err := tx.ExecContext(ctx, `DELETE FROM flash_resource_holds
			WHERE resource=? AND task_id=? AND state='active'`, resource, task.ID)
		if err != nil {
			return err
		}
		if count, err := result.RowsAffected(); err != nil || count != 1 {
			if err != nil {
				return err
			}
			return controlDownloadHeld
		}
	}
	cleanup := true
	task.Result.Cleanup = &cleanup
	return nil
}

func identifyBatchFinishSlot(ctx context.Context, tx *sql.Tx, req identifyBatchRequest, now float64) (identifyBatchReply, error) {
	task, err := readRunningIdentifyBatch(ctx, tx, req.TaskID, true)
	if err != nil {
		return identifyBatchReply{}, err
	}
	batch := task.Batch
	current := batch.Current
	// An oversized diagnosis is refused whole, like an oversized receipt,
	// so the worker never stores a truncated one.
	if len(req.Diagnosis) > maxBatchDiagnosisBytes {
		return identifyBatchReply{}, &QueueFailure{413, "identification batch diagnosis is too large"}
	}
	if current == nil || current.Slot != req.Slot || !validBatchCode(req.Code) || !validBatchDiagnosis(req.Diagnosis) ||
		len(req.Error) > 256 || strings.ContainsFunc(req.Error, unicode.IsControl) ||
		req.Status != "probed" && req.Status != "failed" {
		return identifyBatchReply{}, identifyBatchInvalid
	}
	// A command whose effect is unknown keeps the slot fenced. The worker
	// must fail the batch, which leaves the holds for maintainer recovery.
	if current.Controller == "issued" || current.Controller == "written" {
		return identifyBatchReply{}, identifyBatchStale
	}
	stopped, err := batchReaderStopped(ctx, tx, current.Reader)
	if err != nil {
		return identifyBatchReply{}, err
	}
	if !stopped {
		return identifyBatchReply{}, &QueueFailure{409, "USB identity reader has not stopped"}
	}
	plan := *batch.plan(current.Slot)
	receipt := identifyBatchReceipt{Slot: plan.Slot, Controller: batch.Controller, Status: req.Status, Code: req.Code,
		PriorSerial: plan.PriorSerial, IdentityTaskID: current.Reader, Diagnosis: req.Diagnosis,
		Timing: identifyBatchTiming{StartedAt: current.StartedAt, IssuedAt: current.IssuedAt,
			AcknowledgedAt: current.AcknowledgedAt, EchoAt: current.EchoAt, FinishedAt: now}}
	if req.Status == "failed" {
		receipt.Message = req.Error
	}
	if req.Status == "probed" {
		switch {
		case current.USB == nil:
			return identifyBatchReply{}, identifyBatchStale
		case !strongBatchSerial(current.Serial):
			// Pair-only executors and placeholder EEPROMs end here; the
			// pair-only path is a later batch.
			receipt.finishProbe("failed", "no-strong-serial")
		default:
			batch.Evidence = append(batch.Evidence, identifyBatchEvidence{Slot: plan.Slot, Reader: current.Reader,
				Serial: current.Serial, Echo: current.Echo, USB: current.USB})
			receipt.Serial, receipt.UARTConnection = current.Serial, current.Echo
			receipt.USB = &identifyBatchUSB{TargetID: current.USB.TargetID, Generation: current.USB.Generation,
				Endpoint: current.USB.Endpoint}
		}
	}
	if err := releaseBatchSlot(ctx, tx, &task, plan); err != nil {
		return identifyBatchReply{}, err
	}
	batch.Current = nil
	task.Result.Slots = append(task.Result.Slots, receipt)
	return identifyBatchReply{Receipt: &receipt}, saveIdentifyBatch(ctx, tx, &task, now)
}

// identifyBatchCommit ends pass 1. A serial that two slots of this batch
// reported is not bound on either slot and is recorded as a conflict.
func identifyBatchCommit(ctx context.Context, tx *sql.Tx, req identifyBatchRequest, now float64) (identifyBatchReply, error) {
	task, err := readRunningIdentifyBatch(ctx, tx, req.TaskID, false)
	if err != nil {
		return identifyBatchReply{}, err
	}
	batch := task.Batch
	if batch.Current != nil || batch.Phase != "probe" {
		return identifyBatchReply{}, identifyBatchStale
	}
	counts := map[string]int{}
	for _, evidence := range batch.Evidence {
		counts[evidence.Serial]++
	}
	var conflicts []string
	for serial, count := range counts {
		if count > 1 {
			conflicts = append(conflicts, serial)
		}
	}
	slices.Sort(conflicts)
	for _, serial := range conflicts {
		if _, err := tx.ExecContext(ctx, `INSERT INTO identity_conflicts(serial,detected) VALUES(?,?)
			ON CONFLICT(serial) DO NOTHING`, serial, now); err != nil {
			return identifyBatchReply{}, err
		}
	}
	for index := range task.Result.Slots {
		receipt := &task.Result.Slots[index]
		if receipt.Status == "probed" && slices.Contains(conflicts, receipt.Serial) {
			receipt.finishProbe("conflict", "duplicate-serial-in-batch")
		}
	}
	batch.Evidence = slices.DeleteFunc(batch.Evidence, func(evidence identifyBatchEvidence) bool {
		return slices.Contains(conflicts, evidence.Serial)
	})
	batch.Phase = "bind"
	task.Result.Conflicts = conflicts
	return identifyBatchReply{Conflicts: conflicts}, saveIdentifyBatch(ctx, tx, &task, now)
}

func batchConsoleLive(live []string, connection string) bool {
	return slices.Contains(live, connection)
}

func batchSerialOnline(ctx context.Context, tx *sql.Tx, serial, except string, live []string) (bool, error) {
	rows, err := tx.QueryContext(ctx, "SELECT connection_id FROM connection_identities WHERE serial=?", serial)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var connection string
		if err := rows.Scan(&connection); err != nil {
			return false, err
		}
		if connection != except && batchConsoleLive(live, connection) {
			return true, nil
		}
	}
	return false, rows.Err()
}

func batchConnectionRetired(ctx context.Context, tx *sql.Tx, connection string) (bool, error) {
	var retired bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM events
		WHERE action='serial-attachment-retired' AND detail=?)`, connection).Scan(&retired)
	return retired, err
}

// batchRotationBlockers checks the conditions for replacing board A on this
// console with board B. It changes nothing.
func batchRotationBlockers(ctx context.Context, tx *sql.Tx, task identifyBatchTask, previous string,
	evidence identifyBatchEvidence, req identifyBatchRequest) ([]string, string, []flashObservationRow, error) {
	var blockers []string
	online, err := batchSerialOnline(ctx, tx, previous, evidence.Echo, req.LiveConsoles)
	if err != nil {
		return nil, "", nil, err
	}
	if online {
		blockers = append(blockers, "previous-board-online")
	}
	boardBlockers, blocking, err := batchBoardBlockers(ctx, tx, previous, task.ID)
	if err != nil {
		return nil, "", nil, err
	}
	for _, blocker := range boardBlockers {
		blockers = append(blockers, "previous-board-"+blocker)
	}
	pending, err := readPendingBoardSwitch(ctx, tx, req.Path)
	if err != nil {
		return nil, "", nil, err
	}
	if pending != nil {
		blockers = append(blockers, "pending-switch")
	}
	rows, err := switchUSBTargets(ctx, tx, boardSwitchRequest{Serial: previous, Connection: evidence.Echo})
	if err != nil {
		return nil, "", nil, err
	}
	for _, row := range rows {
		if row.ID == evidence.USB.TargetID {
			// The new board's own enumeration on A's known USB port is
			// relinked below, not forgotten.
			continue
		}
		if err := switchUSBTargetIdle(ctx, tx, row); err != nil {
			var failure *QueueFailure
			if !errors.As(err, &failure) {
				return nil, "", nil, err
			}
			blockers = append(blockers, "previous-usb-busy")
			break
		}
	}
	if !taskReceiptID.MatchString(req.Pending) || req.Pending == evidence.Echo {
		blockers = append(blockers, "connection-generation")
	} else {
		var known bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM connection_identities WHERE connection_id=?)
			OR EXISTS(SELECT 1 FROM events WHERE action='serial-attachment-retired' AND detail=?)`,
			req.Pending, req.Pending).Scan(&known); err != nil {
			return nil, "", nil, err
		}
		if known {
			blockers = append(blockers, "connection-generation")
		}
	}
	return blockers, blocking, rows, nil
}

func identifyBatchBind(ctx context.Context, tx *sql.Tx, req identifyBatchRequest, now float64) (identifyBatchReply, error) {
	task, err := readRunningIdentifyBatch(ctx, tx, req.TaskID, false)
	if err != nil {
		return identifyBatchReply{}, err
	}
	batch := task.Batch
	receipt := task.Result.receipt(req.Slot)
	evidence := batch.evidence(req.Slot)
	plan := batch.plan(req.Slot)
	if batch.Phase != "bind" || receipt == nil || receipt.Status != "probed" || evidence == nil || plan == nil {
		return identifyBatchReply{}, identifyBatchStale
	}
	finish := func(status, code string) (identifyBatchReply, error) {
		receipt.finishProbe(status, code)
		receipt.Timing.FinishedAt = now
		copy := *receipt
		return identifyBatchReply{Receipt: &copy}, saveIdentifyBatch(ctx, tx, &task, now)
	}
	// Pass 2 binds only a console the collector reports live now.
	if !batchConsoleLive(req.LiveConsoles, evidence.Echo) {
		return finish("failed", "console-changed")
	}
	retired, err := batchConnectionRetired(ctx, tx, evidence.Echo)
	if err != nil {
		return identifyBatchReply{}, err
	}
	if retired {
		return finish("failed", "console-changed")
	}
	// The serial comes from the reader Go verified, never from the request.
	d, state, _, err := readFlashEEPROM(ctx, tx, evidence.Reader, "web")
	if err != nil {
		return identifyBatchReply{}, err
	}
	var read string
	if err := tx.QueryRowContext(ctx, "SELECT coalesce(json_extract(result,'$.serial'),'') FROM tasks WHERE id=?",
		evidence.Reader).Scan(&read); err != nil {
		return identifyBatchReply{}, err
	}
	if d.Parent != task.ID || state != "completed" || !d.Cleanup || read != evidence.Serial {
		return identifyBatchReply{}, identifyBatchStale
	}
	serial := evidence.Serial
	info := req.Info
	if info == nil {
		info, err = json.Marshal(map[string]string{"serial": serial, "serial_source": "eeprom", "identity_status": "confirmed"})
		if err != nil {
			return identifyBatchReply{}, err
		}
	}
	var described struct {
		Serial string `json:"serial"`
	}
	if len(info) > 32768 || json.Unmarshal(info, &described) != nil || described.Serial != serial {
		return identifyBatchReply{}, identifyBatchInvalid
	}
	var conflicted bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM identity_conflicts WHERE serial=?)", serial).
		Scan(&conflicted); err != nil {
		return identifyBatchReply{}, err
	}
	if conflicted {
		return finish("conflict", "identity-conflict")
	}
	if err := permitKnownDownloadBoard(ctx, tx, serial, evidence.USB.TargetID); err != nil {
		var failure *QueueFailure
		if errors.As(err, &failure) {
			return finish("failed", "serial-on-other-usb")
		}
		return identifyBatchReply{}, err
	}
	online, err := batchSerialOnline(ctx, tx, serial, evidence.Echo, req.LiveConsoles)
	if err != nil {
		return identifyBatchReply{}, err
	}
	if online {
		return finish("failed", "serial-online-elsewhere")
	}
	var known bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM boards WHERE serial=?)", serial).Scan(&known); err != nil {
		return identifyBatchReply{}, err
	}
	if known {
		if blockers, blocking, err := batchBoardBlockers(ctx, tx, serial, task.ID); err != nil {
			return identifyBatchReply{}, err
		} else if len(blockers) != 0 {
			receipt.BlockedBy, receipt.BlockingTaskID = blockers, blocking
			return finish("failed", "board-busy")
		}
	}
	var previous string
	err = tx.QueryRowContext(ctx, "SELECT serial FROM connection_identities WHERE connection_id=?", evidence.Echo).
		Scan(&previous)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return identifyBatchReply{}, err
	}
	connection, status := evidence.Echo, "bound"
	if previous != "" && previous != serial {
		if plan.PriorSerial != previous {
			// Only the slot's own previous board may be rotated. A console
			// owned by any other board, including one this batch bound
			// moments earlier, refuses the slot and keeps that board's
			// routes and connection generation.
			receipt.Rotation = &identifyBatchRotation{Checked: true, PreviousSerial: previous,
				BlockedBy: []string{"console-owned-by-other-board"}}
			detail, err := json.Marshal(map[string]any{"slot": req.Slot, "previous_serial": previous,
				"serial": serial, "port": req.Path, "blocked_by": receipt.Rotation.BlockedBy})
			if err != nil {
				return identifyBatchReply{}, err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO events(serial,ts,actor,action,detail)
				VALUES(?,?,'web','batch-slot-mismatch',?)`, previous, now, string(detail)); err != nil {
				return identifyBatchReply{}, err
			}
			return finish("mismatch", "rotation-blocked")
		}
		rotation := &identifyBatchRotation{Checked: true, PreviousSerial: previous}
		receipt.Rotation = rotation
		var source sql.NullString
		if err := tx.QueryRowContext(ctx, "SELECT json_extract(info,'$.serial_source') FROM boards WHERE serial=?",
			previous).Scan(&source); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return identifyBatchReply{}, err
		}
		if source.Valid && len(source.String) <= 64 {
			rotation.PreviousSource = source.String
		}
		blockers, blocking, rows, err := batchRotationBlockers(ctx, tx, task, previous, *evidence, req)
		if err != nil {
			return identifyBatchReply{}, err
		}
		if len(blockers) != 0 {
			rotation.BlockedBy, receipt.BlockingTaskID = blockers, blocking
			detail, err := json.Marshal(map[string]any{"slot": req.Slot, "previous_serial": previous,
				"serial": serial, "port": req.Path, "blocked_by": blockers})
			if err != nil {
				return identifyBatchReply{}, err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO events(serial,ts,actor,action,detail)
				VALUES(?,?,'web','batch-slot-mismatch',?)`, previous, now, string(detail)); err != nil {
				return identifyBatchReply{}, err
			}
			return finish("mismatch", "rotation-blocked")
		}
		// Prepare-switch steps for A: forget its USB routes, close its port
		// interval and retire its console generation. A's grants no longer
		// resolve through that console even if the adapter never re-enumerates.
		for _, row := range rows {
			if row.ID == evidence.USB.TargetID {
				continue
			}
			if err := forgetSwitchUSB(ctx, tx, previous, row); err != nil {
				return identifyBatchReply{}, err
			}
			rotation.USBForgotten++
		}
		if err := ensurePortIntervals(ctx, tx); err != nil {
			return identifyBatchReply{}, portHistoryFailure(err)
		}
		if err := closePortInterval(ctx, tx, previous, now); err != nil {
			return identifyBatchReply{}, portHistoryFailure(err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO events(serial,ts,actor,action,detail)
			VALUES(?,?,'web','adb-usb-path',''), (?,?,'web','serial-attachment-retired',?)`,
			previous, now, previous, now, evidence.Echo); err != nil {
			return identifyBatchReply{}, err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE boards SET last_seen=? WHERE serial=?", now, previous); err != nil {
			return identifyBatchReply{}, err
		}
		rotation.Applied, rotation.ConnectionRetired = true, true
		connection, status = req.Pending, "rotated"
	}
	identity := boardIdentityRequest{Action: "bind-slot-control", Serial: serial, Info: info, Path: req.Path,
		Device: req.Device, ConnectionID: &connection, PortAlias: req.PortAlias}
	if _, err := upsertBoardIdentity(ctx, tx, identity, now); err != nil {
		return identifyBatchReply{}, err
	}
	if err := ensurePortIntervals(ctx, tx); err != nil {
		return identifyBatchReply{}, portHistoryFailure(err)
	}
	if err := recordPortInterval(ctx, tx, serial, req.Path, req.PortAlias, connection, "batch-identify", now); err != nil {
		return identifyBatchReply{}, portHistoryFailure(err)
	}
	if err := clearPendingBoardSwitch(ctx, tx, identity, now); err != nil {
		return identifyBatchReply{}, err
	}
	// Relink the USB target only while it is still the enumeration the
	// reader verified; otherwise the identity stands and the USB route is
	// proved again at the next enumeration.
	usb := evidence.USB
	target, _, endpoint, digest, err := readFlashEEPROMTarget(ctx, tx, usb.TargetID)
	linked := false
	if err == nil && target.Present && target.Generation == usb.Generation && endpoint == usb.Endpoint &&
		digest == usb.Fingerprint {
		if _, err := tx.ExecContext(ctx, `UPDATE flash_targets SET serial=?,document=json_set(document,'$.uart_link',
			json_object('state','linked','serial',?,'connection_id',?,'by_path',?,'seen',?)) WHERE id=?`,
			serial, serial, connection, req.Path, now, usb.TargetID); err != nil {
			return identifyBatchReply{}, err
		}
		linked = true
	} else if err != nil {
		var failure *QueueFailure
		if !errors.As(err, &failure) {
			return identifyBatchReply{}, err
		}
	}
	if _, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO task_board_targets(task_id,serial) VALUES(?,?)",
		task.ID, serial); err != nil {
		return identifyBatchReply{}, err
	}
	action, detail := "identified-usb-link", req.Path
	if status == "rotated" {
		encoded, err := json.Marshal(map[string]any{"slot": req.Slot, "previous_serial": previous, "serial": serial,
			"port": req.Path, "connection_retired": true, "usb_targets_forgotten": receipt.Rotation.USBForgotten})
		if err != nil {
			return identifyBatchReply{}, err
		}
		action, detail = "batch-slot-rotated", string(encoded)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO events(serial,ts,actor,action,detail) VALUES(?,?,'web',?,?)`,
		serial, now, action, detail); err != nil {
		return identifyBatchReply{}, err
	}
	receipt.Identity = &identifyBatchIdentity{Serial: serial, ConnectionID: connection}
	receipt.Port, receipt.PortAlias = req.Path, req.PortAlias
	receipt.USB.Linked = linked
	receipt.SlotBinding = &identifyBatchSlotBinding{State: "pending-save"}
	receipt.Timing.BoundAt = now
	if task.Result.Outcome != "observed" {
		task.Result.Outcome = "observed"
	}
	return finish(status, "")
}

// identifyBatchSlotSave records the collector's automatic slot save after a
// bound or rotated slot, exactly once per slot, as the single-slot
// slot-binding action does. It never changes the identity binding. A
// cancelled batch may still record a save that already happened.
func identifyBatchSlotSave(ctx context.Context, tx *sql.Tx, req identifyBatchRequest, now float64) (identifyBatchReply, error) {
	var record slotBindingRecord
	decoder := json.NewDecoder(bytes.NewReader(req.SlotSave))
	decoder.DisallowUnknownFields()
	if len(req.SlotSave) > 1024 || decoder.Decode(&record) != nil || decoder.More() || !record.valid() {
		return identifyBatchReply{}, identifyBatchInvalid
	}
	task, err := readRunningIdentifyBatch(ctx, tx, req.TaskID, true)
	if err != nil {
		return identifyBatchReply{}, err
	}
	receipt := task.Result.receipt(req.Slot)
	if task.Batch.Phase != "bind" || receipt == nil || receipt.Status != "bound" && receipt.Status != "rotated" ||
		receipt.SlotBinding == nil || receipt.SlotBinding.State != slotBindingPending {
		return identifyBatchReply{}, identifyBatchStale
	}
	receipt.SlotBinding = &identifyBatchSlotBinding{State: record.State, Reason: record.Reason, Revision: record.Revision}
	copy := *receipt
	return identifyBatchReply{Receipt: &copy}, saveIdentifyBatch(ctx, tx, &task, now)
}

func identifyBatchSlotDiagnosis(ctx context.Context, tx *sql.Tx, req identifyBatchRequest, now float64) error {
	if len(req.Diagnosis) > maxBatchDiagnosisBytes {
		return &QueueFailure{413, "identification batch diagnosis is too large"}
	}
	if _, ok := decodeWiringDiagnosis(req.Diagnosis); !ok {
		return identifyBatchInvalid
	}
	task, err := readRunningIdentifyBatch(ctx, tx, req.TaskID, true)
	if err != nil {
		return err
	}
	receipt := task.Result.receipt(req.Slot)
	if task.Batch.Phase != "bind" || receipt == nil || receipt.Status != "bound" && receipt.Status != "rotated" {
		return identifyBatchStale
	}
	receipt.Diagnosis = req.Diagnosis
	return saveIdentifyBatch(ctx, tx, &task, now)
}

// identifyBatchRestoreSlot records a bound slot's optional reset back to its
// OS. It changes no identity, connection, interval or hold; a cancelled batch
// may still record a restore that already ran.
func identifyBatchRestoreSlot(ctx context.Context, tx *sql.Tx, req identifyBatchRequest, now float64) error {
	var record identifyBatchRestore
	decoder := json.NewDecoder(bytes.NewReader(req.Restore))
	decoder.DisallowUnknownFields()
	if len(req.Restore) > 2048 || decoder.Decode(&record) != nil || decoder.More() || !record.valid(false) {
		return identifyBatchInvalid
	}
	task, err := readRunningIdentifyBatch(ctx, tx, req.TaskID, true)
	if err != nil {
		return err
	}
	receipt := task.Result.receipt(req.Slot)
	if task.Batch.Phase != "bind" || receipt == nil || receipt.Status != "bound" && receipt.Status != "rotated" ||
		receipt.Restore != nil {
		return identifyBatchStale
	}
	receipt.Restore = &record
	return saveIdentifyBatch(ctx, tx, &task, now)
}

func batchProgressPhase(phase string) bool {
	switch phase {
	case "preparing-batch-slot", "sending-board-control", "board-controller-acknowledged", "checking-usb-identity",
		"reading-board-serial", "finishing-batch-slot", "committing-batch", "binding-batch-slot", "saving-batch-slot",
		"restoring-board-os", "batch-finished":
		return true
	default:
		return false
	}
}

type identifyBatchProgressSlot struct {
	Slot      int                   `json:"slot"`
	Status    string                `json:"status"`
	Serial    string                `json:"serial,omitempty"`
	PortAlias string                `json:"port_alias,omitempty"`
	Restore   *identifyBatchRestore `json:"restore,omitempty"`
}

type identifyBatchProgress struct {
	Phase  string                      `json:"phase"`
	Done   int                         `json:"done"`
	Total  int                         `json:"total"`
	Slot   *int                        `json:"slot,omitempty"`
	Stages []controlStep               `json:"stages,omitempty"`
	Slots  []identifyBatchProgressSlot `json:"slots,omitempty"`
}

func validBatchProgress(raw json.RawMessage, slots int) bool {
	var progress identifyBatchProgress
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if len(raw) > maxBatchProgressBytes || decoder.Decode(&progress) != nil || !batchProgressPhase(progress.Phase) ||
		progress.Done < 0 || progress.Total < progress.Done || progress.Total > slots ||
		progress.Slot != nil && (*progress.Slot < 0 || *progress.Slot > 3) ||
		len(progress.Stages) > 16 || len(progress.Slots) > slots {
		return false
	}
	for _, step := range progress.Stages {
		if !batchProgressPhase(step.Phase) || step.At <= 0 || step.Endpoint != "" && !controlProgressEndpoint.MatchString(step.Endpoint) {
			return false
		}
	}
	for _, slot := range progress.Slots {
		if slot.Slot < 0 || slot.Slot > 3 || !validBatchCode(slot.Status) || slot.Serial != "" && !validRegistrySerial(slot.Serial) ||
			!validPortAlias(slot.PortAlias) || slot.Restore != nil && !slot.Restore.valid(progress.Phase == "restoring-board-os") {
			return false
		}
	}
	return true
}

func identifyBatchUpdate(ctx context.Context, tx *sql.Tx, req identifyBatchRequest, now float64) error {
	task, err := readRunningIdentifyBatch(ctx, tx, req.TaskID, true)
	if err != nil {
		return err
	}
	if len(req.Progress) > maxBatchProgressBytes {
		return &QueueFailure{413, "identification batch progress is too large"}
	}
	if !validBatchProgress(req.Progress, len(task.Batch.Slots)) {
		return identifyBatchInvalid
	}
	_, err = tx.ExecContext(ctx, "UPDATE tasks SET progress=?,updated=? WHERE id=?", string(req.Progress), now, task.ID)
	return err
}

// finishBatchProgress reconciles only resets acknowledged in durable progress.
// An absent row cannot distinguish a command not sent from a lost receipt.
// Run inside the same transaction as terminal state and lock release.
func finishBatchProgress(ctx context.Context, tx *sql.Tx, id string, now float64) error {
	var raw, saved string
	if err := tx.QueryRowContext(ctx, "SELECT progress,result FROM tasks WHERE id=?", id).Scan(&raw, &saved); err != nil {
		return err
	}
	var p identifyBatchProgress
	var result identifyBatchResult
	if json.Unmarshal([]byte(raw), &p) != nil || p.Phase != "restoring-board-os" ||
		json.Unmarshal([]byte(saved), &result) != nil || !result.RestoreOS {
		_, err := tx.ExecContext(ctx, "UPDATE tasks SET progress=json_set(progress,'$.phase','batch-finished') WHERE id=?", id)
		return err
	}
	for i := range p.Slots {
		row := &p.Slots[i]
		r := result.receipt(row.Slot)
		reset := row.Restore
		row.Restore = nil
		if r == nil || r.Status != "bound" && r.Status != "rotated" || row.Status != r.Status ||
			row.Serial != "" && row.Serial != r.Serial {
			continue
		}
		if r.Restore == nil && reset != nil && reset.Verification == "waiting" && reset.valid(true) && reset.StartedAt > 0 {
			reset.Verification = "not-watched"
			reset.FinishedAt = max(reset.StartedAt, now)
			r.Restore = reset
		}
		row.Restore = r.Restore
	}
	p.Phase = "batch-finished"
	progress, err := json.Marshal(p)
	if err != nil {
		return err
	}
	slots, err := json.Marshal(result.Slots)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE tasks SET progress=?,result=json_set(result,'$.slots',json(?)) WHERE id=?",
		string(progress), string(slots), id)
	return err
}

// identifyBatchFinish makes the batch terminal. Slots that never ran are
// archived as not-run. Holds of a slot whose command or reader is still
// uncertain move to recovery instead of being released.
func identifyBatchFinish(ctx context.Context, tx *sql.Tx, req identifyBatchRequest, now float64) error {
	task, err := readRunningIdentifyBatch(ctx, tx, req.TaskID, true)
	if err != nil {
		return err
	}
	batch := task.Batch
	if utf8.RuneCountInString(req.Error) > 2048 || strings.ContainsFunc(req.Error, func(ch rune) bool { return ch < 32 }) {
		return identifyBatchInvalid
	}
	if req.Action == "complete" && (batch.Current != nil || task.Cancelled || req.Error != "") {
		return identifyBatchStale
	}
	release := true
	if current := batch.Current; current != nil {
		stopped, err := batchReaderStopped(ctx, tx, current.Reader)
		if err != nil {
			return err
		}
		certain := current.Controller == "" || current.Controller == "not-issued" || current.Controller == "acknowledged"
		// The worker may only release a slot it still knows is safe.
		release = certain && stopped && req.CleanupStated != nil && *req.CleanupStated
		plan := *batch.plan(current.Slot)
		code := "batch-stopped"
		if !release {
			code = "cleanup-unconfirmed"
		}
		task.Result.Slots = append(task.Result.Slots, identifyBatchReceipt{Slot: plan.Slot, Controller: batch.Controller,
			Status: "failed", Code: code, PriorSerial: plan.PriorSerial, IdentityTaskID: current.Reader,
			Timing: identifyBatchTiming{StartedAt: current.StartedAt, IssuedAt: current.IssuedAt,
				AcknowledgedAt: current.AcknowledgedAt, FinishedAt: now}})
		if release {
			if err := releaseBatchSlot(ctx, tx, &task, plan); err != nil {
				return err
			}
			batch.Current = nil
		} else {
			// Every fenced slot must be recoverable: without an explicit
			// false cleanup_confirmed, planRecovery reports the task as
			// having nothing to recover and the holds stay unreleasable.
			cleanup := false
			task.Result.Cleanup = &cleanup
			if current.Controller == "issued" || current.Controller == "written" {
				task.Result.Outcome = "unknown"
			}
		}
	}
	for _, plan := range batch.Slots {
		if task.Result.receipt(plan.Slot) == nil {
			task.Result.Slots = append(task.Result.Slots, identifyBatchReceipt{Slot: plan.Slot, Controller: batch.Controller,
				Status: "not-run", PriorSerial: plan.PriorSerial})
		}
	}
	for index := range task.Result.Slots {
		if task.Result.Slots[index].Status == "probed" {
			task.Result.Slots[index].finishProbe("not-run", "bind-not-run")
		}
	}
	task.Result.Summary = task.Result.summarize(len(batch.Slots))
	if release {
		// The enumeration hold and every slot hold are gone.
		cleanup := true
		task.Result.Cleanup = &cleanup
	}
	state := "completed"
	if req.Action == "fail" {
		state = "failed"
		if task.Cancelled {
			state = "cancelled"
		}
	}
	// A slot whose holds stay for recovery keeps its current entry, so the
	// maintainer can see which reader and slot the holds belong to.
	if err := saveIdentifyBatch(ctx, tx, &task, now); err != nil {
		return err
	}
	if err := finishBatchProgress(ctx, tx, task.ID, now); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE tasks SET state=?,updated=?,error=? WHERE id=?", state, now, req.Error, task.ID); err != nil {
		return err
	}
	return finishBoardHolds(ctx, tx, task.ID, now, release)
}

func identifyBatchMatch(ctx context.Context, db *sql.Conn, req identifyBatchRequest) (identifyBatchReply, error) {
	if req.Actor != "web" || !requestIDPattern.MatchString(req.RequestID) || !desktopDigest.MatchString(req.InputDigest) {
		return identifyBatchReply{}, identifyBatchInvalid
	}
	return desktopTransaction(ctx, db, func(tx *sql.Tx) (identifyBatchReply, error) {
		var id, digest, kind string
		err := tx.QueryRowContext(ctx, boardSavedRequest, req.Actor, req.RequestID).Scan(&id, &digest, &kind)
		if errors.Is(err, sql.ErrNoRows) {
			return identifyBatchReply{}, nil
		}
		if err != nil {
			return identifyBatchReply{}, err
		}
		if digest != req.InputDigest {
			return identifyBatchReply{}, boardRequestConflict()
		}
		if _, err := readIdentifyBatch(ctx, tx, id); err != nil || kind != controlDownloadKind {
			return identifyBatchReply{}, boardRequestConflict()
		}
		return identifyBatchReply{TaskID: &id}, nil
	})
}

func identifyBatchJournal(ctx context.Context, db *sql.Conn, req identifyBatchRequest) (identifyBatchReply, error) {
	switch req.Action {
	case "accept":
		return identifyBatchAccept(ctx, db, req)
	case "match":
		return identifyBatchMatch(ctx, db, req)
	}
	if req.Actor != "web" {
		return identifyBatchReply{}, &QueueFailure{403, "only the station owner may identify boards in a batch"}
	}
	if !taskReceiptID.MatchString(req.TaskID) || req.Slot < 0 || req.Slot > 3 {
		return identifyBatchReply{}, identifyBatchInvalid
	}
	return boardTransaction(ctx, db, func(tx *sql.Tx) (identifyBatchReply, error) {
		now := desktopJournalTime()
		changed := true
		switch req.Action {
		case "prepare-slot":
			return identifyBatchPrepare(ctx, tx, req, now)
		case "controller":
			return identifyBatchReply{Changed: &changed}, identifyBatchController(ctx, tx, req, now)
		case "discard-candidate":
			return identifyBatchReply{Changed: &changed}, identifyBatchDiscard(ctx, tx, req, now)
		case "finish-slot":
			return identifyBatchFinishSlot(ctx, tx, req, now)
		case "commit":
			return identifyBatchCommit(ctx, tx, req, now)
		case "bind-slot":
			if req.LiveConsoles == nil || len(req.LiveConsoles) > 512 || !validIdentityPath(req.Path) || req.Path == "" ||
				len(req.Path) > 2048 || !validIdentityPath(req.Device) || !validPortAlias(req.PortAlias) ||
				req.Pending != "" && !taskReceiptID.MatchString(req.Pending) {
				return identifyBatchReply{}, identifyBatchInvalid
			}
			return identifyBatchBind(ctx, tx, req, now)
		case "slot-binding":
			return identifyBatchSlotSave(ctx, tx, req, now)
		case "slot-diagnosis":
			return identifyBatchReply{Changed: &changed}, identifyBatchSlotDiagnosis(ctx, tx, req, now)
		case "restore-slot":
			return identifyBatchReply{Changed: &changed}, identifyBatchRestoreSlot(ctx, tx, req, now)
		case "update":
			return identifyBatchReply{Changed: &changed}, identifyBatchUpdate(ctx, tx, req, now)
		case "complete", "fail":
			return identifyBatchReply{Changed: &changed}, identifyBatchFinish(ctx, tx, req, now)
		default:
			return identifyBatchReply{}, identifyBatchInvalid
		}
	})
}

// identifyBatchParent reports whether an EEPROM reader's parent is a batch.
func identifyBatchParent(ctx context.Context, tx *sql.Tx, id string) (bool, error) {
	var batch bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tasks t JOIN flash_details d ON d.task_id=t.id
		WHERE t.id=? AND t.kind=? AND json_type(d.document,'$.identify_batch')='object')`, id, controlDownloadKind).Scan(&batch)
	return batch, err
}

// runningIdentifyBatch accepts only a batch that is still running. Control
// wiring uses it before ignoring that batch's own holds.
func runningIdentifyBatch(ctx context.Context, tx *sql.Tx, id string) error {
	task, err := readIdentifyBatch(ctx, tx, id)
	if err != nil || task.State != "running" {
		return &QueueFailure{409, "ignored task is not a running identification batch"}
	}
	return nil
}
