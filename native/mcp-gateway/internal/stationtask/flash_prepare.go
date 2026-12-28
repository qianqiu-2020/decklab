package stationtask

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"

	"decklab/mcp-gateway/internal/stationflash"
)

const flashPrepareKind = "flash"
const flashPrepareMarker = "native-storage-inventory-v1"

type flashPrepareRequest struct {
	// Local collector decision for a direct, read-only EEPROM operation.
	UnboundRead bool `json:"-"`
	// Used only by local dispatch into the preview journal.
	StreamOptions   *flashStreamOptions `json:"-"`
	WorkerCapacity  *workerCapacity     `json:"worker_capacity,omitempty"`
	ParentTaskID    string              `json:"parent_task_id"`
	Action          string              `json:"action"`
	TaskID          string              `json:"task_id"`
	Actor           string              `json:"actor"`
	Maintainer      bool                `json:"maintainer"`
	ClientID        string              `json:"client_id"`
	RequestID       string              `json:"request_id"`
	InputDigest     string              `json:"input_digest"`
	Serial          string              `json:"serial"`
	TargetID        string              `json:"target_id"`
	Generation      string              `json:"generation"`
	Proof           *boardLeaseProof    `json:"proof"`
	Selector        string              `json:"selector"`
	Event           json.RawMessage     `json:"event"`
	Inventory       json.RawMessage     `json:"inventory"`
	Observation     json.RawMessage     `json:"observation"`
	IncludeVersions bool                `json:"include_versions"`
	Removable       bool                `json:"removable,omitempty"`
	Cleanup         bool                `json:"cleanup"`
	Cancelled       bool                `json:"cancelled"`
	Error           string              `json:"error"`
	FailureCode     string              `json:"failure_code"`
	Workspace       string              `json:"workspace"`
	After           int64               `json:"after"`
	Attempt         string              `json:"attempt_id"`
	WorkerActive    bool                `json:"worker_active"`
	Stopped         bool                `json:"stopped"`
	Reason          string              `json:"reason"`
	ArtifactID      string              `json:"artifact_id"`
	PlanID          string              `json:"plan_id"`
	PlanDigest      string              `json:"plan_digest"`
	PlanDocument    string              `json:"plan_document"`
	LayoutDigest    string              `json:"layout_digest"`
	RetainBackup    bool                `json:"retain_backup"`
	BindingRevision int                 `json:"binding_revision"`
	Progress        json.RawMessage     `json:"progress"`
	Details         json.RawMessage     `json:"details"`
	Result          json.RawMessage     `json:"result"`
	Claims          []string            `json:"claims"`

	EEPROMOperation     string `json:"eeprom_operation"`
	ReadID              string `json:"read_id"`
	Field               string `json:"field"`
	Value               string `json:"value"`
	LiveSerialAvailable *bool  `json:"live_serial_available"`
	Expected            string `json:"expected"`
}

type flashPrepareDetails struct {
	Marker          string              `json:"native_prepare"`
	Operation       string              `json:"operation"`
	Chip            string              `json:"chip_family,omitempty"`
	Serial          string              `json:"request_serial"`
	TargetID        string              `json:"target_id"`
	Generation      string              `json:"target_generation"`
	Endpoint        string              `json:"usb_endpoint"`
	FinalEndpoint   string              `json:"final_usb_endpoint,omitempty"`
	FinalGeneration string              `json:"allowed_final_generation,omitempty"`
	Device          json.RawMessage     `json:"execution_device,omitempty"`
	Attempt         string              `json:"attempt_id"`
	AdmittedAt      float64             `json:"reserved_at"`
	InventoryOnly   bool                `json:"storage_inventory_only"`
	IncludeVersions bool                `json:"include_versions"`
	Removable       bool                `json:"removable,omitempty"`
	Issued          bool                `json:"dispatch_issued"`
	Write           string              `json:"write_result"`
	Verify          string              `json:"verify_result"`
	Boot            string              `json:"boot_result"`
	Cleanup         bool                `json:"cleanup_confirmed"`
	Recovery        bool                `json:"recovery_required"`
	Workspace       string              `json:"workspace,omitempty"`
	Inventory       json.RawMessage     `json:"storage_inventory,omitempty"`
	Recovered       *flashProbeRecovery `json:"recovery_confirmation,omitempty"`

	BootROMFingerprint string          `json:"usb_fingerprint,omitempty"`
	FinalFingerprint   string          `json:"final_usb_fingerprint,omitempty"`
	UARTLink           json.RawMessage `json:"prepared_uart_link,omitempty"`
}

type flashPrepareReply struct {
	TaskID     *string          `json:"task_id"`
	Replayed   *bool            `json:"replayed,omitempty"`
	Changed    *bool            `json:"changed,omitempty"`
	Generation string           `json:"generation,omitempty"`
	Workspace  string           `json:"workspace,omitempty"`
	Events     *flashEventsPage `json:"events,omitempty"`
	Plan       json.RawMessage  `json:"plan,omitempty"`
	Claims     *[]string        `json:"claims,omitempty"`
	Deadline   float64          `json:"deadline,omitempty"`

	ExpectedDigest string `json:"expected_digest,omitempty"`
	Expected       string `json:"expected,omitempty"`
	Field          string `json:"field,omitempty"`
	Value          string `json:"value,omitempty"`
}

var flashPrepareInvalid = &QueueFailure{400, "invalid USB storage inventory request"}
var flashPrepareStale = &QueueFailure{409, "USB storage inventory task or attachment changed"}
var flashPrepareBusy = &QueueFailure{423, "USB storage inventory endpoint is already reserved"}

func (d flashPrepareDetails) valid(id string) bool {
	if d.Marker != flashPrepareMarker || d.Operation != "storage-inventory" || d.Attempt != id ||
		d.Chip != "" && d.Chip != "k1" && d.Chip != "k3" ||
		!taskReceiptID.MatchString(d.TargetID) || !taskReceiptID.MatchString(d.Generation) ||
		d.Removable && d.IncludeVersions || !validRegistrySerial(d.Serial) || !validFlashPrepareEndpoint(d.Endpoint) || d.AdmittedAt <= 0 || !d.InventoryOnly {
		return false
	}
	// Older receipts predate the recorded fingerprints. Keep them readable
	// for recovery, but never use an unverified selector to publish a loader.
	if d.BootROMFingerprint != "" && (!desktopDigest.MatchString(d.BootROMFingerprint) ||
		d.FinalGeneration != "" && !desktopDigest.MatchString(d.FinalFingerprint)) {
		return false
	}
	return d.FinalEndpoint == "" && d.FinalGeneration == "" && d.FinalFingerprint == "" ||
		validFlashPrepareEndpoint(d.FinalEndpoint) && taskReceiptID.MatchString(d.FinalGeneration) &&
			d.FinalGeneration != d.Generation && d.Issued
}

func validFlashPrepareEndpoint(endpoint string) bool {
	return len(endpoint) <= 65 && strings.Contains(endpoint, ".") &&
		!strings.ContainsFunc(endpoint, func(char rune) bool { return char != '.' && (char < '0' || char > '9') })
}

func (d flashPrepareDetails) resources() []string {
	keys := flashProbeResources(flashProbeDetails{Serial: d.Serial, TargetID: d.TargetID, Endpoint: d.Endpoint})
	if d.FinalEndpoint != "" && d.FinalEndpoint != d.Endpoint {
		keys = append(keys, "flash-usb:local:"+d.FinalEndpoint)
	}
	return keys
}

func (d flashPrepareDetails) attachment(proof *boardLeaseProof, actor, client string) flashProbeRequest {
	generation := d.Generation
	if d.FinalGeneration != "" {
		generation = d.FinalGeneration
	}
	return flashProbeRequest{TargetID: d.TargetID, Generation: generation, Serial: d.Serial,
		Actor: actor, ClientID: client, Proof: proof}
}

func (d flashPrepareDetails) validateHolds(ctx context.Context, tx *sql.Tx, state string) error {
	return requireFlashTaskHolds(ctx, tx, d.Attempt, state, d.resources(), flashPrepareBusy)
}

func requireFlashTaskHolds(ctx context.Context, tx *sql.Tx, id, state string, keys []string, failure error) error {
	holds, err := manualRecoveryHolds(ctx, tx, id)
	if err != nil {
		return err
	}
	if len(holds) != len(keys) {
		return failure
	}
	for _, hold := range holds {
		if hold.State != state || !slices.Contains(keys, hold.Resource) {
			return failure
		}
	}
	return nil
}

func readFlashPrepare(ctx context.Context, tx *sql.Tx, id, actor string) (flashPrepareDetails, string, string, bool, error) {
	var d flashPrepareDetails
	var state, client, details string
	var cancelled bool
	err := tx.QueryRowContext(ctx, `SELECT t.state,t.client_id,t.cancel_requested,d.document FROM tasks t
		JOIN flash_details d ON t.id=d.task_id WHERE t.id=? AND t.kind='flash' AND (?='' OR t.actor=?)`, id, actor, actor).
		Scan(&state, &client, &cancelled, &details)
	if errors.Is(err, sql.ErrNoRows) {
		return d, "", "", false, &QueueFailure{404, "task not found"}
	}
	if err != nil {
		return d, "", "", false, err
	}
	if json.Unmarshal([]byte(details), &d) != nil || !d.valid(id) {
		return d, "", "", false, flashPrepareStale
	}
	if d.Chip == "" {
		// Only K3 had an inventory task before the chip was recorded.
		d.Chip = "k3"
	}
	var matched bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM task_flash_targets WHERE task_id=? AND target_id=? AND generation=?)
		AND EXISTS(SELECT 1 FROM task_board_targets WHERE task_id=? AND serial=?)`,
		id, d.TargetID, d.Generation, id, d.Serial).Scan(&matched); err != nil {
		return d, "", "", false, err
	}
	if !matched {
		return d, "", "", false, flashPrepareStale
	}
	return d, state, client, cancelled, nil
}

func validFlashPrepareQueueRow(id, document string) bool {
	var details flashPrepareDetails
	return json.Unmarshal([]byte(document), &details) == nil && details.valid(id) ||
		validFlashExecuteQueueRow(id, document) || validFlashStreamQueueRow(id, document) ||
		validFlashPriorityQueueRow(id, document) || validFlashCalibrationQueueRow(id, document)
}

func findFlashPrepareRequest(ctx context.Context, tx *sql.Tx, req flashPrepareRequest) (*string, error) {
	if !requestIDPattern.MatchString(req.RequestID) || !desktopDigest.MatchString(req.InputDigest) {
		return nil, flashPrepareInvalid
	}
	var id, digest, kind, operation string
	err := tx.QueryRowContext(ctx, `SELECT r.task_id,r.input_digest,t.kind,
		coalesce(json_extract(d.document,'$.operation'),'') FROM flash_requests r JOIN tasks t ON r.task_id=t.id
		LEFT JOIN flash_details d ON d.task_id=t.id WHERE r.actor=? AND r.request_id=?`,
		req.Actor, req.RequestID).Scan(&id, &digest, &kind, &operation)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if digest != req.InputDigest || kind != flashPrepareKind || operation != "storage-inventory" {
		return nil, boardRequestConflict()
	}
	return &id, nil
}

func flashEndpointAvailable(ctx context.Context, tx *sql.Tx, endpoint, taskID string) error {
	holder, err := flashEndpointHolder(ctx, tx, endpoint, taskID)
	if err != nil {
		return err
	}
	if holder != "" {
		return flashPrepareBusy
	}
	return nil
}

func flashEndpointHolder(ctx context.Context, tx *sql.Tx, endpoint, taskID string) (string, error) {
	return usbHoldQuery{port: strings.Replace(endpoint, ".", "-", 1), except: taskID}.holder(ctx, tx)
}

// Only independent command sessions on the same verified attachment can
// share USB. A flash, an unverified target or a recovery hold always conflicts.
type usbHoldQuery struct {
	port, target, except string
	serial, connection   string
}

func (q usbHoldQuery) holder(ctx context.Context, tx *sql.Tx) (string, error) {
	var holder string
	port := "board-test-usb:" + q.port
	prefix := port + ":"
	query := `SELECT h.task_id FROM flash_resource_holds h WHERE h.task_id<>?
		AND (h.resource IN (?,?,?) OR substr(h.resource,1,length(?))=?`
	args := []any{q.except, "flash-target:" + q.target, "flash-usb:local:" + strings.Replace(q.port, "-", ".", 1), port, prefix, prefix}
	if q.serial != "" && q.connection != "" {
		query += ` AND NOT (h.state='active' AND EXISTS(SELECT 1 FROM channel_input_owners o
			WHERE o.serial=? AND o.connection_id=? AND o.state='active' AND o.channel IN ('ssh','adb')
			AND h.resource=?||o.id))`
		args = append(args, q.serial, q.connection, prefix)
	}
	err := tx.QueryRowContext(ctx, query+`) ORDER BY h.state='recovery' DESC,h.task_id LIMIT 1`, args...).Scan(&holder)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return holder, err
}

func acceptFlashPrepare(ctx context.Context, tx *sql.Tx, req flashPrepareRequest, now float64) (flashPrepareReply, error) {
	original, err := findFlashPrepareRequest(ctx, tx, req)
	if err != nil {
		return flashPrepareReply{}, err
	}
	replayed := original != nil
	if replayed {
		return flashPrepareReply{TaskID: original, Replayed: &replayed}, nil
	}
	if !taskReceiptID.MatchString(req.TargetID) || !taskReceiptID.MatchString(req.Generation) ||
		!validRegistrySerial(req.Serial) || len(req.ClientID) > 80 || req.Removable && req.IncludeVersions {
		return flashPrepareReply{}, flashPrepareInvalid
	}
	d := flashPrepareDetails{Marker: flashPrepareMarker, Operation: "storage-inventory", Serial: req.Serial, TargetID: req.TargetID,
		Generation: req.Generation, Attempt: req.TaskID, AdmittedAt: now, InventoryOnly: true,
		IncludeVersions: req.IncludeVersions, Removable: req.Removable, Cleanup: true,
		Write: "not-started", Verify: "not-started", Boot: "not-requested"}
	probe := d.attachment(req.Proof, req.Actor, req.ClientID)
	selected, endpoint, err := probeSelectedTarget(ctx, tx, probe)
	if err != nil {
		return flashPrepareReply{}, err
	}
	var document flashPreviewTarget
	if json.Unmarshal(selected.Document, &document) != nil || !document.Supported ||
		document.Profile.ID != "auto-spacemit-gpt-v1" || document.Profile.Chip != "k3" && document.Profile.Chip != "k1" {
		return flashPrepareReply{}, &QueueFailure{409, "USB storage inventory requires a verified K1 or K3 flashing profile"}
	}
	d.Chip = document.Profile.Chip
	if d.Chip == "k1" && (document.Profile.RAMProtocol != "" || document.ready() && document.Mode != "loader") {
		return flashPrepareReply{}, flashPrepareStale
	}
	if !document.ready() {
		if !document.bootROM() {
			return flashPrepareReply{}, flashPrepareStale
		}
		d.BootROMFingerprint, err = flashExecuteFingerprint(string(document.Device))
		if err != nil {
			return flashPrepareReply{}, err
		}
		d.UARTLink = document.UARTLink
	}
	if err := permitProbeBoard(ctx, tx, probe, now); err != nil {
		return flashPrepareReply{}, err
	}
	if err := boardLeaseIdle(ctx, tx, d.Serial); err != nil {
		return flashPrepareReply{}, err
	}
	if err := flashEndpointAvailable(ctx, tx, endpoint, req.TaskID); err != nil {
		return flashPrepareReply{}, err
	}
	d.Endpoint = endpoint
	encoded, err := json.Marshal(d)
	if err != nil {
		return flashPrepareReply{}, err
	}
	if err := reserveFlashAttempt(ctx, tx, req, d.resources(), "preparing-loader", string(encoded), now); err != nil {
		return flashPrepareReply{}, err
	}
	// A running loader does not re-enumerate during a disk inventory.
	if d.BootROMFingerprint != "" {
		if err := claimUSBEnumeration(ctx, tx, req.TaskID, "", false, now); err != nil {
			return flashPrepareReply{}, err
		}
	}
	return flashPrepareReply{TaskID: &req.TaskID, Replayed: &replayed}, nil
}

func reserveFlashAttempt(ctx context.Context, tx *sql.Tx, req flashPrepareRequest, resources []string,
	phase, encodedDetails string, now float64) error {
	for _, entry := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO tasks VALUES (?,'flash',?,?,'running',json_object('phase',?),
			'{"_task_outcome":"not-issued","write_result":"not-started"}','',?,?,0)`,
			[]any{req.TaskID, req.Actor, req.ClientID, phase, now, now}},
		{"INSERT INTO task_flash_targets VALUES(?,?,?)", []any{req.TaskID, req.TargetID, req.Generation}},
		{"INSERT INTO task_board_targets VALUES(?,?)", []any{req.TaskID, req.Serial}},
		{"INSERT INTO flash_requests VALUES(?,?,?,?)", []any{req.Actor, req.RequestID, req.InputDigest, req.TaskID}},
		{"INSERT INTO flash_details VALUES(?,?,0)", []any{req.TaskID, encodedDetails}},
	} {
		if _, err := tx.ExecContext(ctx, entry.query, entry.args...); err != nil {
			return err
		}
	}
	for _, key := range resources {
		if _, err := tx.ExecContext(ctx, "INSERT INTO flash_resource_holds VALUES(?,?,'active',?)", key, req.TaskID, now); err != nil {
			return err
		}
	}
	return nil
}

func saveFlashPrepare(ctx context.Context, tx *sql.Tx, d flashPrepareDetails) error {
	raw, err := json.Marshal(d)
	if err != nil {
		return err
	}
	if len(raw) > 65536 {
		return &QueueFailure{413, "USB storage inventory receipt is too large"}
	}
	_, err = tx.ExecContext(ctx, "UPDATE flash_details SET document=? WHERE task_id=?", string(raw), d.Attempt)
	return err
}

func issueFlashPrepare(ctx context.Context, tx *sql.Tx, req flashPrepareRequest, d flashPrepareDetails, client string, now float64) error {
	if d.Issued {
		return flashPrepareStale
	}
	probe := d.attachment(req.Proof, req.Actor, client)
	if _, endpoint, err := probeSelectedTarget(ctx, tx, probe); err != nil || endpoint != d.Endpoint {
		if err != nil {
			return err
		}
		return flashPrepareStale
	}
	if err := permitProbeBoard(ctx, tx, probe, now); err != nil {
		return err
	}
	if d.Chip == "k1" {
		// A new read invalidates the cached GPT even if the USB generation
		// didn't change. Keep the loader available for a retry on failure.
		if _, err := tx.ExecContext(ctx, `UPDATE flash_targets SET document=json_remove(document,'$.inspection')
			WHERE id=? AND generation=?`, d.TargetID, d.Generation); err != nil {
			return err
		}
	}
	d.Issued, d.Cleanup = true, false
	if err := saveFlashPrepare(ctx, tx, d); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE tasks SET result=json_set(result,'$._task_outcome','issued'),updated=? WHERE id=?`,
		now, d.Attempt)
	return err
}

func (d flashPrepareDetails) inventoryLoader() flashPreviewBinding {
	return flashPreviewBinding{Marker: flashPreviewMarker, Attempt: d.Attempt, Serial: d.Serial, TargetID: d.TargetID,
		Generation: d.Generation, Endpoint: d.Endpoint, Fingerprint: d.BootROMFingerprint, Revision: 1,
		Issued: d.Issued, BootROM: d.BootROMFingerprint != "", Chip: d.Chip, AdmittedAt: d.AdmittedAt,
		UARTLink: d.UARTLink, FinalGeneration: d.FinalGeneration, FinalEndpoint: d.FinalEndpoint,
		FinalFingerprint: d.FinalFingerprint}
}

func handoffFlashPrepare(ctx context.Context, tx *sql.Tx, req flashPrepareRequest, d flashPrepareDetails, client string, now float64) (string, error) {
	prepared, err := stagePreparedLoader(ctx, tx, workspaceLoaderRequest(req), d.inventoryLoader(), client, now)
	if errors.Is(err, flashPreviewStale) {
		return "", flashPrepareStale
	}
	if err != nil {
		return "", err
	}
	d.FinalGeneration, d.FinalEndpoint, d.FinalFingerprint = prepared.selected()
	d.Device = json.RawMessage(req.Selector)
	return d.FinalGeneration, saveFlashPrepare(ctx, tx, d)
}

func displaceFlashTargets(ctx context.Context, tx *sql.Tx, d flashPrepareDetails, final stationflash.Observation) error {
	endpoint := final.Endpoint
	var held bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM flash_targets f
		JOIN flash_resource_holds h ON h.resource='flash-target:'||f.id WHERE f.id<>?
		AND json_extract(f.document,'$.endpoint')=? AND coalesce(json_extract(f.document,'$.superseded_by'),'')='')`,
		d.TargetID, endpoint).Scan(&held); err != nil {
		return err
	}
	if held {
		return flashPrepareBusy
	}
	var replaced bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM flash_targets
		WHERE id<>? AND json_extract(document,'$.endpoint')=? AND present=1 AND seen>=?
		AND coalesce(json_extract(document,'$.superseded_by'),'')=''
		AND coalesce(json_extract(document,'$.fingerprint'),'')<>?)`,
		d.TargetID, endpoint, d.AdmittedAt, final.Fingerprint).Scan(&replaced); err != nil {
		return err
	}
	if replaced {
		return flashPrepareStale
	}
	const peers = " id<>? AND json_extract(document,'$.endpoint')=? AND coalesce(json_extract(document,'$.superseded_by'),'')=''"
	if _, err := tx.ExecContext(ctx, `UPDATE flash_targets SET present=0,document=json_set(document,'$.superseded_by',?)
		WHERE`+peers+` AND EXISTS(SELECT 1 FROM task_flash_targets x WHERE x.target_id=flash_targets.id)`,
		d.TargetID, d.TargetID, endpoint); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM flash_targets WHERE`+peers+
		` AND NOT EXISTS(SELECT 1 FROM task_flash_targets x WHERE x.target_id=flash_targets.id)`, d.TargetID, endpoint)
	return err
}

func inventoryTarget(ctx context.Context, tx *sql.Tx, req flashPrepareRequest, d flashPrepareDetails, now float64) (flashPreviewTarget, error) {
	var target flashPreviewTarget
	if d.FinalGeneration != "" {
		// Publish only inside the successful finish transaction. A concurrent
		// replacement or lease change invalidates the read and its capabilities.
		protocol := k3ReadyRamProtocol
		if d.Chip == "k1" {
			protocol = k1NORWorkspaceProtocol
		}
		_, err := publishPreparedLoader(ctx, tx, workspaceLoaderRequest(req), d.inventoryLoader(), req.ClientID, now, protocol)
		if err != nil {
			var failure *QueueFailure
			if errors.As(err, &failure) {
				return target, flashPrepareStale
			}
			return target, err
		}
	}
	probe := d.attachment(req.Proof, req.Actor, req.ClientID)
	if d.Chip == "k1" && d.FinalGeneration == "" {
		if req.Generation != probe.Generation {
			return target, flashPrepareStale
		}
		if err := permitProbeBoard(ctx, tx, probe, now); err != nil {
			var denied *QueueFailure
			if errors.As(err, &denied) {
				return target, flashPrepareStale
			}
			return target, err
		}
	}
	selected, _, err := probeSelectedTarget(ctx, tx, probe)
	if err != nil {
		return target, err
	}
	if json.Unmarshal(selected.Document, &target) != nil {
		return target, flashPrepareInvalid
	}
	if target.Profile.Chip != d.Chip || target.Profile.ID != "auto-spacemit-gpt-v1" || !target.ready() ||
		d.Chip == "k1" && (target.Mode != "loader" || target.Profile.RAMProtocol != "") {
		return target, flashPrepareStale
	}
	if d.Removable {
		if !stationflash.ValidCardInventory(req.Inventory, d.Chip, d.Serial, probe.Generation) ||
			d.Chip == "k1" && target.Identity.LoaderVersion != stationflash.K1DiskVersion ||
			d.Chip == "k3" && target.Profile.RAMProtocol != k3ReadyRamProtocol {
			return target, flashPrepareInvalid
		}
		_, err = tx.ExecContext(ctx, `UPDATE flash_targets SET document=json_set(document,'$.removable_media',json(?)) WHERE id=? AND generation=?`, string(req.Inventory), d.TargetID, probe.Generation)
		return target, err
	}
	if d.Chip == "k1" {
		// Publish only the checked read-only projection, in the same
		// transaction as the task result and any BootROM handoff.
		_, err = tx.ExecContext(ctx, `UPDATE flash_targets SET document=json_set(document,
			'$.inspection',json_object('storages',json_extract(?, '$.storages'))) WHERE id=? AND generation=?`,
			string(req.Inventory), d.TargetID, probe.Generation)
		return target, err
	}
	return target, nil
}

func finishFlashPrepare(ctx context.Context, tx *sql.Tx, req flashPrepareRequest, d flashPrepareDetails, state string, now float64) error {
	outcome := "not-issued"
	if d.Issued {
		outcome = "unknown"
	}
	if req.Workspace != "" {
		d.Workspace = req.Workspace
	}
	if state == "completed" {
		var inventory struct {
			Removable            bool   `json:"removable"`
			ReadOnly             bool   `json:"read_only"`
			FullBackup           *bool  `json:"full_backup"`
			BootPriorityEditable bool   `json:"boot_priority_editable"`
			PrioritySource       string `json:"priority_source"`
		}
		if !d.Issued || !req.Cleanup || d.BootROMFingerprint != "" && d.FinalGeneration == "" ||
			json.Unmarshal(req.Inventory, &inventory) != nil || inventory.Removable != d.Removable ||
			d.Chip == "k1" && !inventory.Removable && !stationflash.ValidK1Inventory(req.Inventory) ||
			!inventory.ReadOnly || inventory.FullBackup == nil || *inventory.FullBackup ||
			inventory.BootPriorityEditable && !validBootPrioritySource(inventory.PrioritySource) {
			return flashPrepareInvalid
		}
		target, err := inventoryTarget(ctx, tx, req, d, now)
		if err != nil {
			if !errors.Is(err, flashProbeStale) && !errors.Is(err, flashPrepareStale) {
				return err
			}
			state, req.Error = "failed", flashPrepareStale.Detail
		} else {
			if inventory.BootPriorityEditable {
				if _, err := flashPrioritySelector(target.Device); err != nil ||
					target.Profile.Chip != "k3" || target.Profile.ID != "auto-spacemit-gpt-v1" ||
					target.Profile.RAMProtocol != k3ReadyRamProtocol {
					return flashPrepareInvalid
				}
			}
			d.Device, d.Inventory, outcome = target.Device, req.Inventory, "observed"
		}
	}
	d.Cleanup, d.Recovery = req.Cleanup, !req.Cleanup
	if err := saveFlashPrepare(ctx, tx, d); err != nil {
		return err
	}
	generation := d.Generation
	if d.FinalGeneration != "" {
		generation = d.FinalGeneration
	}
	result := map[string]any{"_task_outcome": outcome, "write_result": "not-started", "target_generation": generation}
	if len(d.Inventory) != 0 {
		result["storage_inventory"] = d.Inventory
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE tasks SET state=?,updated=?,result=?,error=? WHERE id=?",
		state, now, string(raw), req.Error, d.Attempt); err != nil {
		return err
	}
	return finishBoardHolds(ctx, tx, d.Attempt, now, req.Cleanup)
}

func appendFlashPrepareEvent(ctx context.Context, tx *sql.Tx, id string, raw json.RawMessage, now float64) error {
	var event struct {
		Kind  string `json:"event"`
		Phase string `json:"phase"`
		Done  int64  `json:"done"`
		Total int64  `json:"total"`
	}
	if json.Unmarshal(raw, &event) != nil || event.Kind == "" || len(event.Kind) > 80 || len(event.Phase) > 120 {
		return flashPrepareInvalid
	}
	var cursor int64
	if err := tx.QueryRowContext(ctx, `UPDATE flash_details SET next_event=next_event+1
		WHERE task_id=? RETURNING next_event`, id).Scan(&cursor); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO flash_events VALUES(?,?,?)", id, cursor, string(raw)); err != nil {
		return err
	}
	switch event.Kind {
	case "command", "command-limit", "loader-material", "firmware-skipped", "usb-link",
		"executor-start", "executor-end", "executor-error", "host-usb", "sequence-step":
		// Executor audit records outlive progress, as in FlashStore.append_event.
		return nil
	default:
		if _, err := tx.ExecContext(ctx, `DELETE FROM flash_events WHERE task_id=? AND cursor<=?
			AND coalesce(json_extract(document,'$.event'),'') NOT IN
			('command','command-limit','loader-material','firmware-skipped','usb-link',
			 'executor-start','executor-end','executor-error','host-usb','sequence-step')`, id, cursor-256); err != nil {
			return err
		}
	}
	if event.Phase != "" && event.Done >= 0 && (event.Done <= event.Total ||
		event.Total == 0 && event.Phase == "reading-system-metadata") {
		_, err := tx.ExecContext(ctx, `UPDATE tasks SET progress=json_object('phase',?,'done',?,'total',?),updated=? WHERE id=?`,
			event.Phase, event.Done, event.Total, now, id)
		return err
	}
	return nil
}

func recoverFlashPrepare(ctx context.Context, tx *sql.Tx, req flashPrepareRequest, d flashPrepareDetails, state string, now float64) error {
	reason := strings.TrimSpace(req.Reason)
	if !req.Stopped || req.WorkerActive || req.Attempt != d.Attempt || req.TargetID != d.TargetID ||
		state == "running" || state == "queued" || reason == "" || len(reason) > 2048 ||
		strings.ContainsFunc(reason, func(char rune) bool { return char < 32 || char >= 127 && char <= 159 }) {
		return flashPrepareStale
	}
	if d.Recovered != nil {
		original, err := manualRecoveryHolds(ctx, tx, d.Attempt)
		if err == nil && len(original) != 0 {
			return flashPrepareBusy
		}
		return err
	}
	if !d.Recovery || d.Cleanup {
		return flashPrepareStale
	}
	if err := d.validateHolds(ctx, tx, "recovery"); err != nil {
		return err
	}
	d.Cleanup, d.Recovery = true, false
	d.Recovered = &flashProbeRecovery{Attempt: d.Attempt, Reason: reason, Actor: req.Actor, At: now, Stopped: true}
	if err := saveFlashPrepare(ctx, tx, d); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE tasks SET updated=? WHERE id=?", now, d.Attempt); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO events(serial,ts,actor,action,detail)
		VALUES(?,?,?,'flash-recovery-confirmed',?)`, d.Serial, now, req.Actor, d.Attempt+": "+reason); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, "DELETE FROM flash_resource_holds WHERE task_id=? AND state='recovery'", d.Attempt)
	if err != nil {
		return err
	}
	released, err := result.RowsAffected()
	if err == nil && released != int64(len(d.resources())) {
		return flashPrepareBusy
	}
	return err
}

func flashPrepareJournal(ctx context.Context, db *sql.Conn, req flashPrepareRequest) (flashPrepareReply, error) {
	if strings.HasPrefix(req.Action, "calibrate-") {
		return flashCalibrationJournal(ctx, db, req)
	}
	if strings.HasPrefix(req.Action, "priority-") {
		return flashPriorityJournal(ctx, db, req)
	}
	if strings.HasPrefix(req.Action, "ram-") {
		return ramBootJournal(ctx, db, req)
	}
	if strings.HasPrefix(req.Action, "execute-") {
		return flashExecuteJournal(ctx, db, req)
	}
	if strings.HasPrefix(req.Action, "stream-") {
		return flashStreamJournal(ctx, db, req)
	}
	if req.Actor != "web" && (!boardGrantActor.MatchString(req.Actor) ||
		(req.Action == "accept" || req.Action == "recover") && !req.Maintainer) {
		return flashPrepareReply{}, &QueueFailure{403, "USB storage inventory requires a board maintainer grant"}
	}
	if req.Action != "match" && !taskReceiptID.MatchString(req.TaskID) || len(req.Error) > 2048 ||
		len(req.Selector) > 2048 || len(req.Event) > 8192 || len(req.Inventory) > 65536 || len(req.Observation) > 64<<10 ||
		req.Workspace != "" && (len(req.Workspace) > 4096 || !filepath.IsAbs(req.Workspace) || strings.ContainsRune(req.Workspace, 0)) {
		return flashPrepareReply{}, flashPrepareInvalid
	}
	return boardTransaction(ctx, db, func(tx *sql.Tx) (flashPrepareReply, error) {
		now := desktopJournalTime()
		switch req.Action {
		case "match":
			id, err := findFlashPrepareRequest(ctx, tx, req)
			return flashPrepareReply{TaskID: id}, err
		case "accept":
			return acceptFlashPrepare(ctx, tx, req, now)
		}
		actor := req.Actor
		if req.Actor == "web" && req.Action == "recover" {
			actor = ""
		}
		d, state, client, cancelled, err := readFlashPrepare(ctx, tx, req.TaskID, actor)
		if err != nil {
			return flashPrepareReply{}, err
		}
		changed := true
		reply := flashPrepareReply{Changed: &changed}
		switch req.Action {
		case "events":
			events, err := readFlashEvents(ctx, tx, d.Attempt, req.After)
			return flashPrepareReply{Events: &events}, err
		case "recover":
			if !matchesScopedFlashRecovery(req.Actor, req.Serial, req.Generation, d.Serial, d.Generation, d.FinalGeneration) {
				return flashPrepareReply{}, flashPrepareStale
			}
			reply.Workspace = d.Workspace
			return reply, recoverFlashPrepare(ctx, tx, req, d, state, now)
		}
		if state != "running" {
			return flashPrepareReply{}, flashPrepareStale
		}
		if err := d.validateHolds(ctx, tx, "active"); err != nil {
			return flashPrepareReply{}, err
		}
		if cancelled && req.Action != "finish" {
			return flashPrepareReply{}, &QueueFailure{409, "task cancelled"}
		}
		switch req.Action {
		case "issue":
			err = issueFlashPrepare(ctx, tx, req, d, client, now)
		case "check":
			generation := d.attachment(req.Proof, req.Actor, client)
			if !d.Issued || generation.Generation != req.Generation {
				return flashPrepareReply{}, flashPrepareStale
			}
			if _, _, err = probeSelectedTarget(ctx, tx, generation); err == nil {
				err = permitProbeBoard(ctx, tx, generation, now)
			}
		case "workspace":
			if !d.Issued || req.Workspace == "" || d.Workspace != "" && d.Workspace != req.Workspace {
				return flashPrepareReply{}, flashPrepareStale
			}
			d.Workspace = req.Workspace
			err = saveFlashPrepare(ctx, tx, d)
		case "handoff":
			reply.Generation, err = handoffFlashPrepare(ctx, tx, req, d, client, now)
		case "event":
			if !d.Issued {
				return flashPrepareReply{}, flashPrepareStale
			}
			err = appendFlashPrepareEvent(ctx, tx, d.Attempt, req.Event, now)
		case "finish":
			next := "completed"
			if req.Cancelled || cancelled && req.Error == "" {
				next = "cancelled"
			} else if req.Error != "" {
				next = "failed"
			}
			req.ClientID = client
			err = finishFlashPrepare(ctx, tx, req, d, next, now)
		default:
			return flashPrepareReply{}, flashPrepareInvalid
		}
		return reply, err
	})
}
