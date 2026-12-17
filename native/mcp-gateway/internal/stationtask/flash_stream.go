package stationtask

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const flashStreamMarker = "native-url-stream-v1"
const flashStreamLayoutError = "stream-layout-builtin-available"
const flashStreamResultKeys = "ok write_result verify_result boot_result ec_result system_disk system_os archive_sha256 archive_md5 archive_bytes " +
	"written_bytes verified_bytes confirmed_bytes readback_bytes image_bytes bytes_written verification_scope layout_source media media_written flash_configuration " +
	"loader_version partitions payload_bytes transferred_bytes compressed_bytes zero_bytes device_commands device_timing digest_checked " +
	"elapsed_seconds digest_kind nor_device nor_partitions nor_bytes"

var flashStreamInvalid = &QueueFailure{400, "invalid URL flash request or receipt"}
var flashStreamStale = &QueueFailure{409, "URL flash task, source or USB attachment changed"}
var flashStreamDevice = &QueueFailure{409, "URL flash requires a verified K1 or K3 loader"}
var flashStreamHeld = &QueueFailure{423, "URL flash USB endpoint is already reserved"}
var flashStreamStorage = regexp.MustCompile(`^(?:auto|active|(?:nvme|scsi|mmc|usb):[0-3])$`)
var flashStreamLayoutName = regexp.MustCompile(`^[A-Za-z0-9_.+-]{1,180}$`)
var flashStreamFailureCode = regexp.MustCompile(`^[A-Za-z0-9_-]{1,80}$`)

type flashStreamOptions struct {
	Source     string   `json:"source_url"`
	Checksum   string   `json:"source_sha256"`
	Storage    string   `json:"system_storage"`
	Media      []string `json:"media"`
	Reset      bool     `json:"reset_after"`
	Memory     int64    `json:"memory_budget"`
	Verify     bool     `json:"verify_archive"`
	OriginalID string   `json:"builtin_layout_from,omitempty"`
}

type flashStreamLayoutChoice struct {
	Name   string `json:"name"`
	Family string `json:"family"`
	SHA256 string `json:"archive_sha256"`
}

type flashStreamLayoutOffer struct {
	Storage     string                    `json:"system_disk"`
	Choices     []flashStreamLayoutChoice `json:"choices"`
	Recommended string                    `json:"recommended_sha256"`
}

type flashStreamBinding struct {
	flashStreamOptions
	Marker       string                  `json:"native_stream"`
	Operation    string                  `json:"operation"`
	Attempt      string                  `json:"attempt_id"`
	Serial       string                  `json:"request_serial"`
	TargetID     string                  `json:"target_id"`
	Generation   string                  `json:"target_generation"`
	Endpoint     string                  `json:"usb_endpoint"`
	Fingerprint  string                  `json:"usb_fingerprint"`
	Chip         string                  `json:"chip_family"`
	Revision     int                     `json:"binding_revision"`
	Issued       bool                    `json:"dispatch_issued"`
	Writing      bool                    `json:"stream_write_observed"`
	Cleanup      bool                    `json:"cleanup_confirmed"`
	Recovery     bool                    `json:"recovery_required"`
	Offer        *flashStreamLayoutOffer `json:"builtin_layout,omitempty"`
	Recovered    *flashProbeRecovery     `json:"recovery_confirmation,omitempty"`
	PreparedFrom string                  `json:"prepared_stream_from,omitempty"`
}

func validFlashStreamSource(source string) (archive string, ok bool) {
	if len(source) == 0 || len(source) > 8192 || strings.ContainsFunc(source, func(r rune) bool { return r <= 32 || r == 127 || r == '\\' }) {
		return "", false
	}
	parsed, err := url.Parse(source)
	if err != nil || parsed.Hostname() == "" || parsed.User != nil || parsed.Fragment != "" ||
		parsed.Scheme != "https" && parsed.Scheme != "http" {
		return "", false
	}
	if port := parsed.Port(); port != "" {
		number, err := strconv.Atoi(port)
		if err != nil || number < 1 || number > 65535 {
			return "", false
		}
	}
	archive = strings.ToLower(parsed.EscapedPath())
	return archive, strings.HasSuffix(archive, ".zip") || strings.HasSuffix(archive, ".tar") ||
		strings.HasSuffix(archive, ".tgz") || strings.HasSuffix(archive, ".tar.gz")
}

func (o flashStreamOptions) valid(chip string) bool {
	archive, usable := validFlashStreamSource(o.Source)
	system := slices.Contains(o.Media, "system")
	validMedia := slices.Equal(o.Media, []string{"system"}) || slices.Equal(o.Media, []string{"nor"}) ||
		slices.Equal(o.Media, []string{"system", "nor"})
	return usable && validMedia && flashStreamStorage.MatchString(o.Storage) && (system || o.Storage == "auto") &&
		(chip == "k1" || chip == "k3" && o.Storage != "active") && o.Memory >= 128<<20 && o.Memory <= 64<<30 &&
		(o.Checksum == "" || desktopDigest.MatchString(o.Checksum)) && (o.OriginalID == "" ||
		chip == "k3" && system && taskReceiptID.MatchString(o.OriginalID) && o.Checksum != "" && !strings.HasSuffix(archive, ".zip"))
}

func (o flashStreamLayoutOffer) contains(checksum string) bool {
	return slices.ContainsFunc(o.Choices, func(choice flashStreamLayoutChoice) bool { return choice.SHA256 == checksum })
}

func (o flashStreamLayoutOffer) valid() bool {
	if o.Storage == "active" || !flashStreamStorage.MatchString(o.Storage) || len(o.Choices) == 0 || len(o.Choices) > 24 ||
		o.Recommended != "" && !o.contains(o.Recommended) {
		return false
	}
	for _, choice := range o.Choices {
		if !flashStreamLayoutName.MatchString(choice.Name) || !desktopDigest.MatchString(choice.SHA256) ||
			!slices.Contains([]string{"debian", "bianbu", "buildroot"}, choice.Family) {
			return false
		}
	}
	return true
}

func (d flashStreamBinding) valid(id string) bool {
	return d.Marker == flashStreamMarker && d.Operation == "stream" && d.Attempt == id && d.Revision == 1 &&
		validRegistrySerial(d.Serial) && taskReceiptID.MatchString(d.TargetID) && taskReceiptID.MatchString(d.Generation) &&
		validFlashPrepareEndpoint(d.Endpoint) && desktopDigest.MatchString(d.Fingerprint) && d.flashStreamOptions.valid(d.Chip) &&
		(!d.Writing || d.Issued) && (d.Offer == nil || d.Offer.valid() && d.Issued && !d.Writing && d.Cleanup) &&
		(d.PreparedFrom == "" || taskReceiptID.MatchString(d.PreparedFrom) && d.validForPreparation(d.Chip))
}

func validFlashStreamQueueRow(id, document string) bool {
	var d flashStreamBinding
	return json.Unmarshal([]byte(document), &d) == nil && d.valid(id)
}

func (d flashStreamBinding) resources() []string {
	return flashProbeResources(flashProbeDetails{Serial: d.Serial, TargetID: d.TargetID, Endpoint: d.Endpoint})
}

func (d flashStreamBinding) attachment(req flashPrepareRequest, client string) flashProbeRequest {
	return flashProbeRequest{TargetID: d.TargetID, Generation: d.Generation, Serial: d.Serial,
		Actor: req.Actor, ClientID: client, Proof: req.Proof}
}

func selectFlashStreamTarget(ctx context.Context, tx *sql.Tx, req flashProbeRequest) (endpoint, fingerprint, chip string, err error) {
	row, endpoint, err := probeSelectedTarget(ctx, tx, req)
	if err != nil {
		return "", "", "", err
	}
	var target flashPreviewTarget
	if json.Unmarshal(row.Document, &target) != nil || target.Mode != "loader" || !target.ready() || target.Profile.ID != "auto-spacemit-gpt-v1" ||
		target.Profile.Chip != "k1" && target.Profile.Chip != "k3" {
		return "", "", "", flashStreamDevice
	}
	fingerprint, err = flashExecuteFingerprint(string(target.Device))
	return endpoint, fingerprint, target.Profile.Chip, err
}

func (d flashStreamBinding) check(ctx context.Context, tx *sql.Tx, req flashPrepareRequest, client string, now float64) error {
	if req.Generation != d.Generation {
		return flashStreamStale
	}
	probe := d.attachment(req, client)
	endpoint, fingerprint, chip, err := selectFlashStreamTarget(ctx, tx, probe)
	if err != nil {
		return err
	}
	if endpoint != d.Endpoint || fingerprint != d.Fingerprint || chip != d.Chip {
		return flashStreamStale
	}
	return permitProbeBoard(ctx, tx, probe, now)
}

func findFlashStreamRequest(ctx context.Context, tx *sql.Tx, req flashPrepareRequest) (*string, error) {
	if !requestIDPattern.MatchString(req.RequestID) || !desktopDigest.MatchString(req.InputDigest) {
		return nil, flashStreamInvalid
	}
	var id, digest, kind, operation string
	err := tx.QueryRowContext(ctx, `SELECT r.task_id,r.input_digest,t.kind,coalesce(json_extract(d.document,'$.operation'),'')
		FROM flash_requests r JOIN tasks t ON r.task_id=t.id LEFT JOIN flash_details d ON d.task_id=t.id
		WHERE r.actor=? AND r.request_id=?`, req.Actor, req.RequestID).Scan(&id, &digest, &kind, &operation)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if digest != req.InputDigest || kind != flashPrepareKind || operation != "stream" {
		return nil, boardRequestConflict()
	}
	return &id, nil
}

func validateFlashStreamRetry(ctx context.Context, tx *sql.Tx, d flashStreamBinding, actor string) error {
	if d.OriginalID == "" {
		return nil
	}
	var metadata, state, message string
	var bound, held bool
	err := tx.QueryRowContext(ctx, `SELECT d.document,t.state,t.error,
		EXISTS(SELECT 1 FROM task_flash_targets WHERE task_id=t.id AND target_id=? AND generation=?) AND
		EXISTS(SELECT 1 FROM task_board_targets WHERE task_id=t.id AND serial=?),
		EXISTS(SELECT 1 FROM flash_resource_holds WHERE task_id=t.id)
		FROM tasks t JOIN flash_details d ON d.task_id=t.id WHERE t.id=? AND t.kind='flash' AND t.actor=?`,
		d.TargetID, d.Generation, d.Serial, d.OriginalID, actor).Scan(&metadata, &state, &message, &bound, &held)
	if errors.Is(err, sql.ErrNoRows) {
		return flashStreamStale
	}
	if err != nil {
		return err
	}
	var previous struct {
		flashStreamOptions
		Offer      *flashStreamLayoutOffer `json:"builtin_layout"`
		TargetID   string                  `json:"target_id"`
		Generation string                  `json:"target_generation"`
		Operation  string                  `json:"operation"`
		Write      string                  `json:"write_result"`
		Recovery   bool                    `json:"recovery_required"`
	}
	if state != "failed" || !bound || held || !strings.HasSuffix(message, ": "+flashStreamLayoutError) ||
		json.Unmarshal([]byte(metadata), &previous) != nil || previous.Recovery || previous.Operation != "stream" ||
		previous.Write != "not-started" || previous.OriginalID != "" || previous.Offer == nil || !previous.Offer.valid() ||
		previous.Source != d.Source || previous.TargetID != d.TargetID || previous.Generation != d.Generation ||
		previous.Offer.Storage != d.Storage || !previous.Offer.contains(d.Checksum) || previous.Reset != d.Reset ||
		previous.Memory != d.Memory || previous.Verify != d.Verify || !slices.Equal(previous.Media, d.Media) {
		return flashStreamStale
	}
	return nil
}

func acceptFlashStream(ctx context.Context, tx *sql.Tx, req flashPrepareRequest, now float64) (flashPrepareReply, error) {
	original, err := findFlashStreamRequest(ctx, tx, req)
	if err != nil {
		return flashPrepareReply{}, err
	}
	replayed := original != nil
	if replayed {
		return flashPrepareReply{TaskID: original, Replayed: &replayed}, nil
	}
	if req.BindingRevision != 1 || !validRegistrySerial(req.Serial) || !taskReceiptID.MatchString(req.TargetID) ||
		!taskReceiptID.MatchString(req.Generation) || req.ClientID != "" && (!desktopToken.MatchString(req.ClientID) || len(req.ClientID) > 80) {
		return flashPrepareReply{}, flashStreamInvalid
	}
	d := flashStreamBinding{Marker: flashStreamMarker, Operation: "stream", Attempt: req.TaskID, Serial: req.Serial,
		TargetID: req.TargetID, Generation: req.Generation, Revision: req.BindingRevision, Cleanup: true}
	probe := d.attachment(req, req.ClientID)
	d.Endpoint, d.Fingerprint, d.Chip, err = selectFlashStreamTarget(ctx, tx, probe)
	if err != nil {
		return flashPrepareReply{}, err
	}
	if observed, err := flashExecuteFingerprint(req.Selector); err != nil || observed != d.Fingerprint {
		return flashPrepareReply{}, flashStreamStale
	}
	var confirmation struct {
		PreparedFrom string `json:"prepared_stream_from"`
	}
	if !mergeFlashExecuteFields(req.Details, make(map[string]json.RawMessage),
		"source_url source_sha256 system_storage media reset_after memory_budget verify_archive builtin_layout_from prepared_stream_from") ||
		json.Unmarshal(req.Details, &confirmation) != nil ||
		json.Unmarshal(req.Details, &d.flashStreamOptions) != nil {
		return flashPrepareReply{}, flashStreamInvalid
	}
	d.PreparedFrom = confirmation.PreparedFrom
	if !d.valid(req.TaskID) {
		return flashPrepareReply{}, flashStreamInvalid
	}
	if err := permitProbeBoard(ctx, tx, probe, now); err != nil {
		return flashPrepareReply{}, err
	}
	if err := boardLeaseIdle(ctx, tx, d.Serial); err != nil {
		return flashPrepareReply{}, err
	}
	if err := flashEndpointAvailable(ctx, tx, d.Endpoint, req.TaskID); err != nil {
		if errors.Is(err, flashPrepareBusy) {
			return flashPrepareReply{}, flashStreamHeld
		}
		return flashPrepareReply{}, err
	}
	if err := validateFlashStreamRetry(ctx, tx, d, req.Actor); err != nil {
		return flashPrepareReply{}, err
	}
	if err := validateBootROMStreamConfirmation(ctx, tx, d, req.Actor); err != nil {
		return flashPrepareReply{}, err
	}
	if err := checkInspectedStorage(ctx, tx, d, req.Actor); err != nil {
		return flashPrepareReply{}, err
	}
	details := map[string]json.RawMessage{
		"write_result": json.RawMessage(`"not-started"`), "verify_result": json.RawMessage(`"not-started"`),
		"boot_result": json.RawMessage(`"not-requested"`),
	}
	details["executor"], _ = json.Marshal("auto-" + d.TargetID)
	encoded, err := encodeFlashStream(d, details)
	if err != nil {
		return flashPrepareReply{}, err
	}
	if err := reserveFlashAttempt(ctx, tx, req, d.resources(), "checking-source", encoded, now); err != nil {
		return flashPrepareReply{}, err
	}
	if d.Reset {
		if err := claimUSBEnumeration(ctx, tx, req.TaskID, "", false, now); err != nil {
			return flashPrepareReply{}, err
		}
	}
	return flashPrepareReply{TaskID: &req.TaskID, Replayed: &replayed}, nil
}

func encodeFlashStream(d flashStreamBinding, details map[string]json.RawMessage) (string, error) {
	metadata, err := json.Marshal(d)
	if err != nil {
		return "", err
	}
	if err := json.Unmarshal(metadata, &details); err != nil {
		return "", err
	}
	return encodeFlashExecuteDetails(details)
}

func saveFlashStream(ctx context.Context, tx *sql.Tx, d flashStreamBinding, details map[string]json.RawMessage) error {
	encoded, err := encodeFlashStream(d, details)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE flash_details SET document=? WHERE task_id=?", encoded, d.Attempt)
	return err
}

func readFlashStream(ctx context.Context, tx *sql.Tx, id, actor string) (flashStreamBinding, map[string]json.RawMessage, string, string, bool, error) {
	var d flashStreamBinding
	var state, client, encoded string
	var cancelled, matches bool
	err := tx.QueryRowContext(ctx, `SELECT t.state,t.client_id,t.cancel_requested,d.document,
		(SELECT count(*) FROM task_flash_targets WHERE task_id=t.id)=1 AND
		EXISTS(SELECT 1 FROM task_flash_targets WHERE task_id=t.id AND
			target_id=json_extract(d.document,'$.target_id') AND generation=json_extract(d.document,'$.target_generation')) AND
		(SELECT count(*) FROM task_board_targets WHERE task_id=t.id)=1 AND
		EXISTS(SELECT 1 FROM task_board_targets WHERE task_id=t.id AND serial=json_extract(d.document,'$.request_serial'))
		FROM tasks t JOIN flash_details d ON t.id=d.task_id WHERE t.id=? AND t.kind='flash' AND (?='' OR t.actor=?)`, id, actor, actor).
		Scan(&state, &client, &cancelled, &encoded, &matches)
	if errors.Is(err, sql.ErrNoRows) {
		err = &QueueFailure{404, "task not found"}
	}
	var details map[string]json.RawMessage
	if err == nil && (!matches || json.Unmarshal([]byte(encoded), &d) != nil || !d.valid(id) ||
		json.Unmarshal([]byte(encoded), &details) != nil) {
		err = flashStreamStale
	}
	return d, details, state, client, cancelled, err
}

func issueFlashStream(ctx context.Context, tx *sql.Tx, req flashPrepareRequest, d flashStreamBinding,
	details map[string]json.RawMessage, client string, now float64) error {
	if d.Issued {
		return flashStreamStale
	}
	if err := d.check(ctx, tx, req, client, now); err != nil {
		return err
	}
	if d.Chip == "k1" && d.PreparedFrom != "" && slices.Contains(d.Media, "system") {
		if err := checkK1StreamInventory(ctx, tx, d, req); err != nil {
			return err
		}
	}
	d.Issued, d.Cleanup = true, false
	details["write_result"] = json.RawMessage(`"running"`)
	if err := saveFlashStream(ctx, tx, d, details); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE tasks SET result=json_set(result,'$._task_outcome','issued','$.write_result','running'),
		updated=? WHERE id=?`, now, d.Attempt); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "INSERT INTO events(serial,ts,actor,action,detail) VALUES(?,?,?,'flash-start',?)",
		d.Serial, now, req.Actor, d.Attempt)
	return err
}

func flashStreamWriting(phase string) bool {
	return phase == "writing" || phase == "writing-gpt" || phase == "writing-nor"
}

func recordFlashStreamWrite(ctx context.Context, tx *sql.Tx, d flashStreamBinding, details map[string]json.RawMessage, writing bool) error {
	if !writing || d.Writing {
		return nil
	}
	if !d.Issued {
		return flashStreamStale
	}
	d.Writing = true
	details["system_os"] = json.RawMessage(`""`)
	return saveFlashStream(ctx, tx, d, details)
}

func recordFlashStreamEvent(ctx context.Context, tx *sql.Tx, d flashStreamBinding, details map[string]json.RawMessage, raw json.RawMessage,
	now float64) error {
	var event struct {
		Phase   string `json:"phase"`
		Command string `json:"command"`
	}
	if !safeFlashExecuteValue(raw) || json.Unmarshal(raw, &event) != nil {
		return flashStreamInvalid
	}
	command := strings.ToLower(event.Command)
	writing := flashStreamWriting(event.Phase) || strings.HasPrefix(command, "flash:") || strings.HasPrefix(command, "erase:") ||
		strings.Contains(command, " write ") || strings.Contains(command, " erase ")
	if err := recordFlashStreamWrite(ctx, tx, d, details, writing); err != nil {
		return err
	}
	return appendFlashPrepareEvent(ctx, tx, d.Attempt, raw, now)
}

func recordFlashStreamProgress(ctx context.Context, tx *sql.Tx, d flashStreamBinding, details map[string]json.RawMessage, raw json.RawMessage,
	now float64) error {
	var progress struct {
		Phase  string `json:"phase"`
		Done   *int64 `json:"done"`
		Total  *int64 `json:"total"`
		Stream struct {
			Write json.RawMessage `json:"write"`
		} `json:"stream"`
	}
	if !mergeFlashExecuteFields(raw, make(map[string]json.RawMessage),
		"phase done total partition stream storage component partition_done partition_total step_started_ms bytes_per_second") ||
		json.Unmarshal(raw, &progress) != nil || len(progress.Phase) == 0 || len(progress.Phase) > 120 ||
		progress.Done == nil || progress.Total == nil || *progress.Done < 0 || *progress.Total < *progress.Done {
		return flashStreamInvalid
	}
	if err := recordFlashStreamWrite(ctx, tx, d, details, flashStreamWriting(progress.Phase) || len(progress.Stream.Write) != 0); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "UPDATE tasks SET progress=?,updated=? WHERE id=?", string(raw), now, d.Attempt)
	return err
}

func finishFlashStream(ctx context.Context, tx *sql.Tx, req flashPrepareRequest, d flashStreamBinding,
	details map[string]json.RawMessage, state string, now float64) error {
	result := make(map[string]json.RawMessage)
	// Only the collector can add ssh_key_restore. StreamResult deliberately
	// excludes it from fields copied from the external executor.
	if !mergeFlashExecuteFields(req.Result, result, flashStreamResultKeys+" builtin_layout ssh_key_restore") {
		return flashStreamInvalid
	}
	outcome := "not-issued"
	write, verify := flashExecuteDetailsString(result, "write_result"), flashExecuteDetailsString(result, "verify_result")
	if state == "completed" {
		if !d.Issued || !req.Cleanup || write != "completed" || string(result["ok"]) != "true" || len(result["builtin_layout"]) != 0 ||
			slices.Contains(d.Media, "system") && d.Storage != "auto" && (d.Storage != "active" || d.PreparedFrom != "") &&
				flashExecuteDetailsString(result, "system_disk") != d.Storage {
			return flashStreamStale
		}
		outcome = "acknowledged"
		if slices.Contains([]string{"verified", "archive-sha256", "archive-md5", "pinned-archive", "zip-crc", "package-digests"}, verify) {
			outcome = "verified"
		}
		result["system_os"] = json.RawMessage(`""`)
	} else {
		delete(result, "ok")
		provedPreflight := state == "failed" && req.Cleanup && !d.Writing &&
			flashStreamFailureCode.MatchString(req.FailureCode) && strings.HasSuffix(req.Error, ": "+req.FailureCode)
		if candidate, exists := result["builtin_layout"]; exists {
			archive, _ := validFlashStreamSource(d.Source)
			var offer flashStreamLayoutOffer
			if !d.Issued || !provedPreflight || req.FailureCode != flashStreamLayoutError || d.OriginalID != "" || d.Chip != "k3" ||
				strings.HasSuffix(archive, ".zip") || !slices.Contains(d.Media, "system") || json.Unmarshal(candidate, &offer) != nil ||
				!offer.valid() || d.Storage != "auto" && d.Storage != offer.Storage {
				return flashStreamStale
			}
			d.Offer = &offer
			delete(result, "builtin_layout")
		}
		if !d.Issued || provedPreflight && (write == "not-started" || d.Offer != nil) {
			result["write_result"] = json.RawMessage(`"not-started"`)
		} else {
			outcome = "unknown"
			result["write_result"] = json.RawMessage(`"partial-or-unknown"`)
			result["system_os"] = json.RawMessage(`""`)
		}
		if verify == "" || verify == "not-started" {
			result["verify_result"] = json.RawMessage(`"not-completed"`)
		}
	}
	if len(result["boot_result"]) == 0 {
		result["boot_result"] = json.RawMessage(`"not-requested"`)
	}
	if state == "completed" && len(result["verify_result"]) == 0 {
		result["verify_result"] = json.RawMessage(`"not-requested"`)
	}
	d.Cleanup, d.Recovery = req.Cleanup, !req.Cleanup
	for key, value := range result {
		details[key] = value
	}
	if err := saveFlashStream(ctx, tx, d, details); err != nil {
		return err
	}
	result["_task_outcome"], _ = json.Marshal(outcome)
	encoded, err := json.Marshal(result)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE tasks SET state=?,updated=?,result=?,error=? WHERE id=?",
		state, now, string(encoded), req.Error, d.Attempt); err != nil {
		return err
	}
	action := "flash-stopped"
	if state == "completed" {
		action = "flash-complete"
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO events(serial,ts,actor,action,detail) VALUES(?,?,?,?,?)",
		d.Serial, now, "web", action, d.Attempt); err != nil {
		return err
	}
	return finishBoardHolds(ctx, tx, d.Attempt, now, req.Cleanup)
}

func recoverFlashStream(ctx context.Context, tx *sql.Tx, req flashPrepareRequest, d flashStreamBinding,
	details map[string]json.RawMessage, state string, now float64) error {
	reason := strings.TrimSpace(req.Reason)
	if !req.Stopped || req.WorkerActive || req.Attempt != d.Attempt || req.TargetID != d.TargetID ||
		!terminalForRecovery(state) || req.Generation != "" && req.Generation != d.Generation || reason == "" ||
		len(reason) > 2048 || strings.ContainsFunc(reason, func(r rune) bool { return r < 32 || r >= 127 && r <= 159 }) {
		return flashStreamStale
	}
	if d.Recovered != nil {
		holds, err := manualRecoveryHolds(ctx, tx, d.Attempt)
		if err == nil && len(holds) != 0 {
			return flashStreamStale
		}
		return err
	}
	if !d.Recovery || d.Cleanup {
		return flashStreamStale
	}
	if err := requireFlashTaskHolds(ctx, tx, d.Attempt, "recovery", d.resources(), flashStreamStale); err != nil {
		return err
	}
	d.Cleanup, d.Recovery = true, false
	d.Recovered = &flashProbeRecovery{Attempt: d.Attempt, Reason: reason, Actor: req.Actor, At: now, Stopped: true}
	if err := saveFlashStream(ctx, tx, d, details); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE tasks SET updated=? WHERE id=?", now, d.Attempt); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO events(serial,ts,actor,action,detail) VALUES(?,?,?,'flash-recovery-confirmed',?)",
		d.Serial, now, req.Actor, d.Attempt+": "+reason); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "DELETE FROM flash_resource_holds WHERE task_id=? AND state='recovery'", d.Attempt)
	return err
}

func flashStreamJournal(ctx context.Context, db *sql.Conn, req flashPrepareRequest) (flashPrepareReply, error) {
	if req.Actor != "web" && (!boardGrantActor.MatchString(req.Actor) ||
		(req.Action == "stream-accept" || req.Action == "stream-recover") && !req.Maintainer) {
		return flashPrepareReply{}, &QueueFailure{403, "URL flash requires a board maintainer grant"}
	}
	if req.Action != "stream-match" && !taskReceiptID.MatchString(req.TaskID) || len(req.Error) > 2048 || len(req.FailureCode) > 80 ||
		len(req.Selector) > 2048 || len(req.Event) > 8192 || len(req.Details) > 12288 || len(req.Result) > 48<<10 || len(req.Progress) > 4096 || len(req.Inventory) > 64<<10 {
		return flashPrepareReply{}, flashStreamInvalid
	}
	return boardTransaction(ctx, db, func(tx *sql.Tx) (flashPrepareReply, error) {
		now := desktopJournalTime()
		switch req.Action {
		case "stream-match":
			id, err := findFlashStreamRequest(ctx, tx, req)
			return flashPrepareReply{TaskID: id}, err
		case "stream-accept":
			return acceptFlashStream(ctx, tx, req, now)
		}
		actor := req.Actor
		if req.Actor == "web" && req.Action == "stream-recover" {
			actor = "" // The station owner can reconcile a stopped delegated task.
		}
		d, details, state, client, cancelled, err := readFlashStream(ctx, tx, req.TaskID, actor)
		if err != nil {
			return flashPrepareReply{}, err
		}
		changed := true
		reply := flashPrepareReply{Changed: &changed}
		if req.Action == "stream-recover" {
			if !matchesScopedFlashRecovery(req.Actor, req.Serial, req.Generation, d.Serial, d.Generation, "") {
				return flashPrepareReply{}, flashStreamStale
			}
			return reply, recoverFlashStream(ctx, tx, req, d, details, state, now)
		}
		if state != "running" {
			return flashPrepareReply{}, flashStreamStale
		}
		if err := requireFlashTaskHolds(ctx, tx, d.Attempt, "active", d.resources(), flashStreamHeld); err != nil {
			return flashPrepareReply{}, err
		}
		if cancelled && (req.Action == "stream-check" || req.Action == "stream-issue") {
			return flashPrepareReply{}, &QueueFailure{409, "task cancelled"}
		}
		switch req.Action {
		case "stream-check":
			err = d.check(ctx, tx, req, client, now)
		case "stream-issue":
			err = issueFlashStream(ctx, tx, req, d, details, client, now)
		case "stream-event":
			err = recordFlashStreamEvent(ctx, tx, d, details, req.Event, now)
		case "stream-progress":
			err = recordFlashStreamProgress(ctx, tx, d, details, req.Progress, now)
		case "stream-details":
			if !mergeFlashExecuteFields(req.Details, details, "system_os") || string(details["system_os"]) != `""` {
				return flashPrepareReply{}, flashStreamInvalid
			}
			err = saveFlashStream(ctx, tx, d, details)
		case "stream-finish":
			next := "completed"
			if req.Cancelled {
				next = "cancelled"
			} else if req.Error != "" {
				next = "failed"
			}
			err = finishFlashStream(ctx, tx, req, d, details, next, now)
		default:
			err = flashStreamInvalid
		}
		return reply, err
	})
}

func restartFlashStream(ctx context.Context, tx *sql.Tx, id string, now float64) error {
	d, details, state, _, _, err := readFlashStream(ctx, tx, id, "")
	if err != nil {
		return err
	}
	if state != "running" {
		return flashStreamStale
	}
	if err := requireFlashTaskHolds(ctx, tx, id, "active", d.resources(), flashStreamHeld); err != nil {
		return err
	}
	return finishFlashStream(ctx, tx, flashPrepareRequest{Cleanup: !d.Issued, Error: interruptedReason}, d, details, "interrupted", now)
}
