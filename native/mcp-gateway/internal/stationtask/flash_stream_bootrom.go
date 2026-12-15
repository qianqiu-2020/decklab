package stationtask

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
)

const flashStreamPrepareOperation = "stream-prepare"

var flashStreamPrepareDevice = &QueueFailure{409, "URL flash preparation requires a verified K3 BootROM and RAM loader"}
var flashStreamConfirmation = &QueueFailure{409, "prepared USB loader requires the original URL flash confirmation"}

func validBootROMStreamOptions(options flashStreamOptions) bool {
	return options.OriginalID == "" && options.valid("k3")
}

func observedK3StreamLoader(raw json.RawMessage) bool {
	var target struct {
		Profile struct {
			Protocol string `json:"ram_loader_protocol"`
		} `json:"profile"`
	}
	return json.Unmarshal(raw, &target) == nil && target.Profile.Protocol == "spacemit-ram-v1"
}

type flashStreamPreparedTarget struct {
	flashStreamOptions
	TargetID   string `json:"target_id"`
	Generation string `json:"target_generation"`
	Serial     string `json:"serial"`
	Revision   int    `json:"binding_revision"`
}

func (o flashStreamOptions) acceptsSystemDisk(disk string) bool {
	return slices.Contains(o.Media, "system") && (o.Storage == "auto" || o.Storage == disk) &&
		disk != "auto" && disk != "active" && flashStreamStorage.MatchString(disk)
}

func completeBootROMStreamPreparation(req flashPreviewRequest, d *flashPreviewBinding, result map[string]json.RawMessage) error {
	if d.FinalGeneration == "" || req.Generation != d.FinalGeneration || req.PlanID != "" ||
		len(req.PlanDocument) != 0 {
		return flashPreviewInvalid
	}
	prepared := flashStreamPreparedTarget{flashStreamOptions: *d.StreamOptions, TargetID: d.TargetID,
		Generation: d.FinalGeneration, Serial: d.Serial, Revision: d.Revision}
	// Keep the originally requested options for idempotency. Pin an automatic
	// choice to the concrete disk the caller will review and confirm.
	if len(req.Result) != 0 || slices.Contains(prepared.Media, "system") {
		var selected string
		if json.Unmarshal(req.Result, &selected) != nil || !prepared.acceptsSystemDisk(selected) {
			return flashPreviewInvalid
		}
		d.PreparedStorage, prepared.Storage = selected, selected
	}
	encoded, err := json.Marshal(prepared)
	if err != nil {
		return err
	}
	result["ok"] = json.RawMessage(`true`)
	result["stream_preparation"] = encoded
	return nil
}

func validateBootROMStreamConfirmation(ctx context.Context, tx *sql.Tx, d flashStreamBinding, actor string) error {
	var preparationID, preparationActor string
	err := tx.QueryRowContext(ctx, `SELECT t.id,t.actor FROM task_flash_targets x JOIN tasks t ON t.id=x.task_id
		JOIN flash_details p ON p.task_id=t.id
		WHERE x.target_id=? AND t.kind=? AND json_extract(p.document,'$.operation')=?
		AND json_extract(p.document,'$.prepared_target_generation')=?`,
		d.TargetID, flashPreviewKind, flashStreamPrepareOperation, d.Generation).Scan(&preparationID, &preparationActor)
	if errors.Is(err, sql.ErrNoRows) && d.PreparedFrom == "" {
		return nil
	}
	if errors.Is(err, sql.ErrNoRows) || err == nil && d.PreparedFrom != "" && d.PreparedFrom != preparationID {
		return flashStreamStale
	}
	if err != nil {
		return err
	}
	prepared, _, state, _, _, err := readFlashPreview(ctx, tx, preparationID, "")
	if err != nil {
		return err
	}
	if state != "completed" || prepared.StreamOptions == nil || !prepared.ObservedLoader || !prepared.Cleanup || prepared.Recovery ||
		prepared.Serial != d.Serial || prepared.TargetID != d.TargetID || prepared.FinalGeneration != d.Generation ||
		prepared.FinalEndpoint != d.Endpoint || prepared.FinalFingerprint != d.Fingerprint || prepared.Revision != d.Revision ||
		prepared.Chip != d.Chip {
		return flashStreamConfirmation
	}
	if d.PreparedFrom == "" {
		return permitIndependentReadyStream(ctx, tx, d, preparationID)
	}
	// A preparation receipt can be confirmed only by the actor that created it.
	if preparationActor != actor {
		return flashStreamConfirmation
	}
	options, requested := *prepared.StreamOptions, d.flashStreamOptions
	if prepared.PreparedStorage != "" {
		options.Storage = prepared.PreparedStorage
	}
	if options.Source != requested.Source || options.Checksum != requested.Checksum || options.Storage != requested.Storage ||
		options.Reset != requested.Reset || options.Memory != requested.Memory || options.Verify != requested.Verify ||
		!slices.Equal(options.Media, requested.Media) {
		return flashStreamStale
	}
	// A request replay returns before admission. Only a fresh request can
	// reach this guard, and only a stopped unissued child leaves it reusable.
	var consumed bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM task_flash_targets x JOIN tasks t ON t.id=x.task_id
		JOIN flash_details d ON d.task_id=t.id WHERE x.target_id=? AND x.generation=? AND t.kind='flash'
		AND json_extract(d.document,'$.native_stream')=? AND json_extract(d.document,'$.prepared_stream_from')=?
		AND (t.state IN ('queued','running','completed') OR json_extract(d.document,'$.dispatch_issued')=1))`,
		d.TargetID, d.Generation, flashStreamMarker, preparationID).Scan(&consumed); err != nil {
		return err
	}
	if consumed {
		return flashStreamConfirmation
	}
	return nil
}

func permitIndependentReadyStream(ctx context.Context, tx *sql.Tx, d flashStreamBinding, preparationID string) error {
	// The existing stream retry validator already checked the original
	// failure, immutable request options, and the offered archive digest.
	// Only the linked attempt may be retried before any write has succeeded.
	var allowed bool
	if err := tx.QueryRowContext(ctx, `WITH linked AS (
		SELECT t.id,t.state FROM task_flash_targets x JOIN tasks t ON t.id=x.task_id JOIN flash_details f ON f.task_id=t.id
		WHERE x.target_id=? AND x.generation=? AND t.kind='flash' AND json_extract(f.document,'$.native_stream')=?
		AND json_extract(f.document,'$.prepared_stream_from')=?
	) SELECT EXISTS(SELECT 1 FROM linked WHERE state='completed' OR id=?) OR EXISTS(
		SELECT 1 FROM task_flash_targets x JOIN tasks t ON t.id=x.task_id JOIN flash_details f ON f.task_id=t.id
		WHERE x.target_id=? AND x.generation=? AND t.kind='flash' AND t.state='completed'
		AND json_extract(f.document,'$.native_stream')=? AND json_extract(f.document,'$.builtin_layout_from') IN (SELECT id FROM linked)
	)`, d.TargetID, d.Generation, flashStreamMarker, preparationID, d.OriginalID,
		d.TargetID, d.Generation, flashStreamMarker).Scan(&allowed); err != nil {
		return err
	}
	if !allowed {
		return flashStreamConfirmation
	}
	return nil
}
