package stationtask

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"regexp"
	"strings"

	"decklab/mcp-gateway/internal/stationflash"
)

const flashEEPROMMarker = "native-flash-eeprom-read-v1"
const flashEEPROMRead = "eeprom-read"
const flashEEPROMSave = "eeprom-save"

var flashEEPROMInvalid = &QueueFailure{400, "invalid USB EEPROM read request"}
var flashEEPROMStale = &QueueFailure{409, "USB EEPROM read task or attachment changed"}
var flashEEPROMSerial = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{5,31}$`)
var flashEEPROMDummySerial = regexp.MustCompile(`^(?:0x[0f]+|0+|f+)$`)
var flashEEPROMDuplicate = &QueueFailure{409, "this serial is already assigned to a live or conflicting board"}
var flashEEPROMReadRequired = &QueueFailure{409, "read this USB port's current EEPROM before saving"}
var flashEEPROMMAC = regexp.MustCompile(`^(?:[0-9a-fA-F]{2}:){5}[0-9a-fA-F]{2}$`)

type flashEEPROMBinding struct {
	Parent           string              `json:"parent_task_id,omitempty"`
	ExpectedSerial   string              `json:"expected_serial,omitempty"`
	UnboundRead      bool                `json:"unbound_identity_read,omitempty"`
	Marker           string              `json:"native_eeprom"`
	Operation        string              `json:"operation"`
	Target           string              `json:"target_id"`
	Generation       string              `json:"target_generation"`
	Endpoint         string              `json:"usb_endpoint"`
	Fingerprint      string              `json:"selector_digest"`
	Attempt          string              `json:"attempt_id"`
	AcceptedAt       float64             `json:"reserved_at"`
	Issued           bool                `json:"dispatch_issued"`
	Chip             string              `json:"bootrom_chip,omitempty"`
	FinalGeneration  string              `json:"prepared_target_generation,omitempty"`
	FinalEndpoint    string              `json:"prepared_usb_endpoint,omitempty"`
	LoaderSerial     string              `json:"prepared_serial,omitempty"`
	FinalFingerprint string              `json:"prepared_selector_digest,omitempty"`
	Cleanup          bool                `json:"cleanup_confirmed"`
	Recovery         bool                `json:"recovery_required"`
	Workspace        string              `json:"workspace,omitempty"`
	Recovered        *flashProbeRecovery `json:"recovery_confirmation,omitempty"`
	*FlashEEPROMChange
}

type FlashEEPROMChange struct {
	ReadID         string `json:"read_id"`
	Field          string `json:"field"`
	Before         string `json:"before"`
	After          string `json:"after"`
	ExpectedDigest string `json:"expected_digest"`
	Unchanged      string `json:"unchanged_field_value"`
}

func validLoaderSerial(sn string) bool {
	return validRegistrySerial(sn) && sequenceBoardSerial(sn) != ""
}

func (d flashEEPROMBinding) saving() bool {
	return d.Operation == flashEEPROMSave
}

func (d flashEEPROMBinding) valid(id string) bool {
	if d.Marker != flashEEPROMMarker || d.Attempt != id || !taskReceiptID.MatchString(d.Target) ||
		!taskReceiptID.MatchString(d.Generation) || !validFlashPrepareEndpoint(d.Endpoint) ||
		!desktopDigest.MatchString(d.Fingerprint) || d.AcceptedAt <= 0 ||
		d.UnboundRead && (d.Operation != flashEEPROMRead || d.Parent != "" || d.ExpectedSerial != "") ||
		d.Parent != "" && (d.saving() || !taskReceiptID.MatchString(d.Parent)) ||
		d.ExpectedSerial != "" && (d.saving() || d.Parent != "" || !validRegistrySerial(d.ExpectedSerial)) {
		return false
	}
	if d.FinalEndpoint != "" || d.LoaderSerial != "" {
		if d.saving() || d.Chip != "k3" || d.Parent != "" || d.FinalGeneration == "" ||
			!validFlashPrepareEndpoint(d.FinalEndpoint) || d.FinalEndpoint == d.Endpoint ||
			!validLoaderSerial(d.LoaderSerial) ||
			d.ExpectedSerial != "" && d.ExpectedSerial != d.LoaderSerial {
			return false
		}
	}
	if d.saving() {
		change := d.FlashEEPROMChange
		if change == nil || !taskReceiptID.MatchString(change.ReadID) || change.Before == change.After ||
			!desktopDigest.MatchString(change.ExpectedDigest) || d.Chip != "" || d.Workspace != "" ||
			!validFlashEEPROMChange(change.Field, change.After) {
			return false
		}
		if d.Issued {
			return taskReceiptID.MatchString(d.FinalGeneration) && d.FinalGeneration != d.Generation && d.FinalFingerprint == d.Fingerprint
		}
		return d.FinalGeneration == "" && d.FinalFingerprint == ""
	}
	return d.Operation == flashEEPROMRead && d.FlashEEPROMChange == nil &&
		(d.Chip == "" || d.Issued && (d.Chip == "k1" || d.Chip == "k3")) &&
		(d.FinalGeneration == "" && d.FinalFingerprint == "" ||
			d.Chip != "" && taskReceiptID.MatchString(d.FinalGeneration) && d.FinalGeneration != d.Generation &&
				desktopDigest.MatchString(d.FinalFingerprint))
}

func (d flashEEPROMBinding) holds() flashPrepareDetails {
	return flashPrepareDetails{TargetID: d.Target, Serial: d.ExpectedSerial, Attempt: d.Attempt,
		Endpoint: d.Endpoint, FinalEndpoint: d.FinalEndpoint, AdmittedAt: d.AcceptedAt}
}

func (d flashEEPROMBinding) resources() []string {
	return d.holds().resources()
}

func (d flashEEPROMBinding) attachment() (string, string) {
	if d.FinalGeneration != "" {
		return d.FinalGeneration, d.FinalFingerprint
	}
	return d.Generation, d.Fingerprint
}

func validFlashEEPROMQueueRow(id, document string) bool {
	var receipt flashEEPROMBinding
	return json.Unmarshal([]byte(document), &receipt) == nil && receipt.valid(id)
}

func flashEEPROMSelector(raw string) (stationflash.Observation, string, error) {
	selected, err := normalizeObservedFlashDevice(flashObservation{Selector: raw})
	var selector flashUSBSelector
	if err != nil || json.Unmarshal([]byte(raw), &selector) != nil || selector.VendorID == nil ||
		*selector.VendorID != 0x361c || selector.USBAddress == nil {
		return selected, "", flashEEPROMInvalid
	}
	digest, err := flashExecuteFingerprint(raw)
	return selected, digest, err
}

func readFlashEEPROMTarget(ctx context.Context, tx *sql.Tx, id string) (flashObservationRow, json.RawMessage, string, string, error) {
	var row flashObservationRow
	err := row.scan(tx.QueryRowContext(ctx, "SELECT "+flashObservedColumns+" FROM flash_targets f WHERE f.id=?", id))
	if errors.Is(err, sql.ErrNoRows) {
		err = flashEEPROMStale
	}
	if err != nil {
		return row, nil, "", "", err
	}
	var data struct {
		Device     json.RawMessage `json:"device"`
		Endpoint   string          `json:"endpoint"`
		Superseded string          `json:"superseded_by"`
	}
	if json.Unmarshal(row.Document, &data) != nil || data.Superseded != "" {
		return row, nil, "", "", flashEEPROMStale
	}
	selected, digest, err := flashEEPROMSelector(string(data.Device))
	if err != nil || selected.Endpoint != data.Endpoint {
		return row, nil, "", "", flashEEPROMStale
	}
	return row, data.Device, data.Endpoint, digest, nil
}

func checkFlashEEPROMTarget(ctx context.Context, tx *sql.Tx, d flashEEPROMBinding) (json.RawMessage, error) {
	generation, fingerprint := d.attachment()
	row, device, endpoint, digest, err := readFlashEEPROMTarget(ctx, tx, d.Target)
	if err != nil {
		return nil, err
	}
	want := d.Endpoint
	if d.FinalEndpoint != "" {
		want = d.FinalEndpoint
	}
	if !row.Present || row.Generation != generation || endpoint != want || digest != fingerprint {
		return nil, flashEEPROMStale
	}
	return device, flashEndpointAvailable(ctx, tx, endpoint, d.Attempt)
}

func findFlashEEPROMRequest(ctx context.Context, tx *sql.Tx, req flashPrepareRequest) (*string, error) {
	if !requestIDPattern.MatchString(req.RequestID) || !desktopDigest.MatchString(req.InputDigest) {
		return nil, flashEEPROMInvalid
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
	if digest != req.InputDigest || kind != flashProbeKind || operation != req.EEPROMOperation {
		return nil, boardRequestConflict()
	}
	return &id, nil
}

func acceptFlashEEPROM(ctx context.Context, tx *sql.Tx, req flashPrepareRequest, now float64) (flashPrepareReply, error) {
	row, _, endpoint, digest, err := readFlashEEPROMTarget(ctx, tx, req.TargetID)
	if err != nil {
		return flashPrepareReply{}, err
	}
	_, selection, err := flashEEPROMSelector(req.Selector)
	if err != nil {
		return flashPrepareReply{}, err
	}
	if !row.Present || row.Generation != req.Generation || digest != selection {
		return flashPrepareReply{}, flashEEPROMStale
	}
	if req.UnboundRead {
		// The same generation may have been identified since admission began.
		// Requiring a new bound request preserves the board's lease checks.
		if row.Serial != nil && *row.Serial != "" {
			return flashPrepareReply{}, flashEEPROMStale
		}
	} else if (req.Actor != "web" || req.Maintainer) && (req.Serial == "" || row.Serial == nil || *row.Serial != req.Serial) {
		return flashPrepareReply{}, flashEEPROMStale
	}
	if req.Serial != "" {
		if row.Serial != nil && *row.Serial != "" && *row.Serial != req.Serial {
			return flashPrepareReply{}, flashEEPROMStale
		}
		if err := permitProbeBoard(ctx, tx, flashProbeRequest{
			Serial: req.Serial, Actor: req.Actor, ClientID: req.ClientID, Proof: req.Proof,
		}, now); err != nil {
			return flashPrepareReply{}, err
		}
		if err := boardLeaseIdle(ctx, tx, req.Serial); err != nil {
			return flashPrepareReply{}, err
		}
	}
	if err := flashEndpointAvailable(ctx, tx, endpoint, req.TaskID); err != nil {
		return flashPrepareReply{}, err
	}
	for _, resource := range []string{"flash-target:" + req.TargetID, "flash-usb:local:" + endpoint} {
		var held bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM flash_resource_holds WHERE resource=?)", resource).Scan(&held); err != nil {
			return flashPrepareReply{}, err
		}
		if held {
			return flashPrepareReply{}, flashProbeHeld
		}
	}
	if req.ParentTaskID != "" {
		if req.EEPROMOperation != flashEEPROMRead {
			return flashPrepareReply{}, flashEEPROMInvalid
		}
		usbOnly, err := usbOnlyDownloadParent(ctx, tx, req.ParentTaskID)
		if err != nil {
			return flashPrepareReply{}, err
		}
		if usbOnly {
			err = prepareUSBOnlyDownloadEEPROM(ctx, tx, req)
		} else {
			var batch bool
			batch, err = identifyBatchParent(ctx, tx, req.ParentTaskID)
			if err == nil {
				if batch {
					err = prepareBatchEEPROM(ctx, tx, req)
				} else {
					err = prepareSlotEEPROM(ctx, tx, req)
				}
			}
		}
		if err != nil {
			return flashPrepareReply{}, err
		}
	}
	d := flashEEPROMBinding{Marker: flashEEPROMMarker, Operation: req.EEPROMOperation, Target: req.TargetID,
		Generation: req.Generation, Endpoint: endpoint, Fingerprint: digest, Attempt: req.TaskID, AcceptedAt: now,
		Cleanup: true, Parent: req.ParentTaskID, ExpectedSerial: req.Serial, UnboundRead: req.UnboundRead}
	if d.saving() {
		d.FlashEEPROMChange, err = selectFlashEEPROMChange(ctx, tx, d, req)
		if err != nil {
			return flashPrepareReply{}, err
		}
	}
	details, err := json.Marshal(d)
	if err != nil {
		return flashPrepareReply{}, err
	}
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO tasks VALUES(?,'flash-inspect',?,?,'running',json_object('phase',?),
			'{"_task_outcome":"not-issued","cleanup_confirmed":true,"write_result":"not-started"}','',?,?,0)`,
			[]any{req.TaskID, req.Actor, req.ClientID, d.Operation + "-pending", now, now}},
		{"INSERT INTO task_flash_targets VALUES(?,?,?)", []any{req.TaskID, req.TargetID, req.Generation}},
		{"INSERT INTO flash_requests VALUES(?,?,?,?)", []any{req.Actor, req.RequestID, req.InputDigest, req.TaskID}},
		{"INSERT INTO flash_details VALUES(?,?,0)", []any{req.TaskID, string(details)}},
	} {
		if _, err := tx.ExecContext(ctx, statement.query, statement.args...); err != nil {
			return flashPrepareReply{}, err
		}
	}
	for _, resource := range d.resources() {
		if _, err := tx.ExecContext(ctx, "INSERT INTO flash_resource_holds VALUES(?,?,'active',?)", resource, req.TaskID, now); err != nil {
			return flashPrepareReply{}, err
		}
	}
	if d.ExpectedSerial != "" {
		if _, err := tx.ExecContext(ctx, "INSERT INTO task_board_targets VALUES(?,?)", req.TaskID, d.ExpectedSerial); err != nil {
			return flashPrepareReply{}, err
		}
	}
	// A standalone EEPROM task that boots a loader from BootROM changes USB
	// enumeration. A child read was admitted by its identification parent, so
	// it takes no hold and ignores its parent's exclusive hold.
	if req.ParentTaskID != "" {
		if err := requireUSBEnumerationIdle(ctx, tx, req.TaskID, req.ParentTaskID, false); err != nil {
			return flashPrepareReply{}, err
		}
	} else {
		var target struct {
			Mode string `json:"mode"`
		}
		if json.Unmarshal(row.Document, &target) == nil && target.Mode == "bootrom" {
			if err := claimUSBEnumeration(ctx, tx, req.TaskID, "", false, now); err != nil {
				return flashPrepareReply{}, err
			}
		}
	}
	replayed := false
	return flashPrepareReply{TaskID: &req.TaskID, Replayed: &replayed}, nil
}

func validFlashEEPROMChange(field, value string) bool {
	switch field {
	case "serial":
		lower := strings.ToLower(value)
		return flashEEPROMSerial.MatchString(value) && lower != "unknown" && lower != "0123456789abcdef" &&
			!flashEEPROMDummySerial.MatchString(lower)
	case "mac":
		if !flashEEPROMMAC.MatchString(value) {
			return false
		}
		mac, err := net.ParseMAC(value)
		return err == nil && len(mac) == 6 && mac[0]&1 == 0 && mac.String() != "00:00:00:00:00:00"
	default:
		return false
	}
}

func selectFlashEEPROMChange(ctx context.Context, tx *sql.Tx, d flashEEPROMBinding, req flashPrepareRequest) (*FlashEEPROMChange, error) {
	if !taskReceiptID.MatchString(req.ReadID) || !validFlashEEPROMChange(req.Field, req.Value) {
		return nil, flashEEPROMInvalid
	}
	var raw string
	err := tx.QueryRowContext(ctx, `SELECT t.result FROM tasks t JOIN flash_details d ON t.id=d.task_id
		WHERE t.id=? AND t.kind='flash-inspect' AND t.actor='web' AND t.state='completed'
		  AND json_extract(d.document,'$.operation')='eeprom-read'
		  AND EXISTS(SELECT 1 FROM task_flash_targets f WHERE f.task_id=t.id AND f.target_id=?)`,
		req.ReadID, d.Target).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, flashEEPROMReadRequired
	}
	if err != nil {
		return nil, err
	}
	var binding struct {
		Outcome    string          `json:"_task_outcome"`
		Operation  string          `json:"operation"`
		Target     string          `json:"target_id"`
		Generation string          `json:"target_generation"`
		USB        json.RawMessage `json:"usb"`
	}
	data, ok := checkedFlashEEPROMContents(json.RawMessage(raw))
	if !ok || json.Unmarshal([]byte(raw), &binding) != nil || binding.Outcome != "observed" ||
		binding.Operation != flashEEPROMRead || binding.Target != d.Target || binding.Generation != d.Generation {
		return nil, flashEEPROMReadRequired
	}
	_, digest, err := flashEEPROMSelector(string(binding.USB))
	if err != nil || digest != d.Fingerprint {
		return nil, flashEEPROMReadRequired
	}
	change := &FlashEEPROMChange{ReadID: req.ReadID, Field: req.Field, Before: *data.Serial, After: req.Value,
		ExpectedDigest: data.Digest, Unchanged: *data.MAC}
	if req.Field == "mac" {
		change.Before, change.After, change.Unchanged = *data.MAC, strings.ToLower(req.Value), *data.Serial
	}
	if change.Before == change.After {
		return nil, &QueueFailure{409, "EEPROM value already matches the requested change"}
	}
	if err := permitFlashEEPROMChange(ctx, tx, d, *change, req.LiveSerialAvailable); err != nil {
		return nil, err
	}
	return change, nil
}

func permitFlashEEPROMChange(ctx context.Context, tx *sql.Tx, d flashEEPROMBinding, change FlashEEPROMChange,
	liveSerialAvailable *bool) error {
	if change.Field != "serial" {
		return nil
	}
	if liveSerialAvailable == nil || !*liveSerialAvailable {
		return flashEEPROMDuplicate
	}
	var duplicate bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM identity_conflicts WHERE serial=?)
		OR EXISTS(SELECT 1 FROM sessions WHERE serial=? AND ended IS NULL)
		OR EXISTS(SELECT 1 FROM flash_targets f WHERE f.id<>? AND f.present=1 AND f.serial=?
			AND coalesce(json_extract(f.document,'$.superseded_by'),'')='')
		OR EXISTS(SELECT 1 FROM tasks t JOIN flash_details detail ON detail.task_id=t.id
			WHERE t.id<>? AND t.kind='flash-inspect' AND json_extract(detail.document,'$.operation')='eeprom-save'
			  AND json_extract(detail.document,'$.field')='serial' AND json_extract(detail.document,'$.after')=?
			  AND (t.state='running' OR json_extract(detail.document,'$.recovery_required')=1))
		OR EXISTS(SELECT 1 FROM tasks t JOIN flash_targets f
			ON f.id=json_extract(t.result,'$.target_id') AND f.generation=json_extract(t.result,'$.target_generation')
			WHERE t.kind='flash-inspect' AND t.state='completed' AND f.id<>? AND f.present=1
			  AND coalesce(json_extract(f.document,'$.superseded_by'),'')=''
			  AND json_extract(t.result,'$.operation') IN ('eeprom-read','eeprom-save')
			  AND json_extract(t.result,'$.serial')=?)`,
		change.After, change.After, d.Target, change.After, d.Attempt, change.After, d.Target, change.After).Scan(&duplicate)
	if err != nil {
		return err
	}
	if duplicate {
		return flashEEPROMDuplicate
	}
	return nil
}

func issueFlashEEPROMSave(ctx context.Context, tx *sql.Tx, d flashEEPROMBinding, req flashPrepareRequest,
	device json.RawMessage, reply flashPrepareReply, now float64) (flashPrepareReply, error) {
	if err := permitFlashEEPROMChange(ctx, tx, d, *d.FlashEEPROMChange, req.LiveSerialAvailable); err != nil {
		return flashPrepareReply{}, err
	}
	attachment, _, err := flashEEPROMSelector(string(device))
	if err != nil {
		return flashPrepareReply{}, err
	}
	next, err := stationflash.Plan(stationflash.Snapshot{Observed: []stationflash.Observation{attachment},
		Stored: []stationflash.StoredTarget{{Observation: stationflash.Observation{Endpoint: d.Endpoint},
			ID: d.Target, Generation: d.Generation}}})
	if err != nil {
		return flashPrepareReply{}, err
	}
	d.FinalGeneration, d.FinalFingerprint = next[0].Generation, d.Fingerprint
	d.Issued, d.Cleanup = true, false
	document, err := json.Marshal(map[string]any{
		"device": device, "endpoint": d.Endpoint, "fingerprint": attachment.Fingerprint,
		"mode": "loader", "supported": false, "preparable": false, "reason": "EEPROM identity update invalidated prior inspection",
	})
	if err != nil {
		return flashPrepareReply{}, err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE flash_targets SET generation=?,serial=NULL,document=?,seen=? WHERE id=?",
		d.FinalGeneration, string(document), now, d.Target); err != nil {
		return flashPrepareReply{}, err
	}
	if err := saveFlashEEPROM(ctx, tx, d); err != nil {
		return flashPrepareReply{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE tasks SET updated=?,progress='{"phase":"writing-eeprom"}',
		result='{"_task_outcome":"issued","cleanup_confirmed":false,"write_result":"partial-or-unknown"}' WHERE id=?`,
		now, d.Attempt); err != nil {
		return flashPrepareReply{}, err
	}
	reply.Generation, reply.ExpectedDigest, reply.Field, reply.Value = d.FinalGeneration, d.ExpectedDigest, d.Field, d.After
	return reply, nil
}

func finishFlashEEPROMSave(ctx context.Context, tx *sql.Tx, d flashEEPROMBinding, req flashPrepareRequest,
	state string, now float64) error {
	result := map[string]any{"_task_outcome": "not-issued", "cleanup_confirmed": true, "write_result": "not-started"}
	phase := "eeprom-save-stopped"
	if !d.Issued {
		if state == "completed" || !req.Cleanup {
			return flashEEPROMStale
		}
		return storeFlashEEPROMResult(ctx, tx, d, req, result, state, phase, true, now)
	}
	result["_task_outcome"], result["write_result"], result["cleanup_confirmed"] = "unknown", "partial-or-unknown", req.Cleanup
	if req.Error == "" && req.Cleanup && (state == "completed" || state == "cancelled") {
		device, err := checkFlashEEPROMTarget(ctx, tx, d)
		var rejected *QueueFailure
		if err != nil && !errors.As(err, &rejected) {
			return err
		}
		contents, checked := checkedFlashEEPROMContents(req.Result)
		if err == nil && checked && contents.OK != nil && *contents.OK && contents.Verify == "verified" &&
			contents.Digest != d.ExpectedDigest {
			actual, unchanged := *contents.Serial, *contents.MAC
			if d.Field == "mac" {
				actual, unchanged = *contents.MAC, *contents.Serial
			}
			if actual == d.After && unchanged == d.Unchanged {
				result["operation"], result["target_id"], result["target_generation"], result["usb"] =
					d.Operation, d.Target, d.FinalGeneration, device
				result["ok"], result["serial"], result["mac"], result["digest"] =
					true, *contents.Serial, *contents.MAC, contents.Digest
				result["_task_outcome"], result["write_result"], result["verify_result"], result["cleanup_confirmed"] =
					"verified", "completed", "verified", true
				return storeFlashEEPROMResult(ctx, tx, d, req, result, "completed", "eeprom-save-completed", true, now)
			}
		}
	}
	if state == "completed" {
		state = "failed"
	}
	if req.Error == "" {
		req.Error = "EEPROM write could not be verified on the original USB attachment"
	}
	// A stopped helper can leave an unverified change. Keep its reservations
	// until the operator acknowledges the original attempt.
	return storeFlashEEPROMResult(ctx, tx, d, req, result, state, phase, false, now)
}

func readFlashEEPROM(ctx context.Context, tx *sql.Tx, id, expectedActor string) (flashEEPROMBinding, string, bool, error) {
	var d flashEEPROMBinding
	var document, state, actor string
	var cancel, matches bool
	err := tx.QueryRowContext(ctx, `SELECT d.document,t.state,t.actor,t.cancel_requested,
		EXISTS(SELECT 1 FROM task_flash_targets f WHERE f.task_id=t.id
			AND f.target_id=json_extract(d.document,'$.target_id') AND f.generation=json_extract(d.document,'$.target_generation'))
		AND NOT EXISTS(SELECT 1 FROM task_board_targets b WHERE b.task_id=t.id
			AND b.serial<>coalesce(json_extract(d.document,'$.expected_serial'),''))
		AND (json_extract(d.document,'$.expected_serial') IS NULL OR EXISTS(
			SELECT 1 FROM task_board_targets b WHERE b.task_id=t.id AND b.serial=json_extract(d.document,'$.expected_serial')))
		FROM tasks t JOIN flash_details d ON d.task_id=t.id WHERE t.id=? AND t.kind='flash-inspect'
		AND (?='' OR t.actor=?)`, id, expectedActor, expectedActor).
		Scan(&document, &state, &actor, &cancel, &matches)
	if errors.Is(err, sql.ErrNoRows) {
		return d, "", false, &QueueFailure{404, "task not found"}
	}
	if err != nil {
		return d, "", false, err
	}
	if !matches || json.Unmarshal([]byte(document), &d) != nil || !d.valid(id) ||
		actor == "web" && d.UnboundRead ||
		actor != "web" && (!boardGrantActor.MatchString(actor) || d.saving() || d.ExpectedSerial == "" && !d.UnboundRead) {
		return d, "", false, flashEEPROMStale
	}
	return d, state, cancel, nil
}

func saveFlashEEPROM(ctx context.Context, tx *sql.Tx, d flashEEPROMBinding) error {
	encoded, err := json.Marshal(d)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE flash_details SET document=? WHERE task_id=?", string(encoded), d.Attempt)
	return err
}

func recordFlashEEPROMBootROM(ctx context.Context, tx *sql.Tx, d flashEEPROMBinding, raw json.RawMessage) error {
	var observed flashPreviewTarget
	if d.Chip != "" || json.Unmarshal(raw, &observed) != nil || !observed.bootROM() {
		return flashEEPROMStale
	}
	_, digest, err := flashEEPROMSelector(string(observed.Device))
	if err != nil || digest != d.Fingerprint {
		return flashEEPROMStale
	}
	d.Chip = observed.Profile.Chip
	return saveFlashEEPROM(ctx, tx, d)
}

func handoffFlashEEPROM(ctx context.Context, tx *sql.Tx, d flashEEPROMBinding, req flashPrepareRequest, now float64) (string, error) {
	if d.Chip == "" || d.FinalGeneration != "" {
		return "", flashEEPROMStale
	}
	final, digest, err := flashEEPROMSelector(req.Selector)
	if err != nil || digest == d.Fingerprint {
		return "", flashEEPROMStale
	}
	var receipt struct {
		Speed    *int            `json:"usb_link_speed"`
		Prepared bool            `json:"prepared"`
		Checked  bool            `json:"final_checked"`
		Device   json.RawMessage `json:"final_device"`
		Identity struct {
			Serial  string `json:"serialno"`
			EEPROM  string `json:"eeprom-serial"`
			Chip    string `json:"version-IC"`
			Version string `json:"version-bootloader"`
		} `json:"final_identity"`
		Write string `json:"write_result"`
	}
	if json.Unmarshal(req.Result, &receipt) != nil || !receipt.Prepared || !receipt.Checked || receipt.Write != "not-started" ||
		receipt.Speed != nil && (*receipt.Speed < 1 || *receipt.Speed > 6) {
		return "", flashEEPROMStale
	}
	_, receiptDigest, err := flashEEPROMSelector(string(receipt.Device))
	versionSuffix := "-seriald-ram"
	if d.Chip == "k1" {
		versionSuffix = "-decklab-k1-nor"
	}
	if err != nil || receiptDigest != digest || receipt.Identity.Chip == "" ||
		!strings.HasPrefix(receipt.Identity.Version, "U-Boot ") || !strings.HasSuffix(receipt.Identity.Version, versionSuffix) {
		return "", flashEEPROMStale
	}
	row, _, endpoint, current, err := readFlashEEPROMTarget(ctx, tx, d.Target)
	if err != nil {
		return "", err
	}
	if endpoint != d.Endpoint || (row.Generation == d.Generation && current != d.Fingerprint) ||
		(row.Generation != d.Generation && (current != digest || !row.Present || row.Seen < d.AcceptedAt)) {
		return "", flashEEPROMStale
	}
	if final.Endpoint != endpoint {
		// Never follow a different socket on port evidence alone. The
		// executor has matched the SPL serial to the loader EEPROM. Pin
		// that identity through the independent EEPROM read at finish.
		sn := receipt.Identity.EEPROM
		var usb flashUSBSelector
		if d.Chip != "k3" || d.Parent != "" || receipt.Speed == nil || *receipt.Speed < 4 ||
			!validLoaderSerial(sn) || receipt.Identity.Serial != sn ||
			d.ExpectedSerial != "" && d.ExpectedSerial != sn || row.Serial != nil && *row.Serial != "" && *row.Serial != sn ||
			json.Unmarshal(receipt.Device, &usb) != nil || usb.USBSerial != nil && !strings.EqualFold(*usb.USBSerial, sn) {
			return "", flashEEPROMStale
		}
		d.FinalEndpoint, d.LoaderSerial = final.Endpoint, sn
	}
	if err := reserveLoaderEndpoint(ctx, tx, d.holds(), final, now); err != nil {
		return "", err
	}
	planned, err := stationflash.Plan(stationflash.Snapshot{Observed: []stationflash.Observation{final},
		Stored: []stationflash.StoredTarget{{Observation: stationflash.Observation{Endpoint: final.Endpoint},
			ID: d.Target, Generation: row.Generation}}})
	if err != nil {
		return "", err
	}
	d.FinalGeneration, d.FinalFingerprint = planned[0].Generation, digest
	document, err := json.Marshal(map[string]any{
		"device": json.RawMessage(req.Selector), "endpoint": final.Endpoint, "fingerprint": final.Fingerprint,
		"mode": "loader", "supported": false, "preparable": false, "reason": "EEPROM read prepared this USB loader",
		"usb_link_speed": receipt.Speed,
	})
	if err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE flash_targets SET generation=?,serial=NULL,document=?,seen=?,present=1 WHERE id=?",
		d.FinalGeneration, string(document), now, d.Target); err != nil {
		return "", err
	}
	return d.FinalGeneration, saveFlashEEPROM(ctx, tx, d)
}

type flashEEPROMContents struct {
	OK             *bool   `json:"ok,omitempty"`
	Serial         *string `json:"serial"`
	MAC            *string `json:"mac"`
	Digest         string  `json:"digest"`
	Verify         string  `json:"verify_result"`
	PrioritySource string  `json:"priority_source,omitempty"`
}

func checkedFlashEEPROMContents(raw json.RawMessage) (flashEEPROMContents, bool) {
	var data flashEEPROMContents
	if !safeFlashExecuteValue(raw) || json.Unmarshal(raw, &data) != nil || data.OK != nil && !*data.OK ||
		data.Serial == nil || data.MAC == nil || !desktopDigest.MatchString(data.Digest) ||
		len(*data.Serial) > 1024 {
		return data, false
	}
	if *data.MAC != "" {
		mac, err := net.ParseMAC(*data.MAC)
		if err != nil || len(mac) != 6 || !flashEEPROMMAC.MatchString(*data.MAC) {
			return data, false
		}
		*data.MAC = mac.String()
	}
	return data, true
}

func finishFlashEEPROM(ctx context.Context, tx *sql.Tx, d flashEEPROMBinding, req flashPrepareRequest,
	state string, now float64) error {
	if d.saving() {
		return finishFlashEEPROMSave(ctx, tx, d, req, state, now)
	}
	if !d.Issued && !req.Cleanup {
		return flashEEPROMInvalid
	}
	outcome, phase := "not-issued", "eeprom-read-stopped"
	if d.Issued {
		outcome = "unknown"
	}
	result := map[string]any{"_task_outcome": outcome, "cleanup_confirmed": req.Cleanup, "write_result": "not-started"}
	if state == "completed" {
		if !d.Issued || !req.Cleanup || (d.Chip != "" && d.FinalGeneration == "") {
			return flashEEPROMStale
		}
		device, err := checkFlashEEPROMTarget(ctx, tx, d)
		if err != nil {
			return err
		}
		data, valid := checkedFlashEEPROMContents(req.Result)
		if !valid || d.ExpectedSerial != "" && *data.Serial != d.ExpectedSerial || d.LoaderSerial != "" && *data.Serial != d.LoaderSerial {
			return flashEEPROMInvalid
		}
		generation, _ := d.attachment()
		if d.FinalEndpoint != "" {
			result["previous_usb_endpoint"], result["previous_target_generation"] = d.Endpoint, d.Generation
		}
		result["operation"], result["target_id"], result["target_generation"], result["usb"] = d.Operation, d.Target, generation, device
		result["ok"], result["serial"], result["mac"], result["digest"] = true, *data.Serial, *data.MAC, data.Digest
		// Only the EEPROM value belongs in an identity receipt. A disk chosen
		// by a RAM loader or by the operator says nothing about the next boot.
		source := data.PrioritySource
		if source == "eeprom-unset" || source == "eeprom-unrecognized" ||
			strings.HasPrefix(source, "eeprom:") && validBootPrioritySource(source) {
			result["priority_source"] = source
		}
		result["_task_outcome"], phase = "observed", "eeprom-read-completed"
		if d.Parent != "" {
			usbOnly, err := usbOnlyDownloadParent(ctx, tx, d.Parent)
			if err != nil {
				return err
			}
			if usbOnly {
				err = finishUSBOnlyDownloadEEPROM(ctx, tx, d, *data.Serial)
			} else {
				var batch bool
				batch, err = identifyBatchParent(ctx, tx, d.Parent)
				if err == nil {
					if batch {
						err = finishBatchEEPROM(ctx, tx, d, req.Observation, *data.Serial)
					} else {
						err = finishSlotEEPROM(ctx, tx, d, req.Observation, *data.Serial)
					}
				}
			}
			if err != nil {
				return err
			}
		}
	}
	return storeFlashEEPROMResult(ctx, tx, d, req, result, state, phase, req.Cleanup, now)
}

func storeFlashEEPROMResult(ctx context.Context, tx *sql.Tx, d flashEEPROMBinding, req flashPrepareRequest,
	result map[string]any, state, phase string, release bool, now float64) error {
	d.Cleanup, d.Recovery = req.Cleanup, !release
	if release {
		d.Workspace = ""
	} else {
		phase = d.Operation + "-recovery"
		if req.Workspace != "" {
			if !validFlashPreviewWorkspace(req.Workspace) {
				return flashEEPROMInvalid
			}
			d.Workspace = req.Workspace
		}
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		return err
	}
	if err := saveFlashEEPROM(ctx, tx, d); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE tasks SET state=?,updated=?,error=?,progress=json_object('phase',?),result=? WHERE id=?`,
		state, now, req.Error, phase, string(encoded), d.Attempt); err != nil {
		return err
	}
	return finishBoardHolds(ctx, tx, d.Attempt, now, release)
}

func recoverFlashEEPROM(ctx context.Context, tx *sql.Tx, d flashEEPROMBinding, req flashPrepareRequest, state string, now float64) error {
	reason := strings.TrimSpace(req.Reason)
	if !req.Stopped || req.WorkerActive || req.Attempt != d.Attempt || state == "running" || reason == "" || len(reason) > 2048 ||
		strings.ContainsFunc(reason, func(ch rune) bool { return ch < 32 || ch >= 127 && ch <= 159 }) {
		return flashEEPROMStale
	}
	if d.Recovered != nil {
		return requireFlashTaskHolds(ctx, tx, d.Attempt, "recovery", nil, flashProbeHeld)
	}
	if !d.Recovery {
		return flashEEPROMStale
	}
	if err := requireFlashTaskHolds(ctx, tx, d.Attempt, "recovery", d.resources(), flashProbeHeld); err != nil {
		return err
	}
	d.Cleanup, d.Recovery = true, false
	d.Recovered = &flashProbeRecovery{Attempt: d.Attempt, Actor: req.Actor, Reason: reason, At: now, Stopped: true}
	if err := saveFlashEEPROM(ctx, tx, d); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE tasks SET updated=?,result=json_set(result,'$.cleanup_confirmed',json('true'),
		'$.recovery_confirmation',json_object('confirmed_stopped',json('true'),'actor',?,'reason',?,'confirmed_at',?))
		WHERE id=?`, now, req.Actor, reason, now, d.Attempt); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, "DELETE FROM flash_resource_holds WHERE task_id=? AND state='recovery'", d.Attempt)
	if err != nil {
		return err
	}
	released, err := result.RowsAffected()
	if err == nil && released != int64(len(d.resources())) {
		return flashProbeHeld
	}
	return err
}

func restartFlashEEPROM(ctx context.Context, tx *sql.Tx, id string, now float64) error {
	d, state, _, err := readFlashEEPROM(ctx, tx, id, "")
	if err != nil {
		return err
	}
	if state != "running" {
		return flashEEPROMStale
	}
	if err := requireFlashTaskHolds(ctx, tx, id, "active", d.resources(), flashProbeHeld); err != nil {
		return err
	}
	return finishFlashEEPROM(ctx, tx, d, flashPrepareRequest{Cleanup: !d.Issued, Error: interruptedReason}, "interrupted", now)
}

func flashEEPROMJournal(ctx context.Context, db *sql.Conn, req flashPrepareRequest) (flashPrepareReply, error) {
	scoped := req.Actor != "web"
	if req.UnboundRead && (!scoped || req.Action != "accept" || req.EEPROMOperation != flashEEPROMRead ||
		req.Serial != "" || req.ParentTaskID != "" || req.Proof != nil) {
		return flashPrepareReply{}, flashEEPROMInvalid
	}
	if scoped && (!boardGrantActor.MatchString(req.Actor) || req.EEPROMOperation == flashEEPROMSave ||
		(req.Action == "accept" || req.Action == "recover") && (!req.Maintainer || req.Serial == "" && !req.UnboundRead)) {
		return flashPrepareReply{}, &QueueFailure{403, "EEPROM read requires maintenance access to this board or an all-device maintenance grant for initial identification"}
	}
	if req.EEPROMOperation != "" && req.EEPROMOperation != flashEEPROMRead && req.EEPROMOperation != flashEEPROMSave {
		return flashPrepareReply{}, flashEEPROMInvalid
	}
	if len(req.Error) > 2048 || len(req.ClientID) > 80 || len(req.Observation) > 8192 ||
		len(req.Result) > 8192 || len(req.Event) > 8192 ||
		req.Proof != nil && (req.Action != "accept" || req.Serial == "") ||
		req.Serial != "" && (!validRegistrySerial(req.Serial) || req.ParentTaskID != "" ||
			!(req.Action == "accept" && req.EEPROMOperation == flashEEPROMRead || scoped && req.Action == "recover")) ||
		(req.ParentTaskID != "" && (req.Action != "accept" || !taskReceiptID.MatchString(req.ParentTaskID))) {
		return flashPrepareReply{}, flashEEPROMInvalid
	}
	return boardTransaction(ctx, db, func(tx *sql.Tx) (flashPrepareReply, error) {
		now := desktopJournalTime()
		if req.Action == "match" || req.Action == "accept" {
			if req.EEPROMOperation == "" {
				req.EEPROMOperation = flashEEPROMRead
			}
			if req.EEPROMOperation == flashEEPROMRead && (req.ReadID != "" || req.Field != "" || req.Value != "" || req.LiveSerialAvailable != nil) {
				return flashPrepareReply{}, flashEEPROMInvalid
			}
			original, err := findFlashEEPROMRequest(ctx, tx, req)
			replayed := original != nil
			reply := flashPrepareReply{TaskID: original, Replayed: &replayed}
			if err != nil || req.Action == "match" || replayed {
				return reply, err
			}
			if !taskReceiptID.MatchString(req.TaskID) || !taskReceiptID.MatchString(req.TargetID) ||
				!taskReceiptID.MatchString(req.Generation) {
				return flashPrepareReply{}, flashEEPROMInvalid
			}
			return acceptFlashEEPROM(ctx, tx, req, now)
		}
		if !taskReceiptID.MatchString(req.TaskID) {
			return flashPrepareReply{}, flashEEPROMInvalid
		}
		actor := req.Actor
		if !scoped && req.Action == "recover" {
			actor = ""
		}
		d, state, cancelled, err := readFlashEEPROM(ctx, tx, req.TaskID, actor)
		if err != nil {
			return flashPrepareReply{}, err
		}
		changed := true
		reply := flashPrepareReply{Changed: &changed}
		generation, _ := d.attachment()
		if (req.TargetID != "" && req.TargetID != d.Target) ||
			(req.EEPROMOperation != "" && req.EEPROMOperation != d.Operation) ||
			req.ReadID != "" || req.Field != "" || req.Value != "" || d.saving() && req.Workspace != "" {
			return flashPrepareReply{}, flashEEPROMStale
		}
		if req.Action == "recover" {
			if !matchesScopedFlashRecovery(req.Actor, req.Serial, req.Generation, d.ExpectedSerial, d.Generation, d.FinalGeneration) {
				return flashPrepareReply{}, flashEEPROMStale
			}
			reply.Workspace = d.Workspace
			return reply, recoverFlashEEPROM(ctx, tx, d, req, state, now)
		}
		if state != "running" || req.Generation != generation {
			return flashPrepareReply{}, flashEEPROMStale
		}
		if err := requireFlashTaskHolds(ctx, tx, d.Attempt, "active", d.resources(), flashProbeHeld); err != nil {
			return flashPrepareReply{}, err
		}
		if req.Action == "finish" {
			next := "completed"
			switch {
			case req.Cancelled || cancelled:
				next = "cancelled"
			case req.Error != "":
				next = "failed"
			}
			return reply, finishFlashEEPROM(ctx, tx, d, req, next, now)
		}
		if cancelled {
			return flashPrepareReply{}, &QueueFailure{409, "task cancelled"}
		}
		if req.Action == "handoff" && d.Issued && !d.saving() {
			reply.Generation, err = handoffFlashEEPROM(ctx, tx, d, req, now)
			return reply, err
		}
		if req.Action == "checkpoint" && d.Issued && d.Chip != "" && d.FinalGeneration == "" {
			return reply, nil
		}
		if req.Action == "event" && d.Issued && safeFlashExecuteValue(req.Event) {
			return reply, appendFlashPrepareEvent(ctx, tx, d.Attempt, req.Event, now)
		}
		device, err := checkFlashEEPROMTarget(ctx, tx, d)
		if err != nil {
			return flashPrepareReply{}, err
		}
		switch {
		case req.Action == "issue" && !d.Issued && d.saving():
			return issueFlashEEPROMSave(ctx, tx, d, req, device, reply, now)
		case req.Action == "issue" && !d.Issued:
			d.Issued, d.Cleanup = true, false
			if err := saveFlashEEPROM(ctx, tx, d); err != nil {
				return flashPrepareReply{}, err
			}
			_, err := tx.ExecContext(ctx, `UPDATE tasks SET updated=?,progress='{"phase":"reading-eeprom"}',
				result='{"_task_outcome":"issued","cleanup_confirmed":false,"write_result":"not-started"}' WHERE id=?`, now, d.Attempt)
			return reply, err
		case req.Action == "bootrom" && d.Issued && !d.saving():
			return reply, recordFlashEEPROMBootROM(ctx, tx, d, req.Observation)
		case req.Action == "workspace" && d.Issued && d.Chip != "" && d.FinalGeneration == "" &&
			validFlashPreviewWorkspace(req.Workspace) && (d.Workspace == "" || d.Workspace == req.Workspace):
			d.Workspace = req.Workspace
			return reply, saveFlashEEPROM(ctx, tx, d)
		case req.Action == "check" && d.Issued:
			return reply, nil
		default:
			return flashPrepareReply{}, flashEEPROMStale
		}
	})
}
