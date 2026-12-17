package stationtask

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"decklab/mcp-gateway/internal/stationflash"
)

const flashStreamPrepareOperation = "stream-prepare"

var flashStreamPrepareDevice = &QueueFailure{409, "URL flash preparation requires a verified K1 or K3 BootROM and matching RAM loader"}
var flashStreamConfirmation = &QueueFailure{409, "prepared USB loader requires the original URL flash confirmation"}

// Earlier K1 maintenance loaders only support named GPT writes.
func (o flashStreamOptions) ActiveSystemOnly() bool {
	return slices.Equal(o.Media, []string{"system"}) && (o.Storage == "auto" || o.Storage == "active")
}

func (o flashStreamOptions) validForPreparation(chip string) bool {
	return o.OriginalID == "" && o.valid(chip) && (chip == "k3" || o.ActiveSystemOnly() ||
		o.Storage == "auto" || stationflash.IsK1Disk(o.Storage))
}

type flashStreamPreparedTarget struct {
	flashStreamOptions
	TargetID   string `json:"target_id"`
	Generation string `json:"target_generation"`
	Serial     string `json:"serial"`
	Revision   int    `json:"binding_revision"`
}

func (o flashStreamOptions) acceptsSystemDisk(chip, disk string) bool {
	if chip == "k1" && disk == "active" {
		return o.ActiveSystemOnly()
	}
	return (chip == "k3" || stationflash.IsK1Disk(disk)) &&
		slices.Contains(o.Media, "system") && (o.Storage == "auto" || o.Storage == disk) &&
		disk != "auto" && disk != "active" && flashStreamStorage.MatchString(disk)
}

func (d flashPreviewBinding) validK1StreamInventory(raw json.RawMessage, selected string) bool {
	requested := d.StreamOptions.Storage
	if !d.K1DiskLoader {
		if !d.StreamOptions.ActiveSystemOnly() {
			return false
		}
		requested = "active"
	}
	disk, err := stationflash.K1SystemDisk(raw, requested)
	return err == nil && disk == selected
}

// Compare the complete read-only projection (including geometry and GPT),
// never turn an observed physical id into an alias for Fastboot "active".
func checkK1StreamInventory(ctx context.Context, tx *sql.Tx, d flashStreamBinding, req flashPrepareRequest) error {
	if d.Chip != "k1" || d.PreparedFrom == "" {
		return flashStreamInvalid
	}
	prepared, _, state, _, _, err := readFlashPreview(ctx, tx, d.PreparedFrom, req.Actor)
	if err != nil {
		return err
	}
	if state != "completed" || prepared.Chip != d.Chip || prepared.Serial != d.Serial || prepared.TargetID != d.TargetID ||
		prepared.FinalGeneration != d.Generation || prepared.PreparedStorage != d.Storage || !bytes.Equal(prepared.Inventory, req.Inventory) {
		return &QueueFailure{409, "K1 磁盘列表或分区已变化。请重新进入下载模式并准备刷机。"}
	}
	return nil
}

func completeBootROMStreamPreparation(req flashPreviewRequest, d *flashPreviewBinding, result map[string]json.RawMessage) error {
	if d.FinalGeneration == "" || req.Generation != d.FinalGeneration || req.PlanID != "" ||
		len(req.PlanDocument) != 0 {
		return flashPreviewInvalid
	}
	prepared := flashStreamPreparedTarget{flashStreamOptions: *d.StreamOptions, TargetID: d.TargetID,
		Generation: d.FinalGeneration, Serial: d.Serial, Revision: d.Revision}
	if d.Chip == "k1" && slices.Contains(prepared.Media, "nor") && !d.K1DiskLoader {
		return flashPreviewInvalid
	}
	// Keep the original request for idempotency. Pin the write target for
	// confirmation, and retain K1's independent read-only inventory.
	if len(req.Result) != 0 || slices.Contains(prepared.Media, "system") {
		var selected string
		if json.Unmarshal(req.Result, &selected) != nil || !prepared.acceptsSystemDisk(d.Chip, selected) {
			return flashPreviewInvalid
		}
		if d.Chip == "k1" {
			if !d.validK1StreamInventory(req.Inventory, selected) {
				return flashPreviewInvalid
			}
			d.Inventory = req.Inventory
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
		prepared.Chip != d.Chip || d.Chip == "k1" && (slices.Contains(prepared.StreamOptions.Media, "system") != (prepared.PreparedStorage != "") ||
		slices.Contains(prepared.StreamOptions.Media, "nor") && !prepared.K1DiskLoader) {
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
