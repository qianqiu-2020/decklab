package stationtask

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
)

const controlDownloadKind = "hardware-enter-download"

const (
	downloadNoMatch     = "no-matching-download-device"
	downloadOriginalADB = "original-adb-still-enumerated"
)

var controlDownloadInvalid = &QueueFailure{400, "invalid controlled download request"}
var controlDownloadStale = &QueueFailure{409, "controlled download task or USB attachment changed"}
var controlDownloadAmbiguous = &QueueFailure{409, "multiple new USB targets match the controlled download"}
var controlDownloadIdentity = &QueueFailure{409, "download target identity does not match the original board"}
var controlDownloadHeld = &QueueFailure{423, "controlled download USB endpoint is reserved"}
var controlDownloadExhausted = &QueueFailure{409, "too many unverified USB enumerations for the controlled download"}

type controlDownloadRequest struct {
	Action         string           `json:"action"`
	TaskID         string           `json:"task_id"`
	Actor          string           `json:"actor"`
	Serial         string           `json:"serial"`
	Connection     string           `json:"connection_id"`
	Proof          *boardLeaseProof `json:"proof"`
	Ports          [][]int          `json:"ports"`
	AllowUART      bool             `json:"allow_uart"`
	UARTEndpoint   string           `json:"uart_endpoint,omitempty"`
	TargetID       string           `json:"target_id"`
	Generation     string           `json:"generation"`
	Selector       string           `json:"selector"`
	Observation    json.RawMessage  `json:"observation"`
	StrongSerial   bool             `json:"strong_serial"`
	USBObservation string           `json:"usb_observation"`
	USBOnly        bool             `json:"usb_only,omitempty"`
}

type controlDownloadReply struct {
	Evidence    json.RawMessage        `json:"serial_evidence,omitempty"`
	Changed     *bool                  `json:"changed,omitempty"`
	Target      **flashObservationRow  `json:"target,omitempty"`
	RequireUART *bool                  `json:"require_uart,omitempty"`
	FlashTarget *controlDownloadTarget `json:"flash_target,omitempty"`
}

type controlDownloadTarget struct {
	Serial     string `json:"serial"`
	TargetID   string `json:"target_id"`
	Generation string `json:"target_generation"`
}

type controlDownloadCandidate struct {
	TargetID    string `json:"target_id"`
	Generation  string `json:"target_generation"`
	Endpoint    string `json:"endpoint"`
	Fingerprint string `json:"fingerprint"`
	RequireUART bool   `json:"require_uart"`
}

type controlDownloadBinding struct {
	Ports     []string                  `json:"ports"`
	Baseline  []flashTarget             `json:"baseline"`
	IssuedAt  float64                   `json:"issued_at,omitempty"`
	Candidate *controlDownloadCandidate `json:"candidate,omitempty"`
	Published bool                      `json:"published,omitempty"`
	Stopped   bool                      `json:"inspection_stopped,omitempty"`
	USBOnly   bool                      `json:"usb_only,omitempty"`
	KnownPort string                    `json:"known_port,omitempty"`
	// Reader is the EEPROM child that boots the RAM loader from a discarded
	// BootROM candidate. It is admitted by this parent, which keeps the board
	// hold while the child reads the serial.
	Reader string `json:"usb_download_reader,omitempty"`
}

func stoppedControlDownloadOutcome(download controlDownloadBinding) string {
	if download.Published {
		return "observed"
	}
	return "acknowledged"
}

func (d controlDownloadBinding) valid() bool {
	if d.Ports == nil || len(d.Ports) > 2 || len(d.Ports) == 2 && d.Ports[0] == d.Ports[1] ||
		slices.ContainsFunc(d.Ports, func(port string) bool { return !validFlashPrepareEndpoint(port) }) ||
		len(d.Baseline) > maxFlashObservations || d.IssuedAt < 0 || d.Published && !d.Stopped {
		return false
	}
	// A USB-only download prepares no port. Its known port only filters new
	// enumerations, and a candidate there is reserved like an alternate
	// endpoint (require_uart), so releases before USB-only accept the binding
	// and expect the same holds.
	if d.USBOnly != (d.KnownPort != "") || d.Reader != "" && (!d.USBOnly || !taskReceiptID.MatchString(d.Reader)) ||
		d.USBOnly && (len(d.Ports) != 0 || !validFlashPrepareEndpoint(d.KnownPort) ||
			d.Candidate != nil && d.Candidate.Endpoint != d.KnownPort) {
		return false
	}
	for _, attachment := range d.Baseline {
		if !taskReceiptID.MatchString(attachment.TargetID) || !taskReceiptID.MatchString(attachment.Generation) {
			return false
		}
	}
	if d.Candidate == nil {
		return !d.Published
	}
	candidate := d.Candidate
	return d.IssuedAt > 0 && taskReceiptID.MatchString(candidate.TargetID) && taskReceiptID.MatchString(candidate.Generation) &&
		validFlashPrepareEndpoint(candidate.Endpoint) && desktopDigest.MatchString(candidate.Fingerprint) &&
		candidate.RequireUART != slices.Contains(d.Ports, candidate.Endpoint)
}

func (binding boardTaskBinding) controlResources(serial, connection string) []string {
	if binding.Port != nil {
		return binding.Port.resources(connection)
	}
	if binding.SerialRescue != nil {
		return binding.SerialRescue.resources(serial, connection)
	}
	if binding.Identify != nil {
		return binding.uartIdentifyResources(serial, connection)
	}
	if binding.SlotControl != nil {
		if binding.SlotEvidence != nil && binding.SlotEvidence.UART != "" {
			connection = binding.SlotEvidence.UART
		}
		resources := binding.SlotControl.resources(connection)
		if binding.SlotEvidence != nil && binding.SlotEvidence.USB != nil {
			usb := binding.SlotEvidence.USB
			resources = append(resources, "flash-target:"+usb.TargetID, "flash-usb:local:"+usb.Endpoint)
		}
		return resources
	}
	resources := commandResources(serial, binding.USBPort, binding.LeaseChannel, binding.LeaseID, binding.Issued)
	if binding.Download == nil {
		return resources
	}
	// A USB-only download prepares no port. Its candidate is reserved with
	// its endpoint, like an alternate one, and discard releases both.
	for _, endpoint := range binding.Download.Ports {
		resources = append(resources, "flash-usb:local:"+endpoint)
	}
	if candidate := binding.Download.Candidate; candidate != nil {
		resources = append(resources, "flash-target:"+candidate.TargetID)
		if candidate.RequireUART {
			resources = append(resources, "flash-usb:local:"+candidate.Endpoint)
		}
	}
	return resources
}

func validateControlDownloadHolds(ctx context.Context, tx *sql.Tx, id, serial, connection string, binding boardTaskBinding) error {
	holds, err := manualRecoveryHolds(ctx, tx, id)
	if err != nil {
		return err
	}
	expected := binding.controlResources(serial, connection)
	if len(holds) != len(expected) {
		return controlDownloadHeld
	}
	for _, hold := range holds {
		if hold.State != "active" || !slices.Contains(expected, hold.Resource) {
			return controlDownloadHeld
		}
	}
	return nil
}

func readControlDownloadTargets(ctx context.Context, tx *sql.Tx) ([]flashObservationRow, error) {
	rows, err := tx.QueryContext(ctx, "SELECT "+flashObservedColumns+` FROM flash_targets f WHERE f.present=1
		AND coalesce(json_extract(f.document,'$.superseded_by'),'')='' LIMIT 129`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []flashObservationRow
	for rows.Next() {
		var row flashObservationRow
		if err := row.scan(rows); err != nil {
			return nil, err
		}
		result = append(result, row)
	}
	if len(result) > maxFlashObservations {
		return nil, controlDownloadInvalid
	}
	return result, rows.Err()
}

func downloadTargetAttachment(row flashObservationRow) (string, string, error) {
	var document struct {
		Device   json.RawMessage `json:"device"`
		Endpoint string          `json:"endpoint"`
	}
	if json.Unmarshal(row.Document, &document) != nil {
		return "", "", controlDownloadStale
	}
	selector := string(document.Device)
	observed, err := normalizeObservedFlashDevice(flashObservation{Selector: selector})
	if err != nil || observed.Endpoint != document.Endpoint {
		return "", "", controlDownloadStale
	}
	fingerprint, err := flashExecuteFingerprint(selector)
	return document.Endpoint, fingerprint, err
}

func controlDownloadBaseline(ctx context.Context, tx *sql.Tx, serial string, ports []string) ([]flashTarget, error) {
	rows, err := readControlDownloadTargets(ctx, tx)
	if err != nil {
		return nil, err
	}
	baseline := make([]flashTarget, 0, len(rows))
	for _, row := range rows {
		if row.Serial != nil && *row.Serial != "" && *row.Serial != serial {
			var endpoint string
			var document map[string]json.RawMessage
			if json.Unmarshal(row.Document, &document) != nil || json.Unmarshal(document["endpoint"], &endpoint) != nil {
				return nil, controlDownloadStale
			}
			if slices.Contains(ports, endpoint) {
				return nil, controlDownloadIdentity
			}
		}
		baseline = append(baseline, flashTarget{TargetID: row.ID, Generation: row.Generation})
	}
	return baseline, nil
}

func saveControlDownload(ctx context.Context, tx *sql.Tx, id string, download controlDownloadBinding) error {
	if !download.valid() {
		return controlDownloadInvalid
	}
	encoded, err := json.Marshal(download)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE flash_details SET document=json_set(document,'$.control_download',json(?)) WHERE task_id=?",
		string(encoded), id)
	return err
}

func prepareControlDownload(ctx context.Context, tx *sql.Tx, req controlDownloadRequest, serial, connection string,
	binding boardTaskBinding, now float64) error {
	if binding.Issued || binding.Download != nil || req.Serial != serial || req.Connection != connection || req.Ports == nil || len(req.Ports) > 2 {
		return controlDownloadStale
	}
	if binding.USBOnly {
		return prepareUSBOnlyDownload(ctx, tx, req, serial)
	}
	if err := boardValidateTarget(ctx, tx, serial, connection); err != nil {
		return err
	}
	download := controlDownloadBinding{Ports: []string{}}
	for _, port := range req.Ports {
		selector, err := json.Marshal(map[string][]int{"port_path": port})
		if err != nil {
			return err
		}
		observation, err := normalizeObservedFlashDevice(flashObservation{Selector: string(selector)})
		if err != nil || slices.Contains(download.Ports, observation.Endpoint) {
			return controlDownloadInvalid
		}
		if err := flashEndpointAvailable(ctx, tx, observation.Endpoint, req.TaskID); err != nil {
			if errors.Is(err, flashPrepareBusy) {
				return controlDownloadHeld
			}
			return err
		}
		download.Ports = append(download.Ports, observation.Endpoint)
	}
	baseline, err := controlDownloadBaseline(ctx, tx, serial, download.Ports)
	if err != nil {
		return err
	}
	download.Baseline = baseline
	for _, endpoint := range download.Ports {
		if _, err := tx.ExecContext(ctx, "INSERT INTO flash_resource_holds VALUES(?,?,'active',?)", "flash-usb:local:"+endpoint, req.TaskID, now); err != nil {
			return err
		}
	}
	return saveControlDownload(ctx, tx, req.TaskID, download)
}

func issueControlDownload(ctx context.Context, tx *sql.Tx, id, serial, connection string, binding boardTaskBinding, now float64) error {
	if binding.Download == nil || binding.Download.IssuedAt != 0 {
		return controlDownloadStale
	}
	if err := validateControlDownloadHolds(ctx, tx, id, serial, connection, binding); err != nil {
		return err
	}
	baseline, err := controlDownloadBaseline(ctx, tx, serial, binding.Download.Ports)
	if err != nil {
		return err
	}
	download := *binding.Download
	download.Baseline, download.IssuedAt = baseline, now
	return saveControlDownload(ctx, tx, id, download)
}

func (d controlDownloadBinding) fresh(row flashObservationRow) bool {
	return d.IssuedAt > 0 && row.Present && row.Seen >= d.IssuedAt && !slices.Contains(d.Baseline,
		flashTarget{TargetID: row.ID, Generation: row.Generation})
}

func readPinnedDownloadTarget(ctx context.Context, tx *sql.Tx, serial string, d controlDownloadBinding) (*flashObservationRow, error) {
	candidate := d.Candidate
	if candidate == nil {
		return nil, controlDownloadStale
	}
	var row flashObservationRow
	err := row.scan(tx.QueryRowContext(ctx, "SELECT "+flashObservedColumns+` FROM flash_targets f WHERE f.id=?
		AND coalesce(json_extract(f.document,'$.superseded_by'),'')=''`, candidate.TargetID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, controlDownloadStale
	}
	if err != nil {
		return nil, err
	}
	endpoint, fingerprint, err := downloadTargetAttachment(row)
	if err != nil || row.Generation != candidate.Generation || endpoint != candidate.Endpoint || fingerprint != candidate.Fingerprint ||
		!d.fresh(row) || row.Serial != nil && *row.Serial != "" && *row.Serial != serial {
		return nil, controlDownloadStale
	}
	return &row, nil
}

func matchingDownloadTarget(ctx context.Context, tx *sql.Tx, d controlDownloadBinding, allowUART bool, uartEndpoint string) (*flashObservationRow, bool, error) {
	rows, err := readControlDownloadTargets(ctx, tx)
	if err != nil {
		return nil, false, err
	}
	var peers, alternate []flashObservationRow
	var hinted bool
	for _, row := range rows {
		if !d.fresh(row) {
			continue
		}
		var document struct {
			Endpoint string `json:"endpoint"`
		}
		if json.Unmarshal(row.Document, &document) != nil || !validFlashPrepareEndpoint(document.Endpoint) {
			return nil, false, controlDownloadStale
		}
		if d.USBOnly {
			// The known port only narrows candidates; enumerations on
			// other ports belong to other boards and are ignored.
			if document.Endpoint == d.KnownPort {
				alternate = append(alternate, row)
			}
		} else if slices.Contains(d.Ports, document.Endpoint) {
			peers = append(peers, row)
		} else if allowUART || uartEndpoint != "" {
			alternate = append(alternate, row)
			hinted = document.Endpoint == uartEndpoint
		}
	}
	requireUART := false
	candidates := peers
	// A topology hint may only advance the existing echo check for a single
	// fresh candidate. An unrelated or ambiguous arrival must keep waiting.
	if len(peers) == 0 && (allowUART || d.USBOnly || hinted && len(alternate) == 1) {
		requireUART = true
		candidates = alternate
	}
	if len(candidates) == 0 {
		return nil, false, nil
	}
	if len(candidates) != 1 {
		return nil, false, controlDownloadAmbiguous
	}
	return &candidates[0], requireUART, nil
}

func reserveControlDownloadCandidate(ctx context.Context, tx *sql.Tx, req controlDownloadRequest, serial string,
	d controlDownloadBinding, now float64) (*flashObservationRow, bool, error) {
	if d.Candidate != nil {
		row, err := readPinnedDownloadTarget(ctx, tx, serial, d)
		return row, d.Candidate.RequireUART, err
	}
	row, requireUART, err := matchingDownloadTarget(ctx, tx, d, req.AllowUART, req.UARTEndpoint)
	if err != nil || row == nil {
		return row, requireUART, err
	}
	if row.Serial != nil && *row.Serial != "" && *row.Serial != serial {
		return nil, false, controlDownloadIdentity
	}
	endpoint, fingerprint, err := downloadTargetAttachment(*row)
	if err != nil {
		return nil, false, err
	}
	if err := flashEndpointAvailable(ctx, tx, endpoint, req.TaskID); err != nil {
		if errors.Is(err, flashPrepareBusy) {
			return nil, false, controlDownloadHeld
		}
		return nil, false, err
	}
	var held bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM flash_resource_holds WHERE resource=?)`,
		"flash-target:"+row.ID).Scan(&held); err != nil {
		return nil, false, err
	}
	if held {
		return nil, false, controlDownloadHeld
	}
	if requireUART {
		if _, err := tx.ExecContext(ctx, "INSERT INTO flash_resource_holds VALUES(?,?,'active',?)", "flash-usb:local:"+endpoint, req.TaskID, now); err != nil {
			return nil, false, err
		}
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO flash_resource_holds VALUES(?,?,'active',?)", "flash-target:"+row.ID, req.TaskID, now); err != nil {
		return nil, false, err
	}
	d.Candidate = &controlDownloadCandidate{TargetID: row.ID, Generation: row.Generation, Endpoint: endpoint,
		Fingerprint: fingerprint, RequireUART: requireUART}
	if err := saveControlDownload(ctx, tx, req.TaskID, d); err != nil {
		return nil, false, err
	}
	return row, requireUART, nil
}

func publishControlDownload(ctx context.Context, tx *sql.Tx, req controlDownloadRequest, serial, connection string,
	d controlDownloadBinding, value map[string]json.RawMessage, now float64) (*controlDownloadTarget, error) {
	if d.Candidate == nil || d.Published || req.TargetID != d.Candidate.TargetID || req.Generation != d.Candidate.Generation {
		return nil, controlDownloadStale
	}
	row, err := readPinnedDownloadTarget(ctx, tx, serial, d)
	if err != nil {
		return nil, err
	}
	unique, requireUART, err := matchingDownloadTarget(ctx, tx, d, d.Candidate.RequireUART, "")
	if err != nil {
		return nil, err
	}
	if unique == nil || unique.ID != row.ID || unique.Generation != row.Generation || requireUART != d.Candidate.RequireUART {
		return nil, controlDownloadStale
	}
	if err := permitKnownDownloadBoard(ctx, tx, serial, row.ID); err != nil {
		return nil, err
	}
	fingerprint, err := flashExecuteFingerprint(req.Selector)
	if err != nil || fingerprint != d.Candidate.Fingerprint {
		return nil, controlDownloadStale
	}
	var observed flashPreviewTarget
	if !safeFlashExecuteValue(req.Observation) || json.Unmarshal(req.Observation, &observed) != nil {
		return nil, controlDownloadIdentity
	}
	if d.USBOnly {
		// USB-only: reject BootROM, require loader mode with strong serial
		// equal to target serial in both EEPROM and serialno fields.
		if observed.bootROM() || !observed.ready() || observed.Mode != "loader" ||
			observed.Identity.EEPROM != serial || observed.Identity.Serial != serial || !req.StrongSerial {
			return nil, controlDownloadIdentity
		}
	} else {
		if !observed.bootROM() && (!observed.ready() || observed.Mode != "loader" || observed.Identity.EEPROM != serial || observed.Identity.Serial != serial) {
			return nil, controlDownloadIdentity
		}
		if req.StrongSerial && observed.Identity.Serial != serial || observed.Identity.EEPROM != "" && observed.Identity.EEPROM != serial {
			return nil, controlDownloadIdentity
		}
	}
	if fingerprint, err = flashExecuteFingerprint(string(observed.Device)); err != nil || fingerprint != d.Candidate.Fingerprint {
		return nil, controlDownloadStale
	}
	if d.Candidate.RequireUART && !d.USBOnly {
		var link struct {
			State      string `json:"state"`
			Serial     string `json:"serial"`
			Connection string `json:"connection_id"`
		}
		if json.Unmarshal(observed.UARTLink, &link) != nil || link.State != "linked" || link.Serial != serial || link.Connection != connection {
			return nil, controlDownloadIdentity
		}
	}
	var original, evidence map[string]json.RawMessage
	if json.Unmarshal(row.Document, &original) != nil || original == nil || json.Unmarshal(req.Observation, &evidence) != nil || evidence == nil {
		return nil, controlDownloadInvalid
	}
	for _, key := range []string{"identity", "mode", "usb_link_speed", "chip", "profile", "inspection", "modes", "supported",
		"reason", "diagnostic", "preparable", "label", "uart_link"} {
		if field, ok := evidence[key]; ok {
			original[key] = field
		}
	}
	proof := observedSerial(serial, row.Generation, observed, slices.Contains(d.Ports, d.Candidate.Endpoint), false)
	if proof.Source == "board-binding" {
		var raw []byte
		if err := tx.QueryRowContext(ctx, "SELECT info FROM boards WHERE serial=?", serial).Scan(&raw); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		var info struct {
			Source string `json:"serial_source"`
		}
		if json.Unmarshal(raw, &info) == nil {
			switch info.Source {
			case "eeprom-onie", "device-tree", "uboot-injected", "boot-marker", "soc-sysfs", "fastboot", "eeprom", "bmc":
				proof.BoardSource = info.Source
			}
		}
	}
	original["serial_evidence"], _ = json.Marshal(proof)
	value["serial_evidence"] = original["serial_evidence"]
	document, err := json.Marshal(original)
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE flash_targets SET serial=?,document=?,seen=? WHERE id=? AND generation=?",
		serial, string(document), now, row.ID, row.Generation); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO task_flash_targets VALUES(?,?,?)", req.TaskID, row.ID, row.Generation); err != nil {
		return nil, err
	}
	d.Published, d.Stopped = true, true
	if err := saveControlDownload(ctx, tx, req.TaskID, d); err != nil {
		return nil, err
	}
	result := &controlDownloadTarget{Serial: serial, TargetID: row.ID, Generation: row.Generation}
	value["flash_target"], _ = json.Marshal(result)
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE tasks SET result=?,updated=? WHERE id=?", string(encoded), now, req.TaskID); err != nil {
		return nil, err
	}
	return result, nil
}

// discardControlDownloadCandidate releases a reserved enumeration whose
// identity probe did not verify the board, for example firmware that was still
// running when the controller acted and enumerated before the reset took
// effect. The attachment joins the baseline, so the task waits for a newer
// enumeration of the board. A published target is never withdrawn.
func discardControlDownloadCandidate(ctx context.Context, tx *sql.Tx, req controlDownloadRequest, d controlDownloadBinding) error {
	candidate := d.Candidate
	if candidate == nil || d.Published || req.TargetID != candidate.TargetID || req.Generation != candidate.Generation {
		return controlDownloadStale
	}
	if len(d.Baseline) >= maxFlashObservations {
		return controlDownloadExhausted
	}
	resources := []string{"flash-target:" + candidate.TargetID}
	if candidate.RequireUART {
		// Only an alternate endpoint was reserved with the candidate; a
		// prepared peer port stays held for the whole task.
		resources = append(resources, "flash-usb:local:"+candidate.Endpoint)
	}
	for _, resource := range resources {
		if _, err := tx.ExecContext(ctx, "DELETE FROM flash_resource_holds WHERE resource=? AND task_id=?", resource, req.TaskID); err != nil {
			return err
		}
	}
	d.Baseline = append(d.Baseline, flashTarget{TargetID: candidate.TargetID, Generation: candidate.Generation})
	d.Candidate = nil
	return saveControlDownload(ctx, tx, req.TaskID, d)
}

func permitKnownDownloadBoard(ctx context.Context, tx *sql.Tx, serial, targetID string) error {
	var conflict bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM identity_conflicts WHERE serial=?)
		OR EXISTS(SELECT 1 FROM flash_targets WHERE id<>? AND serial=? AND present=1
		AND coalesce(json_extract(document,'$.superseded_by'),'')='')`, serial, targetID, serial).Scan(&conflict)
	if err != nil {
		return err
	}
	if conflict {
		return controlDownloadIdentity
	}
	return nil
}

func controlDownloadJournal(ctx context.Context, db *sql.Conn, req controlDownloadRequest) (controlDownloadReply, error) {
	if !taskReceiptID.MatchString(req.TaskID) || req.Actor == "" || len(req.Actor) > 320 || len(req.Selector) > 2048 ||
		req.UARTEndpoint != "" && (req.Action != "candidate" || req.AllowUART || !validFlashPrepareEndpoint(req.UARTEndpoint)) ||
		len(req.Observation) > 768<<10 || req.USBObservation != "" && (req.Action != "stopped" ||
		(req.USBObservation != downloadNoMatch && req.USBObservation != downloadOriginalADB)) {
		return controlDownloadReply{}, controlDownloadInvalid
	}
	switch req.Action {
	case "bind-uart", "slot-binding":
		// Steps of a slot identification, which is not a resolved download.
		return boardTransaction(ctx, db, func(tx *sql.Tx) (controlDownloadReply, error) {
			changed := true
			if req.Action == "bind-uart" {
				return controlDownloadReply{Changed: &changed}, bindSlotUART(ctx, tx, req)
			}
			return controlDownloadReply{Changed: &changed}, recordSlotBinding(ctx, tx, req)
		})
	}
	return boardTransaction(ctx, db, func(tx *sql.Tx) (controlDownloadReply, error) {
		var state, actor, client, serial, connection, metadata string
		var cancelled bool
		var saved sql.NullString
		err := tx.QueryRowContext(ctx, `SELECT t.state,t.actor,t.client_id,x.serial,x.connection_id,d.document,t.result,t.cancel_requested
			FROM tasks t JOIN `+boardSingleTarget+` JOIN flash_details d ON d.task_id=t.id
			WHERE t.kind=? AND t.id=?`, controlDownloadKind, req.TaskID).
			Scan(&state, &actor, &client, &serial, &connection, &metadata, &saved, &cancelled)
		if errors.Is(err, sql.ErrNoRows) || err == nil && req.Actor != actor {
			return controlDownloadReply{}, &QueueFailure{404, "task not found"}
		}
		if err != nil {
			return controlDownloadReply{}, err
		}
		var binding boardTaskBinding
		if state != "running" || json.Unmarshal([]byte(metadata), &binding) != nil || !binding.valid(serial, controlDownloadKind) ||
			!binding.ResolveDownload || binding.ControlCleanupFailed {
			return controlDownloadReply{}, controlDownloadStale
		}
		if cancelled && req.Action != "stopped" {
			return controlDownloadReply{}, &QueueFailure{409, "task cancelled"}
		}
		now := desktopJournalTime()
		if req.Action != "stopped" {
			if binding.LeaseID == "" && req.Proof != nil || binding.LeaseID != "" &&
				(req.Proof == nil || req.Proof.ID != binding.LeaseID || req.Proof.Generation != binding.LeaseRevision) {
				return controlDownloadReply{}, deniedBoardLease("stale-lease")
			}
			if err := checkLinkPaths(ctx, tx, serial, linkTaskPaths(controlDownloadKind)...); err != nil {
				return controlDownloadReply{}, err
			}
			if err := checkControlLease(ctx, tx, serial, actor, client, req.Proof, now); err != nil {
				return controlDownloadReply{}, err
			}
		}
		if req.USBOnly != binding.USBOnly && (req.USBOnly || req.Action == "prepare") {
			return controlDownloadReply{}, controlDownloadStale
		}
		if binding.USBOnly && req.Action != "stopped" {
			if err := validateUSBOnlyBoard(ctx, tx, serial); err != nil {
				return controlDownloadReply{}, err
			}
		}
		if err := validateControlDownloadHolds(ctx, tx, req.TaskID, serial, connection, binding); err != nil {
			return controlDownloadReply{}, err
		}
		changed := true
		if req.Action == "prepare" {
			return controlDownloadReply{Changed: &changed}, prepareControlDownload(ctx, tx, req, serial, connection, binding, now)
		}
		value, err := readJournalResult(saved)
		if err != nil {
			return controlDownloadReply{}, err
		}
		var receipt controlReceipt
		if !binding.Issued || binding.Download == nil || binding.Download.IssuedAt == 0 ||
			json.Unmarshal(value["control"], &receipt) != nil || !receipt.dispatched(journalOutcome(value)) {
			return controlDownloadReply{}, controlDownloadStale
		}
		download := *binding.Download
		if download.Stopped && req.Action != "stopped" {
			return controlDownloadReply{}, controlDownloadStale
		}
		switch req.Action {
		case "candidate":
			row, requireUART, err := reserveControlDownloadCandidate(ctx, tx, req, serial, download, now)
			return controlDownloadReply{Target: &row, RequireUART: &requireUART}, err
		case "discard-candidate":
			return controlDownloadReply{Changed: &changed}, discardControlDownloadCandidate(ctx, tx, req, download)
		case "publish":
			if !binding.USBOnly {
				if err := boardValidateTarget(ctx, tx, serial, connection); err != nil {
					return controlDownloadReply{}, err
				}
			}
			target, err := publishControlDownload(ctx, tx, req, serial, connection, download, value, now)
			return controlDownloadReply{FlashTarget: target, Evidence: value["serial_evidence"]}, err
		case "stopped":
			if req.USBObservation != "" {
				if download.Candidate != nil || req.USBObservation == downloadOriginalADB && len(download.Ports) == 0 {
					return controlDownloadReply{}, controlDownloadInvalid
				}
				observation, _ := json.Marshal(req.USBObservation)
				if download.Stopped {
					if string(value["download_observation"]) != string(observation) {
						return controlDownloadReply{}, controlDownloadStale
					}
					return controlDownloadReply{Changed: &changed}, nil
				}
				if _, err := tx.ExecContext(ctx, "UPDATE tasks SET result=json_set(result,'$.download_observation',json(?)) WHERE id=?",
					string(observation), req.TaskID); err != nil {
					return controlDownloadReply{}, err
				}
			}
			download.Stopped = true
			return controlDownloadReply{Changed: &changed}, saveControlDownload(ctx, tx, req.TaskID, download)
		default:
			return controlDownloadReply{}, controlDownloadInvalid
		}
	})
}
