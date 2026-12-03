package stationtask

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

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
	var target struct {
		Device    json.RawMessage `json:"device"`
		Supported bool            `json:"supported"`
		Mode      string          `json:"mode"`
		Profile   struct {
			ID      string `json:"id"`
			Chip    string `json:"chip_family"`
			BootROM bool   `json:"bootrom_identity"`
		} `json:"profile"`
	}
	if json.Unmarshal(selected.Document, &target) != nil || !target.Supported || target.Mode != "loader" ||
		target.Profile.ID != "auto-spacemit-gpt-v1" || target.Profile.Chip != "k3" || target.Profile.BootROM {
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
	if err := reserveFlashAttempt(ctx, tx, req, d.resources(), "reading-nor", encoded, now); err != nil {
		return flashPrepareReply{}, err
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
			Physical string `json:"physical_device"`
			Source   string `json:"capacity_source"`
			Size     int64  `json:"size"`
			Verify   bool   `json:"verify"`
		} `json:"storages"`
	}
	var snapshot struct {
		Layout     string            `json:"layout_digest"`
		Phase      string            `json:"phase"`
		Artifact   artifactRecord    `json:"artifact"`
		Partitions []json.RawMessage `json:"partitions"`
	}
	if json.Unmarshal(patch["inspection"], &inspection) != nil || json.Unmarshal(patch["nor_before"], &snapshot) != nil ||
		len(inspection.Storages) != 1 || !desktopDigest.MatchString(inspection.Layout) ||
		snapshot.Layout != inspection.Layout || snapshot.Phase != "before" || len(snapshot.Partitions) != 6 ||
		!artifactID.MatchString(snapshot.Artifact.ID) || !desktopDigest.MatchString(snapshot.Artifact.SHA256) {
		return flashExecuteInvalid
	}
	storage := inspection.Storages[0]
	if storage.Physical != "" || storage.Source != "spacemit-ram-v1" || !storage.Verify ||
		storage.Size < 8<<20 || storage.Size > 256<<20 || snapshot.Artifact.Size != storage.Size {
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
