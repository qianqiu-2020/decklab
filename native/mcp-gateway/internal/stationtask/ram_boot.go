package stationtask

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

const ramBootKind = "ram-boot"
const ramBootMarker = "native-ready-ram-boot-v1"
const ramBootModel = "SpacemiT K3 Pico-ITX"
const k3ReadyRamProtocol = "spacemit-ram-v1"
const k1RAMBootModel = "spacemit k1-x MUSE-Pi-Pro board"
const k1RAMBootProtocol = "spacemit-k1-ramboot-v1"
const k1RAMBootBytes = 16653082624

var ramBootInvalid = &QueueFailure{400, "invalid USB RAM boot request"}
var ramBootStale = &QueueFailure{409, "USB RAM boot task, artifact or attachment changed"}
var ramBootBusy = &QueueFailure{423, "USB RAM boot endpoint or workspace is reserved"}

type ramBootBinding struct {
	Marker           string              `json:"native_ram_boot"`
	Operation        string              `json:"operation"`
	Attempt          string              `json:"attempt_id"`
	Serial           string              `json:"request_serial"`
	Target           string              `json:"target_id"`
	Generation       string              `json:"target_generation"`
	Endpoint         string              `json:"usb_endpoint"`
	Fingerprint      string              `json:"usb_fingerprint"`
	Artifact         string              `json:"artifact_id"`
	Digest           string              `json:"image_sha256"`
	Revision         int                 `json:"binding_revision"`
	Chip             string              `json:"ram_chip_family,omitempty"`
	BootROM          bool                `json:"bootrom_ram_boot,omitempty"`
	AdmittedAt       float64             `json:"reserved_at,omitempty"`
	UARTLink         json.RawMessage     `json:"prepared_uart_link,omitempty"`
	LoaderIssued     bool                `json:"ram_loader_issued,omitempty"`
	FinalGeneration  string              `json:"prepared_target_generation,omitempty"`
	FinalEndpoint    string              `json:"final_usb_endpoint,omitempty"`
	FinalFingerprint string              `json:"final_usb_fingerprint,omitempty"`
	ObservedLoader   bool                `json:"prepared_loader_observed,omitempty"`
	K1Loader         *k1RAMBootLoader    `json:"k1_ram_loader,omitempty"`
	Workspace        string              `json:"workspace,omitempty"`
	Prepared         json.RawMessage     `json:"ram_boot,omitempty"`
	Probing          bool                `json:"dispatch_issued"`
	Transferring     bool                `json:"ram_transfer_issued"`
	Handoff          bool                `json:"ram_handoff_observed"`
	WriteResult      string              `json:"write_result"`
	Cleanup          bool                `json:"cleanup_confirmed"`
	Recovery         bool                `json:"recovery_required"`
	Recovered        *flashProbeRecovery `json:"recovery_confirmation,omitempty"`
}

type k1RAMBootLoader struct {
	Protocol string `json:"protocol"`
	Board    struct {
		Serial   string `json:"serial"`
		Model    string `json:"model"`
		RAMBytes int64  `json:"ram_bytes"`
	} `json:"board"`
}

func (l *k1RAMBootLoader) matches(serial string) bool {
	return l != nil && l.Protocol == k1RAMBootProtocol && l.Board.Serial == serial &&
		l.Board.Model == k1RAMBootModel && l.Board.RAMBytes == k1RAMBootBytes
}

func (b ramBootBinding) chipFamily() string {
	if b.Chip == "" {
		return "k3"
	}
	return b.Chip
}

func (b ramBootBinding) validLoader() bool {
	switch b.chipFamily() {
	case "k1":
		return b.BootROM && (!b.ObservedLoader && b.K1Loader == nil || b.ObservedLoader && b.K1Loader.matches(b.Serial)) &&
			(b.FinalGeneration == "" || b.FinalEndpoint == b.Endpoint && b.FinalFingerprint != b.Fingerprint)
	case "k3":
		return b.K1Loader == nil
	default:
		return false
	}
}

func (b ramBootBinding) valid(id string) bool {
	return b.Marker == ramBootMarker && b.Operation == ramBootKind && b.Attempt == id && b.Revision == 1 &&
		validRegistrySerial(b.Serial) && taskReceiptID.MatchString(b.Target) && taskReceiptID.MatchString(b.Generation) &&
		validFlashPrepareEndpoint(b.Endpoint) && desktopDigest.MatchString(b.Fingerprint) &&
		artifactID.MatchString(b.Artifact) && desktopDigest.MatchString(b.Digest) && b.WriteResult == "not-started" &&
		validFlashPreviewWorkspace(b.Workspace) && (!b.Transferring || b.Probing && len(b.Prepared) != 0 &&
		(!b.BootROM || b.ObservedLoader)) && (!b.Handoff || b.Transferring) &&
		(!b.BootROM || b.AdmittedAt > 0) && (!b.LoaderIssued || b.BootROM && b.Probing && b.Workspace != "") &&
		b.validLoader() && b.preparedBinding().valid(id)
}

func validRamBootQueueRow(id, document string) bool {
	var b ramBootBinding
	return json.Unmarshal([]byte(document), &b) == nil && b.valid(id)
}

// Reuse the exact passive USB transition and active EEPROM verification used
// by ordinary flash previews. The backing task and journal still describe RAM boot.
func (b ramBootBinding) preparedBinding() flashPreviewBinding {
	return flashPreviewBinding{Marker: flashPreviewMarker, Attempt: b.Attempt, Serial: b.Serial,
		TargetID: b.Target, Generation: b.Generation, Endpoint: b.Endpoint, Fingerprint: b.Fingerprint,
		Revision: b.Revision, BootROM: b.BootROM, Chip: b.chipFamily(), AdmittedAt: b.AdmittedAt, Issued: b.LoaderIssued,
		UARTLink: b.UARTLink, FinalGeneration: b.FinalGeneration, FinalEndpoint: b.FinalEndpoint,
		FinalFingerprint: b.FinalFingerprint, ObservedLoader: b.ObservedLoader}
}

func (b *ramBootBinding) rememberLoader(prepared flashPreviewBinding) {
	b.FinalGeneration, b.FinalEndpoint, b.FinalFingerprint = prepared.selected()
	b.ObservedLoader = prepared.ObservedLoader
}

func (b ramBootBinding) resources() []string {
	return append(b.preparedBinding().holds().resources(), "flash-cache-pool:local")
}

func selectedRamBoot(ctx context.Context, tx *sql.Tx, req flashProbeRequest) (endpoint, fingerprint string, target flashPreviewTarget, err error) {
	row, endpoint, err := probeSelectedTarget(ctx, tx, req)
	if err != nil {
		return "", "", target, err
	}
	if json.Unmarshal(row.Document, &target) != nil || target.Profile.ID != "auto-spacemit-gpt-v1" {
		return "", "", target, ramBootStale
	}
	switch target.Profile.Chip {
	case "k1":
		_, fingerprint, err = flashEEPROMSelector(string(target.Device))
		if !target.bootROM() || err != nil {
			return "", "", target, ramBootStale
		}
		return endpoint, fingerprint, target, nil
	case "k3":
		if !target.bootROM() && (!target.ready() || target.Profile.RAMProtocol != k3ReadyRamProtocol) {
			return "", "", target, ramBootStale
		}
	default:
		return "", "", target, ramBootStale
	}
	fingerprint, err = flashExecuteFingerprint(string(target.Device))
	return endpoint, fingerprint, target, err
}

func (b ramBootBinding) check(ctx context.Context, tx *sql.Tx, req flashPrepareRequest, client string, now float64) error {
	prepared := b.preparedBinding()
	if b.chipFamily() == "k3" && b.FinalGeneration != "" && !b.ObservedLoader {
		return checkFlashPreviewAttachment(ctx, tx, flashPreviewRequest{Actor: req.Actor, Generation: req.Generation, Proof: req.Proof}, prepared, client, now)
	}
	generation, expectedEndpoint, expectedFingerprint := prepared.selected()
	if req.Generation != generation {
		return ramBootStale
	}
	probe := flashProbeRequest{Actor: req.Actor, ClientID: client, Serial: b.Serial, TargetID: b.Target, Generation: generation, Proof: req.Proof}
	if b.chipFamily() == "k1" && b.FinalGeneration != "" {
		row, endpoint, err := probeSelectedTarget(ctx, tx, probe)
		if err != nil {
			return err
		}
		var target flashPreviewTarget
		if json.Unmarshal(row.Document, &target) != nil || target.Mode != "loader" || target.Supported || target.Preparable {
			return ramBootStale
		}
		_, fingerprint, err := flashEEPROMSelector(string(target.Device))
		if err != nil || endpoint != expectedEndpoint || fingerprint != expectedFingerprint {
			return ramBootStale
		}
		if err := flashEndpointAvailable(ctx, tx, endpoint, b.Attempt); err != nil {
			return err
		}
		return permitProbeBoard(ctx, tx, probe, now)
	}
	endpoint, fingerprint, target, err := selectedRamBoot(ctx, tx, probe)
	if err != nil {
		return err
	}
	if endpoint != expectedEndpoint || fingerprint != expectedFingerprint || target.Profile.Chip != b.chipFamily() ||
		target.bootROM() != (b.BootROM && b.FinalGeneration == "") {
		return ramBootStale
	}
	return permitProbeBoard(ctx, tx, probe, now)
}

func findRamBoot(ctx context.Context, tx *sql.Tx, req flashPrepareRequest) (*string, error) {
	if !requestIDPattern.MatchString(req.RequestID) || !desktopDigest.MatchString(req.InputDigest) {
		return nil, ramBootInvalid
	}
	var id, saved, kind string
	err := tx.QueryRowContext(ctx, `SELECT f.task_id,f.input_digest,t.kind FROM flash_requests f JOIN tasks t ON t.id=f.task_id
		WHERE f.actor=? AND f.request_id=?`, req.Actor, req.RequestID).Scan(&id, &saved, &kind)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if kind != ramBootKind || saved != req.InputDigest {
		return nil, boardRequestConflict()
	}
	return &id, nil
}

func acceptRamBoot(ctx context.Context, tx *sql.Tx, req flashPrepareRequest, now float64) (flashPrepareReply, error) {
	original, err := findRamBoot(ctx, tx, req)
	if err != nil {
		return flashPrepareReply{}, err
	}
	replayed := original != nil
	if replayed {
		return flashPrepareReply{TaskID: original, Replayed: &replayed}, nil
	}
	if !validRegistrySerial(req.Serial) || !taskReceiptID.MatchString(req.TargetID) || !taskReceiptID.MatchString(req.Generation) ||
		!artifactID.MatchString(req.ArtifactID) || req.BindingRevision != 1 ||
		req.ClientID != "" && (!desktopToken.MatchString(req.ClientID) || len(req.ClientID) > 80) {
		return flashPrepareReply{}, ramBootInvalid
	}
	probe := flashProbeRequest{Actor: req.Actor, ClientID: req.ClientID, Serial: req.Serial, TargetID: req.TargetID, Generation: req.Generation, Proof: req.Proof}
	endpoint, fingerprint, target, err := selectedRamBoot(ctx, tx, probe)
	if err != nil {
		return flashPrepareReply{}, err
	}
	selector, err := flashExecuteFingerprint(req.Selector)
	if err != nil || selector != fingerprint {
		return flashPrepareReply{}, ramBootStale
	}
	if err := permitProbeBoard(ctx, tx, probe, now); err != nil {
		return flashPrepareReply{}, err
	}
	if err := boardLeaseIdle(ctx, tx, req.Serial); err != nil {
		return flashPrepareReply{}, err
	}
	if err := flashEndpointAvailable(ctx, tx, endpoint, req.TaskID); err != nil {
		return flashPrepareReply{}, err
	}
	if err := imagePreparationBlocked(ctx, tx); err != nil {
		return flashPrepareReply{}, err
	}
	row, err := readArtifact(ctx, tx, req.ArtifactID)
	if err != nil {
		return flashPrepareReply{}, err
	}
	if !ownsArtifact(row, req.Actor, &req.Serial) || row.Direction != "upload" || row.State != "ready" ||
		row.TaskID != nil || !desktopDigest.MatchString(row.SHA256) {
		return flashPrepareReply{}, ramBootStale
	}
	b := ramBootBinding{Marker: ramBootMarker, Operation: ramBootKind, Attempt: req.TaskID, Serial: req.Serial, Target: req.TargetID,
		Generation: req.Generation, Endpoint: endpoint, Fingerprint: fingerprint, Artifact: row.ID, Digest: row.SHA256, Revision: req.BindingRevision, WriteResult: "not-started"}
	if target.Profile.Chip == "k1" {
		b.Chip = "k1"
	}
	if target.bootROM() {
		b.BootROM, b.AdmittedAt, b.UARTLink = true, now, target.UARTLink
	}
	metadata, err := json.Marshal(b)
	if err != nil {
		return flashPrepareReply{}, err
	}
	for _, entry := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO tasks VALUES(?,'ram-boot',?,?,'running','{"phase":"checking-upload"}',
			'{"_task_outcome":"not-issued","write_result":"not-started"}','',?,?,0)`, []any{req.TaskID, req.Actor, req.ClientID, now, now}},
		{`INSERT INTO task_flash_targets VALUES(?,?,?)`, []any{req.TaskID, b.Target, b.Generation}},
		{`INSERT INTO task_board_targets VALUES(?,?)`, []any{req.TaskID, b.Serial}},
		{`INSERT INTO flash_requests VALUES(?,?,?,?)`, []any{req.Actor, req.RequestID, req.InputDigest, req.TaskID}},
		{`INSERT INTO flash_details VALUES(?,?,0)`, []any{req.TaskID, string(metadata)}},
		{`UPDATE transfer_artifacts SET state='claimed',task_id=?,updated=? WHERE id=?`, []any{req.TaskID, now, row.ID}},
	} {
		if _, err := tx.ExecContext(ctx, entry.sql, entry.args...); err != nil {
			return flashPrepareReply{}, err
		}
	}
	for _, resource := range b.resources() {
		if _, err := tx.ExecContext(ctx, `INSERT INTO flash_resource_holds VALUES(?,?,'active',?)`, resource, req.TaskID, now); err != nil {
			return flashPrepareReply{}, err
		}
	}
	if err := claimUSBEnumeration(ctx, tx, req.TaskID, "", false, now); err != nil {
		return flashPrepareReply{}, err
	}
	return flashPrepareReply{TaskID: &req.TaskID, Replayed: &replayed}, nil
}

func readRamBoot(ctx context.Context, tx *sql.Tx, id string) (b ramBootBinding, state, actor, client string, cancelled bool, err error) {
	var raw string
	err = tx.QueryRowContext(ctx, `SELECT f.document,t.state,t.actor,t.client_id,t.cancel_requested FROM flash_details f JOIN tasks t
		ON t.id=f.task_id JOIN task_flash_targets x ON x.task_id=t.id AND x.target_id=json_extract(f.document,'$.target_id')
		AND x.generation=json_extract(f.document,'$.target_generation') JOIN task_board_targets s
		ON s.task_id=t.id AND s.serial=json_extract(f.document,'$.request_serial') WHERE t.id=? AND t.kind='ram-boot'`, id).
		Scan(&raw, &state, &actor, &client, &cancelled)
	if errors.Is(err, sql.ErrNoRows) {
		err = &QueueFailure{404, "task not found"}
	}
	if err == nil && (json.Unmarshal([]byte(raw), &b) != nil || !b.valid(id)) {
		err = ramBootStale
	}
	return
}

func saveRamBoot(ctx context.Context, tx *sql.Tx, b ramBootBinding) error {
	metadata, err := json.Marshal(b)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE flash_details SET document=? WHERE task_id=?`, string(metadata), b.Attempt)
	return err
}

func verifyRamBootArtifact(ctx context.Context, tx *sql.Tx, b ramBootBinding) error {
	row, err := readArtifact(ctx, tx, b.Artifact)
	if err != nil {
		return err
	}
	if row.State != "claimed" || row.TaskID == nil || *row.TaskID != b.Attempt || row.SHA256 != b.Digest {
		return ramBootStale
	}
	return nil
}

func (b ramBootBinding) validPayload(raw json.RawMessage) bool {
	var receipt struct {
		ImageDigest  string   `json:"image_sha256"`
		Board        string   `json:"board_model"`
		Chip         string   `json:"chip"`
		Architecture string   `json:"architecture"`
		RAMBytes     int64    `json:"ram_bytes"`
		Estimated    int64    `json:"estimated_min_ram_bytes"`
		Disabled     []string `json:"disabled_device_tree_nodes"`
		Files        map[string]struct {
			Size   int64  `json:"size"`
			Digest string `json:"sha256"`
		} `json:"files"`
	}
	if len(raw) == 0 || !safeFlashExecuteValue(raw) || json.Unmarshal(raw, &receipt) != nil || receipt.ImageDigest != b.Digest ||
		receipt.Chip != b.chipFamily() || receipt.Architecture != "riscv64" || len(receipt.Disabled) == 0 || len(receipt.Files) != 3 {
		return false
	}
	if receipt.Chip == "k1" {
		if !b.K1Loader.matches(b.Serial) || receipt.Board != b.K1Loader.Board.Model ||
			receipt.RAMBytes != b.K1Loader.Board.RAMBytes || receipt.Estimated <= 0 || receipt.Estimated > receipt.RAMBytes {
			return false
		}
	} else if receipt.Board != ramBootModel {
		return false
	}
	for _, name := range []string{"Image", "board.dtb", "initrd.img"} {
		file := receipt.Files[name]
		if file.Size <= 0 || !desktopDigest.MatchString(file.Digest) {
			return false
		}
	}
	return true
}

func (b *ramBootBinding) recordK1Loader(ctx context.Context, tx *sql.Tx, req flashPrepareRequest, client string, now float64) error {
	if b.FinalGeneration == "" || b.ObservedLoader || req.TargetID != "" && req.TargetID != b.Target {
		return ramBootStale
	}
	if err := b.check(ctx, tx, req, client, now); err != nil {
		return err
	}
	var observation struct {
		k1RAMBootLoader
		Device json.RawMessage `json:"device"`
	}
	if !safeFlashExecuteValue(req.Observation) || json.Unmarshal(req.Observation, &observation) != nil ||
		!observation.matches(b.Serial) {
		return ramBootStale
	}
	device, fingerprint, err := flashEEPROMSelector(string(observation.Device))
	if err != nil || device.Endpoint != b.FinalEndpoint || fingerprint != b.FinalFingerprint {
		return ramBootStale
	}
	// This specialized loader is authorized for this RAM task only.
	b.K1Loader, b.ObservedLoader = &observation.k1RAMBootLoader, true
	return saveRamBoot(ctx, tx, *b)
}

func finishRamBoot(ctx context.Context, tx *sql.Tx, b ramBootBinding, req flashPrepareRequest, state string, now float64) error {
	result := map[string]any{"write_result": "not-started", "_task_outcome": "not-issued"}
	if b.Transferring || b.LoaderIssued {
		result["_task_outcome"] = "unknown"
	}
	if state == "completed" {
		var value struct {
			Handoff string `json:"handoff"`
		}
		if !b.Transferring || !req.Cleanup || json.Unmarshal(req.Result, &value) != nil || value.Handoff != "acknowledged" {
			return ramBootInvalid
		}
		result["handoff"], result["ram_boot"], result["_task_outcome"] = value.Handoff, b.Prepared, "observed"
	}
	b.Cleanup, b.Recovery = req.Cleanup, !req.Cleanup
	if err := saveRamBoot(ctx, tx, b); err != nil {
		return err
	}
	data, err := json.Marshal(result)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE tasks SET state=?,result=?,error=?,updated=? WHERE id=?`, state, string(data), req.Error, now, b.Attempt); err != nil {
		return err
	}
	if req.Cleanup {
		if err := releaseFlashPreviewClaims(ctx, tx, b.Attempt, now); err != nil {
			return err
		}
	}
	return finishBoardHolds(ctx, tx, b.Attempt, now, req.Cleanup)
}

func recoverRamBoot(ctx context.Context, tx *sql.Tx, b ramBootBinding, req flashPrepareRequest, state string, now float64) error {
	reason := strings.TrimSpace(req.Reason)
	if !req.Stopped || req.WorkerActive || !terminalForRecovery(state) || req.Attempt != b.Attempt ||
		req.TargetID != b.Target || req.Generation != "" && req.Generation != b.Generation && req.Generation != b.FinalGeneration || reason == "" || len(reason) > 2048 ||
		strings.ContainsFunc(reason, func(r rune) bool { return r < 32 || (r >= 127 && r <= 159) }) {
		return ramBootStale
	}
	if b.Recovered != nil && b.Cleanup && !b.Recovery {
		return nil
	}
	if !b.Recovery || b.Cleanup {
		return ramBootStale
	}
	if err := requireFlashTaskHolds(ctx, tx, b.Attempt, "recovery", b.resources(), ramBootBusy); err != nil {
		return err
	}
	if err := verifyRamBootArtifact(ctx, tx, b); err != nil {
		return err
	}
	if err := releaseFlashPreviewClaims(ctx, tx, b.Attempt, now); err != nil {
		return err
	}
	b.Cleanup, b.Recovery = true, false
	b.Recovered = &flashProbeRecovery{Attempt: b.Attempt, Actor: req.Actor, Reason: reason, At: now, Stopped: true}
	if err := saveRamBoot(ctx, tx, b); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO events(serial,ts,actor,action,detail) VALUES(?,?,?,'flash-recovery-confirmed',?)`, b.Serial, now, req.Actor, b.Attempt+": "+reason); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE tasks SET updated=? WHERE id=?`, now, b.Attempt); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM flash_resource_holds WHERE task_id=? AND state='recovery'`, b.Attempt)
	return err
}

func restartRamBoot(ctx context.Context, tx *sql.Tx, id string, now float64) error {
	b, state, _, _, _, err := readRamBoot(ctx, tx, id)
	if err != nil {
		return err
	}
	if state != "running" {
		return ramBootStale
	}
	if err := requireFlashTaskHolds(ctx, tx, id, "active", b.resources(), ramBootBusy); err != nil {
		return err
	}
	return finishRamBoot(ctx, tx, b, flashPrepareRequest{Cleanup: !b.Probing, Error: interruptedReason}, "interrupted", now)
}

func ramBootJournal(ctx context.Context, db *sql.Conn, req flashPrepareRequest) (flashPrepareReply, error) {
	if req.Actor == "" || len(req.Actor) > 80 || req.Action != "ram-match" && !taskReceiptID.MatchString(req.TaskID) ||
		len(req.Error) > 2048 || len(req.Selector) > 2048 || len(req.Event) > 8192 || len(req.Result) > 65536 || len(req.Observation) > 64<<10 || !validFlashPreviewWorkspace(req.Workspace) {
		return flashPrepareReply{}, ramBootInvalid
	}
	return boardTransaction(ctx, db, func(tx *sql.Tx) (flashPrepareReply, error) {
		now := desktopJournalTime()
		switch req.Action {
		case "ram-match":
			id, err := findRamBoot(ctx, tx, req)
			return flashPrepareReply{TaskID: id}, err
		case "ram-accept":
			return acceptRamBoot(ctx, tx, req, now)
		}
		b, state, actor, client, cancelled, err := readRamBoot(ctx, tx, req.TaskID)
		if err != nil {
			return flashPrepareReply{}, err
		}
		changed := true
		reply := flashPrepareReply{Changed: &changed}
		if req.Action == "ram-recover" {
			if req.Actor != "web" && (!flashRecoveryMaintainer(req.Actor, req.Maintainer) || actor != req.Actor ||
				!matchesScopedFlashRecovery(req.Actor, req.Serial, req.Generation, b.Serial, b.Generation, b.FinalGeneration)) {
				return flashPrepareReply{}, ramBootStale
			}
			reply.Workspace = b.Workspace
			return reply, recoverRamBoot(ctx, tx, b, req, state, now)
		}
		if state != "running" || actor != req.Actor {
			return flashPrepareReply{}, ramBootStale
		}
		if err := requireFlashTaskHolds(ctx, tx, b.Attempt, "active", b.resources(), ramBootBusy); err != nil {
			return flashPrepareReply{}, err
		}
		if cancelled && req.Action != "ram-finish" {
			return flashPrepareReply{}, &QueueFailure{409, "task cancelled"}
		}
		switch req.Action {
		case "ram-check", "ram-issue", "ram-loader-issue", "ram-transfer":
			if err := b.check(ctx, tx, req, client, now); err != nil {
				return flashPrepareReply{}, err
			}
			if err := verifyRamBootArtifact(ctx, tx, b); err != nil {
				return flashPrepareReply{}, err
			}
			if req.Action == "ram-issue" {
				if b.Probing {
					return flashPrepareReply{}, ramBootStale
				}
				b.Probing = true
				return reply, saveRamBoot(ctx, tx, b)
			}
			if req.Action == "ram-loader-issue" {
				if !b.BootROM || !b.Probing || b.LoaderIssued || b.Workspace == "" {
					return flashPrepareReply{}, ramBootStale
				}
				b.LoaderIssued = true
				return reply, saveRamBoot(ctx, tx, b)
			}
			if req.Action == "ram-transfer" {
				if !b.Probing || b.Transferring || b.Workspace == "" || b.BootROM && !b.ObservedLoader || !b.validPayload(req.Result) {
					return flashPrepareReply{}, ramBootStale
				}
				b.Transferring, b.Prepared = true, req.Result
				return reply, saveRamBoot(ctx, tx, b)
			}
			return reply, nil
		case "ram-handoff", "ram-loader-observation":
			if !b.LoaderIssued || b.Transferring || b.Workspace == "" {
				return flashPrepareReply{}, ramBootStale
			}
			if err := verifyRamBootArtifact(ctx, tx, b); err != nil {
				return flashPrepareReply{}, err
			}
			handoff := flashPreviewRequest{Actor: req.Actor, Serial: req.Serial, TargetID: req.TargetID,
				Generation: req.Generation, Proof: req.Proof, Selector: req.Selector, Observation: req.Observation}
			var prepared flashPreviewBinding
			if req.Action == "ram-handoff" {
				if b.chipFamily() == "k1" {
					selected, fingerprint, err := flashEEPROMSelector(req.Selector)
					if err != nil || selected.Endpoint != b.Endpoint || fingerprint == b.Fingerprint {
						return flashPrepareReply{}, ramBootStale
					}
				}
				prepared, err = stagePreparedLoader(ctx, tx, handoff, b.preparedBinding(), client, now)
				reply.Generation = prepared.FinalGeneration
			} else if b.chipFamily() == "k1" {
				return reply, b.recordK1Loader(ctx, tx, req, client, now)
			} else {
				prepared, err = publishPreparedLoader(ctx, tx, handoff, b.preparedBinding(), client, now, k3ReadyRamProtocol)
			}
			if err != nil {
				return flashPrepareReply{}, err
			}
			b.rememberLoader(prepared)
			return reply, saveRamBoot(ctx, tx, b)
		case "ram-workspace":
			if !b.Probing || req.Workspace == "" || b.Workspace != "" && b.Workspace != req.Workspace {
				return flashPrepareReply{}, ramBootStale
			}
			b.Workspace = req.Workspace
			return reply, saveRamBoot(ctx, tx, b)
		case "ram-event":
			if !b.Probing {
				return flashPrepareReply{}, ramBootStale
			}
			var event struct {
				Phase string `json:"phase"`
			}
			if json.Unmarshal(req.Event, &event) != nil || !safeFlashExecuteValue(req.Event) {
				return flashPrepareReply{}, ramBootInvalid
			}
			if event.Phase == "ramboot-handoff" {
				if !b.Transferring {
					return flashPrepareReply{}, ramBootStale
				}
				b.Handoff = true
				if err := saveRamBoot(ctx, tx, b); err != nil {
					return flashPrepareReply{}, err
				}
			}
			return reply, appendFlashPrepareEvent(ctx, tx, b.Attempt, req.Event, now)
		case "ram-finish":
			next := "completed"
			if req.Cancelled || cancelled && !b.Transferring {
				next = "cancelled"
			} else if req.Error != "" {
				next = "failed"
			}
			return reply, finishRamBoot(ctx, tx, b, req, next, now)
		default:
			return flashPrepareReply{}, ramBootInvalid
		}
	})
}
