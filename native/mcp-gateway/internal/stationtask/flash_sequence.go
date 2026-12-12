package stationtask

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

var invalidFlashSequence = &QueueFailure{400, "invalid custom Fastboot sequence"}

type flashSequenceSource struct {
	ID     string `json:"artifact_id"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type flashSequence struct {
	Name     string                `json:"name"`
	Revision string                `json:"revision"`
	Script   string                `json:"script"`
	Steps    int                   `json:"step_count"`
	Sources  []flashSequenceSource `json:"sources,omitempty"`
}

func (s flashSequence) valid() bool {
	if name := strings.TrimSpace(s.Name); name == "" || name != s.Name || len(name) > 240 ||
		strings.ContainsFunc(name, func(r rune) bool { return r < 32 || r == 127 }) ||
		!desktopDigest.MatchString(s.Revision) || s.Steps < 1 || s.Steps > 100 ||
		len(s.Sources) > s.Steps || len(s.Script) == 0 || len(s.Script) > 32<<10 {
		return false
	}
	// The collector submits one normalized line per step. Keep that bound
	// when reserving whole commands in a terminal record. File names are
	// at most 240 bytes and wire commands at most 256 bytes.
	lines := strings.Split(s.Script, "\n")
	if len(lines) != s.Steps {
		return false
	}
	for _, line := range lines {
		if len(line) > len("fastboot ")+256 || line == "" || strings.HasPrefix(line, "#") {
			return false
		}
	}
	seen := make(map[string]bool)
	for _, source := range s.Sources {
		if !taskReceiptID.MatchString(source.ID) || source.Size <= 0 || source.Size > 1<<30 ||
			!desktopDigest.MatchString(source.SHA256) || seen[source.ID] {
			return false
		}
		seen[source.ID] = true
	}
	return true
}

type flashSequenceTarget struct {
	TargetID   string `json:"target_id"`
	Generation string `json:"target_generation"`
	Endpoint   string `json:"usb_endpoint"`
}

func (t flashSequenceTarget) valid() bool {
	return taskReceiptID.MatchString(t.TargetID) && taskReceiptID.MatchString(t.Generation) && validProbeEndpoint(t.Endpoint)
}

func (d flashProbeDetails) currentTarget() flashSequenceTarget {
	if d.Current != nil {
		return *d.Current
	}
	return flashSequenceTarget{TargetID: d.TargetID, Generation: d.Generation, Endpoint: d.Endpoint}
}

// sequenceIdentityProven mirrors controlled download: an enumeration on the
// port chain the task already holds is the board's by that exclusive hold,
// because neither ROM nor SPL answers a serial. Another port chain only
// recognizes the board serial itself, matching Python's _verified: the EEPROM
// or reported serial from the probe, or the USB iSerialNumber the host read.
// A BootROM or a console echo cannot stand in for the serial there, because
// neither tells which board is on the new path. Another board's serial is a
// mismatch either way. The probe's EEPROM and reported serials are compared
// exactly, as Python's _evidence does before _verified runs; only the host's
// descriptor serial is compared without case, because hosts may report it in
// either case. Go must never accept a target the collector would refuse.
func sequenceIdentityProven(observed flashPreviewTarget, serial string, samePort bool) bool {
	reported, eeprom := sequenceBoardSerial(observed.Identity.Serial), sequenceBoardSerial(observed.Identity.EEPROM)
	if reported != "" && reported != serial || eeprom != "" && eeprom != serial {
		return false
	}
	if samePort {
		return true
	}
	return serial != "" && (eeprom == serial || reported == serial || descriptorMatches(observed, serial))
}

// sequenceBoardSerial drops the defaults firmware reports instead of a board
// serial, such as K1 SPL's 0123456789ABCDEF; it mirrors placeholder_serial in
// decklab_core/flash_discovery.py.
// tests/test_placeholder_serials.py keeps the two tables equal.
func sequenceBoardSerial(value string) string {
	compact := strings.NewReplacer("-", "", ":", "").Replace(strings.ToLower(strings.TrimSpace(value)))
	switch compact {
	case "unknown", "unknow", "default", "serial", "serialno", "0123456789", "123456789", "12345678", "1234567890",
		"abcdef", "none", "null", "dfudevice", "spacemit", "fastboot", "device", "123456789abcdef", "0123456789abcdef":
		return ""
	}
	for _, char := range compact {
		if char != rune(compact[0]) {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// retargetFlashSequence pins the enumeration a wait-usb step verified, so the
// task's holds follow the board to its new generation or USB path.
func retargetFlashSequence(ctx context.Context, tx *sql.Tx, req flashProbeRequest, d flashProbeDetails, now float64) error {
	current := d.currentTarget()
	if d.Sequence == nil || d.Phase != "inspection-issued" || !taskReceiptID.MatchString(req.NextTarget) ||
		!taskReceiptID.MatchString(req.NextGen) || !safeFlashExecuteValue(req.Document) {
		return invalidFlashSequence
	}
	if req.NextTarget == current.TargetID && req.NextGen == current.Generation {
		return flashProbeStale
	}
	var row flashObservationRow
	err := row.scan(tx.QueryRowContext(ctx, "SELECT "+flashObservedColumns+" FROM flash_targets f WHERE f.id=?", req.NextTarget))
	if errors.Is(err, sql.ErrNoRows) {
		return flashProbeStale
	}
	if err != nil {
		return err
	}
	var stored struct {
		Device     json.RawMessage `json:"device"`
		Endpoint   string          `json:"endpoint"`
		Superseded string          `json:"superseded_by"`
	}
	if json.Unmarshal(row.Document, &stored) != nil {
		return flashProbeStale
	}
	observed, err := normalizeObservedFlashDevice(flashObservation{Selector: string(stored.Device)})
	if err != nil || observed.Endpoint != stored.Endpoint || !validProbeEndpoint(stored.Endpoint) || !row.Present ||
		stored.Superseded != "" || row.Generation != req.NextGen || !selectedSequenceAttachment(row.Document) ||
		row.Serial != nil && *row.Serial != "" && *row.Serial != d.Serial {
		return flashProbeStale
	}
	var evidence flashPreviewTarget
	if json.Unmarshal(req.Document, &evidence) != nil {
		return invalidFlashSequence
	}
	expected, err := flashExecuteFingerprint(string(stored.Device))
	if err != nil {
		return flashProbeStale
	}
	if fingerprint, err := flashExecuteFingerprint(string(evidence.Device)); err != nil || fingerprint != expected {
		return flashProbeStale
	}
	if d.Serial != "" {
		// The task's own previous attachment may still be listed until the
		// next discovery snapshot; any other present target of this board is
		// a conflict, as in controlled download.
		var conflict bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM identity_conflicts WHERE serial=?)
			OR EXISTS(SELECT 1 FROM flash_targets WHERE id NOT IN (?,?) AND serial=? AND present=1
			AND coalesce(json_extract(document,'$.superseded_by'),'')='')`,
			d.Serial, row.ID, current.TargetID, d.Serial).Scan(&conflict); err != nil {
			return err
		}
		if conflict || !sequenceIdentityProven(evidence, d.Serial, stored.Endpoint == current.Endpoint) {
			return flashProbeStale
		}
	}
	next := flashSequenceTarget{TargetID: row.ID, Generation: row.Generation, Endpoint: stored.Endpoint}
	var busy bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM flash_resource_holds WHERE resource IN (?,?,?) AND task_id<>?)`,
		"flash-target:"+next.TargetID, "flash-usb:local:"+next.Endpoint,
		"board-test-usb:"+strings.Replace(next.Endpoint, ".", "-", 1), req.TaskID).Scan(&busy); err != nil {
		return err
	}
	if busy {
		return flashProbeHeld
	}
	samePort := stored.Endpoint == current.Endpoint
	d.Evidence = observedSerial(d.Serial, row.Generation, evidence, samePort, !samePort)
	if d.Serial != "" {
		var original, fields map[string]json.RawMessage
		if json.Unmarshal(row.Document, &original) != nil || original == nil || json.Unmarshal(req.Document, &fields) != nil {
			return invalidFlashSequence
		}
		for _, key := range []string{"identity", "mode", "usb_link_speed", "chip", "profile", "inspection", "modes", "supported",
			"reason", "diagnostic", "preparable", "label", "uart_link"} {
			if field, ok := fields[key]; ok {
				original[key] = field
			}
		}
		original["serial_evidence"], _ = json.Marshal(d.Evidence)
		document, err := json.Marshal(original)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE flash_targets SET serial=?,document=?,seen=? WHERE id=? AND generation=?",
			d.Serial, string(document), now, row.ID, row.Generation); err != nil {
			return err
		}
	}
	previous := flashProbeResources(d)
	d.Current = &next
	for _, resource := range previous {
		if _, err := tx.ExecContext(ctx, "DELETE FROM flash_resource_holds WHERE resource=? AND task_id=?", resource, req.TaskID); err != nil {
			return err
		}
	}
	for _, resource := range flashProbeResources(d) {
		if _, err := tx.ExecContext(ctx, "INSERT INTO flash_resource_holds VALUES(?,?,'active',?)", resource, req.TaskID, now); err != nil {
			return err
		}
	}
	return saveFlashProbeDetails(ctx, tx, req.TaskID, d)
}

func selectedSequenceAttachment(raw json.RawMessage) bool {
	var observation struct {
		Device flashUSBSelector `json:"device"`
	}
	return json.Unmarshal(raw, &observation) == nil &&
		observation.Device.USBAddress != nil && observation.Device.VendorID != nil && observation.Device.ProductID != nil
}

func matchFlashSequence(ctx context.Context, tx *sql.Tx, req flashProbeRequest) (*string, error) {
	if req.Actor != "web" && !boardGrantActor.MatchString(req.Actor) {
		return nil, &QueueFailure{403, "custom Fastboot requires a registered maintenance identity"}
	}
	if !requestIDPattern.MatchString(req.RequestID) || !desktopDigest.MatchString(req.InputDigest) {
		return nil, invalidFlashSequence
	}
	var id, digest, kind, operation string
	err := tx.QueryRowContext(ctx, `SELECT r.task_id,r.input_digest,t.kind,coalesce(json_extract(d.document,'$.operation'),'')
		FROM flash_requests r JOIN tasks t ON t.id=r.task_id JOIN flash_details d ON d.task_id=t.id
		WHERE r.actor=? AND r.request_id=?`, req.Actor, req.RequestID).Scan(&id, &digest, &kind, &operation)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if digest != req.InputDigest || kind != flashProbeKind || operation != "fastboot-sequence" {
		return nil, boardRequestConflict()
	}
	return &id, nil
}

func claimFlashSequenceSources(ctx context.Context, tx *sql.Tx, req flashProbeRequest, now float64) error {
	for _, source := range req.Sequence.Sources {
		result, err := tx.ExecContext(ctx, `UPDATE transfer_artifacts SET state='claimed',task_id=?,updated=?
			WHERE id=? AND direction='upload' AND state='ready' AND received=size AND size=? AND sha256=?
			AND (?='web' OR (actor=? AND serial=?))`,
			req.TaskID, now, source.ID, source.Size, source.SHA256, req.Actor, req.Actor, req.Serial)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if count != 1 {
			return &QueueFailure{409, "Fastboot download file changed or is occupied"}
		}
	}
	return nil
}

func finishFlashSequence(ctx context.Context, tx *sql.Tx, req flashProbeRequest, d flashProbeDetails, now float64) error {
	issued := d.Phase == "inspection-issued"
	if req.Error != "" {
		state, outcome := "failed", "not-issued"
		if req.Cancelled {
			state = "cancelled"
		}
		if issued {
			d.Cleanup = req.Cleanup
			safe, err := d.sequenceFailure(ctx, tx)
			if err != nil {
				return err
			}
			d.Write, outcome = "unknown", "unknown"
			if safe {
				d.Write, outcome = "not-started", "not-issued"
			}
			if d.Failure != nil {
				req.Error = d.Failure.summary(req.Error)
			}
		}
		if err := terminalFlashProbe(ctx, tx, req.TaskID, d, state, outcome, req.Error, req.Cleanup, now); err != nil {
			return err
		}
		return recordSequenceTarget(ctx, tx, req.TaskID, d)
	}
	var result struct {
		Steps int `json:"steps_completed"`
	}
	if !issued || !req.Cleanup || json.Unmarshal(req.Document, &result) != nil || result.Steps != d.Sequence.Steps {
		return invalidFlashSequence
	}
	d.Write = ""
	if err := terminalFlashProbe(ctx, tx, req.TaskID, d, "completed", "observed", "", true, now); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE tasks SET result=json_set(result,'$.steps_completed',?) WHERE id=?`, result.Steps, req.TaskID); err != nil {
		return err
	}
	return recordSequenceTarget(ctx, tx, req.TaskID, d)
}

// recordSequenceTarget reports the verified enumeration a wait-usb step moved
// to, so the next operation uses that target generation.
func recordSequenceTarget(ctx context.Context, tx *sql.Tx, id string, d flashProbeDetails) error {
	if d.Current == nil || d.Serial == "" {
		return nil
	}
	target, err := json.Marshal(controlDownloadTarget{Serial: d.Serial, TargetID: d.Current.TargetID, Generation: d.Current.Generation})
	if err != nil {
		return err
	}
	proof, _ := json.Marshal(d.Evidence)
	_, err = tx.ExecContext(ctx, `UPDATE tasks SET result=json_set(result,'$.flash_target',json(?),'$.serial_evidence',json(?)) WHERE id=?`, string(target), string(proof), id)
	return err
}
