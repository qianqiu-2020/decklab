package stationtask

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

const k1NORWorkspaceProtocol = "spacemit-k1-nor-v1"

type flashWorkspacePartition struct {
	Name   string `json:"name"`
	Offset int64  `json:"offset"`
	Size   int64  `json:"size"`
}

func validK1NORPartition(p flashWorkspacePartition) bool {
	return p.Name == "opensbi" && p.Offset == 448<<10 && p.Size == 192<<10
}

func acceptExecuteWorkspace(ctx context.Context, tx *sql.Tx, req flashPrepareRequest, now float64) (flashPrepareReply, error) {
	original, err := findFlashExecuteRequest(ctx, tx, req)
	if err != nil {
		return flashPrepareReply{}, err
	}
	replayed := original != nil
	if replayed {
		return flashPrepareReply{TaskID: original, Replayed: &replayed}, nil
	}
	if !taskReceiptID.MatchString(req.TargetID) || !taskReceiptID.MatchString(req.Generation) ||
		!validRegistrySerial(req.Serial) || req.BindingRevision != 1 || len(req.ClientID) > 80 {
		return flashPrepareReply{}, flashExecuteInvalid
	}
	d := flashExecuteBinding{Marker: flashExecuteMarker, Attempt: req.TaskID, Serial: req.Serial,
		TargetID: req.TargetID, Generation: req.Generation, Revision: req.BindingRevision,
		AdmittedAt: now, Cleanup: true, SelectionWorkspace: true}
	attachment := d.attachment(req, req.ClientID)
	selected, endpoint, err := probeSelectedTarget(ctx, tx, attachment)
	if err != nil {
		return flashPrepareReply{}, err
	}
	var target flashPreviewTarget
	if json.Unmarshal(selected.Document, &target) != nil || target.Profile.ID != "auto-spacemit-gpt-v1" ||
		target.Profile.Chip != "k3" && target.Profile.Chip != "k1" {
		return flashPrepareReply{}, flashExecuteStale
	}
	switch {
	case target.bootROM():
		if _, _, err := flashEEPROMSelector(string(target.Device)); err != nil {
			return flashPrepareReply{}, flashExecuteStale
		}
		d.WorkspaceBootROM, d.UARTLink = true, target.UARTLink
		d.K1NOROnly = target.Profile.Chip == "k1"
	case target.Profile.Chip == "k3" && target.Mode == "loader" && target.ready():
	default:
		return flashPrepareReply{}, flashExecuteStale
	}
	d.Endpoint = endpoint
	d.USBFingerprint, err = flashExecuteFingerprint(string(target.Device))
	if err != nil {
		return flashPrepareReply{}, err
	}
	if expected, err := flashExecuteFingerprint(req.Selector); err != nil || expected != d.USBFingerprint {
		return flashPrepareReply{}, flashExecuteStale
	}
	if err := permitProbeBoard(ctx, tx, attachment, now); err != nil {
		return flashPrepareReply{}, err
	}
	if err := boardLeaseIdle(ctx, tx, d.Serial); err != nil {
		return flashPrepareReply{}, err
	}
	if err := flashEndpointAvailable(ctx, tx, d.Endpoint, d.Attempt); err != nil {
		return flashPrepareReply{}, err
	}
	details := make(map[string]json.RawMessage)
	if !mergeFlashExecuteFields(req.Details, details, "read_system temporary_snapshot") {
		return flashPrepareReply{}, flashExecuteInvalid
	}
	for _, value := range details {
		if string(value) != "false" && string(value) != "true" {
			return flashPrepareReply{}, flashExecuteInvalid
		}
	}
	if d.K1NOROnly && string(details["read_system"]) == "true" {
		return flashPrepareReply{}, flashExecuteInvalid
	}
	for key, value := range map[string]string{
		"operation": "nor-workspace", "executor": "auto-" + d.TargetID, "write_result": "not-started",
		"verify_result": "not-started", "boot_result": "not-requested", "requested_verification": "required",
	} {
		details[key], _ = json.Marshal(value)
	}
	if err := mergeFlashExecuteBinding(details, d); err != nil {
		return flashPrepareReply{}, err
	}
	encoded, err := encodeFlashExecuteDetails(details)
	if err != nil {
		return flashPrepareReply{}, err
	}
	phase := "reading-nor"
	if d.WorkspaceBootROM {
		phase = "preparing-loader"
	}
	if err := reserveFlashAttempt(ctx, tx, req, d.resources(), phase, encoded, now); err != nil {
		return flashPrepareReply{}, err
	}
	if d.WorkspaceBootROM {
		if err := claimUSBEnumeration(ctx, tx, req.TaskID, "", false, now); err != nil {
			return flashPrepareReply{}, err
		}
	}
	return flashPrepareReply{TaskID: &d.Attempt, Replayed: &replayed}, nil
}

// Publish only the sealed whole-chip download created by this attempt. The
// worker has already verified partition and full-chip hashes of its local file.
func recordFlashWorkspaceSnapshot(ctx context.Context, tx *sql.Tx, req flashPrepareRequest, d flashExecuteBinding,
	details map[string]json.RawMessage) error {
	if !d.SelectionWorkspace || d.Issued || flashExecuteDetailsString(details, "workspace") == "" ||
		len(details["nor_before"]) != 0 {
		return flashExecuteStale
	}
	patch := make(map[string]json.RawMessage)
	if !mergeFlashExecuteFields(req.Details, patch, "inspection nor_before") {
		return flashExecuteInvalid
	}
	var inspection struct {
		Layout   string `json:"layout_digest"`
		Storages []struct {
			Physical   string                    `json:"physical_device"`
			Source     string                    `json:"capacity_source"`
			Size       int64                     `json:"size"`
			Verify     bool                      `json:"verify"`
			Partitions []flashWorkspacePartition `json:"partitions"`
		} `json:"storages"`
	}
	var snapshot struct {
		Layout     string                    `json:"layout_digest"`
		Phase      string                    `json:"phase"`
		Artifact   artifactRecord            `json:"artifact"`
		Partitions []flashWorkspacePartition `json:"partitions"`
	}
	if json.Unmarshal(patch["inspection"], &inspection) != nil || json.Unmarshal(patch["nor_before"], &snapshot) != nil ||
		len(inspection.Storages) != 1 || !desktopDigest.MatchString(inspection.Layout) ||
		snapshot.Layout != inspection.Layout || snapshot.Phase != "before" ||
		!artifactID.MatchString(snapshot.Artifact.ID) || !desktopDigest.MatchString(snapshot.Artifact.SHA256) {
		return flashExecuteInvalid
	}
	storage := inspection.Storages[0]
	validCapacity := storage.Size >= 8<<20 && storage.Size <= 256<<20
	validPartitions := len(snapshot.Partitions) == 6
	if d.K1NOROnly {
		validCapacity = storage.Size == 4<<20 || storage.Size == 8<<20 || storage.Size == 16<<20
		validPartitions = len(snapshot.Partitions) == 1 && len(storage.Partitions) == 1 &&
			validK1NORPartition(snapshot.Partitions[0]) && storage.Partitions[0] == snapshot.Partitions[0]
	}
	if storage.Physical != "" || storage.Source != "spacemit-ram-v1" || !storage.Verify ||
		!validCapacity || !validPartitions || snapshot.Artifact.Size != storage.Size {
		return flashExecuteStale
	}
	row, err := readArtifact(ctx, tx, snapshot.Artifact.ID)
	if err != nil {
		var failure *QueueFailure
		if errors.As(err, &failure) && failure.Status == 404 {
			return flashExecuteSourceChanged
		}
		return err
	}
	if row.Actor != req.Actor || row.Serial != d.Serial || row.Direction != "download" ||
		row.TaskID == nil || *row.TaskID != d.Attempt || row.State != "available" ||
		row.Name != "nor-"+d.Attempt+"-before.bin" || row.Name != snapshot.Artifact.Name ||
		snapshot.Artifact.State != row.State || row.Size != storage.Size ||
		row.Received != row.Size || row.SHA256 != snapshot.Artifact.SHA256 {
		return flashExecuteSourceChanged
	}
	details["inspection"], details["nor_before"] = patch["inspection"], patch["nor_before"]
	return saveFlashExecute(ctx, tx, d, details)
}

func (d flashExecuteBinding) workspaceLoader() flashPreviewBinding {
	chip := "k3"
	if d.K1NOROnly {
		chip = "k1"
	}
	return flashPreviewBinding{Marker: flashPreviewMarker, Attempt: d.Attempt, Serial: d.Serial, TargetID: d.TargetID,
		Generation: d.Generation, Endpoint: d.Endpoint, Fingerprint: d.USBFingerprint, Revision: d.Revision,
		Issued: d.LoaderIssued, BootROM: d.WorkspaceBootROM, Chip: chip, AdmittedAt: d.AdmittedAt,
		UARTLink: d.UARTLink, FinalGeneration: d.FinalGeneration, FinalEndpoint: d.FinalEndpoint,
		FinalFingerprint: d.FinalFingerprint, ObservedLoader: d.LoaderObserved}
}

func (d flashExecuteBinding) effectiveGeneration() string {
	generation, _, _ := d.workspaceLoader().selected()
	return generation
}

func (d flashExecuteBinding) validWorkspaceLoader() bool {
	if !d.WorkspaceBootROM {
		return !d.K1NOROnly && !d.LoaderIssued && d.FinalGeneration == "" && d.FinalEndpoint == "" && d.FinalFingerprint == "" &&
			!d.LoaderObserved && len(d.UARTLink) == 0
	}
	return d.SelectionWorkspace && d.workspaceLoader().valid(d.Attempt) &&
		(!d.Issued && d.SelectionDeadline == 0 && d.PlanID == "" || d.LoaderObserved)
}

func workspaceLoaderRequest(req flashPrepareRequest) flashPreviewRequest {
	return flashPreviewRequest{TaskID: req.TaskID, Actor: req.Actor, TargetID: req.TargetID,
		Generation: req.Generation, Serial: req.Serial, Selector: req.Selector,
		Proof: req.Proof, Observation: req.Observation}
}

func issueFlashWorkspaceLoader(ctx context.Context, tx *sql.Tx, req flashPrepareRequest, d flashExecuteBinding,
	details map[string]json.RawMessage, client string, now float64) error {
	workspace := flashExecuteDetailsString(details, "workspace")
	if !d.WorkspaceBootROM || d.LoaderIssued || workspace == "" || !validFlashPreviewWorkspace(workspace) {
		return flashExecuteStale
	}
	if err := checkFlashExecuteAttachment(ctx, tx, req, d, client, now); err != nil {
		return err
	}
	d.LoaderIssued, d.Cleanup = true, false
	return saveFlashExecute(ctx, tx, d, details)
}

func checkFlashWorkspacePreparation(ctx context.Context, tx *sql.Tx, req flashPrepareRequest, d flashExecuteBinding,
	client string, now float64) error {
	if !d.WorkspaceBootROM || !d.LoaderIssued || d.FinalGeneration != "" || req.Generation != d.Generation ||
		req.TargetID != "" && req.TargetID != d.TargetID {
		return flashExecuteStale
	}
	if err := permitProbeBoard(ctx, tx, d.attachment(req, client), now); err != nil {
		return err
	}
	return flashEndpointAvailable(ctx, tx, d.Endpoint, d.Attempt)
}

func handoffFlashWorkspaceLoader(ctx context.Context, tx *sql.Tx, req flashPrepareRequest, d flashExecuteBinding,
	details map[string]json.RawMessage, client string, now float64) (string, error) {
	if err := checkFlashWorkspacePreparation(ctx, tx, req, d, client, now); err != nil {
		return "", err
	}
	if _, _, err := flashEEPROMSelector(req.Selector); err != nil {
		return "", flashExecuteStale
	}
	prepared, err := stagePreparedLoader(ctx, tx, workspaceLoaderRequest(req), d.workspaceLoader(), client, now)
	if err != nil {
		return "", err
	}
	d.FinalGeneration, d.FinalEndpoint, d.FinalFingerprint = prepared.FinalGeneration, prepared.FinalEndpoint, prepared.FinalFingerprint
	return d.FinalGeneration, saveFlashExecute(ctx, tx, d, details)
}

func publishFlashWorkspaceLoader(ctx context.Context, tx *sql.Tx, req flashPrepareRequest, d flashExecuteBinding,
	details map[string]json.RawMessage, client string, now float64) error {
	if !d.WorkspaceBootROM {
		return flashExecuteStale
	}
	protocol := "spacemit-ram-v1"
	if d.K1NOROnly {
		protocol = k1NORWorkspaceProtocol
	}
	prepared, err := publishPreparedLoader(ctx, tx, workspaceLoaderRequest(req), d.workspaceLoader(), client, now, protocol)
	if err != nil {
		return err
	}
	d.LoaderObserved = prepared.ObservedLoader
	return saveFlashExecute(ctx, tx, d, details)
}
