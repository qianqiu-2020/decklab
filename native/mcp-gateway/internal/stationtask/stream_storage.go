package stationtask

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

// StorageUnavailable is safe to show after checking the task and board scope.
// Its values come only from the inventory's validated disk identifiers.
type StorageUnavailable struct {
	*QueueFailure
	Code      string
	Available []string
}

func (e *StorageUnavailable) Unwrap() error { return e.QueueFailure }

// StreamStorage resolves a normalized read-only inventory. An unverified
// device with no geometry is not a usable disk. Never guess from list order.
func StreamStorage(raw json.RawMessage, requested string) (string, error) {
	var inv struct {
		Default  string `json:"default_storage"`
		ReadOnly bool   `json:"read_only"`
		Storages []struct {
			ID   string `json:"id"`
			Size int64  `json:"size"`
		} `json:"storages"`
	}
	if json.Unmarshal(raw, &inv) != nil || !inv.ReadOnly || len(inv.Storages) > 16 || !flashStreamStorage.MatchString(requested) {
		return "", flashPrepareInvalid
	}
	ids := make([]string, 0, len(inv.Storages))
	for _, disk := range inv.Storages {
		if disk.Size > 0 && disk.ID != "auto" && disk.ID != "active" && flashStreamStorage.MatchString(disk.ID) {
			ids = append(ids, disk.ID)
		}
	}
	selected := requested
	if selected == "auto" {
		selected = inv.Default
	}
	if slices.Contains(ids, selected) {
		return selected, nil
	}
	code, reason := "storage-not-found", "storage "+requested+" not found"
	if requested == "auto" {
		code, reason = "storage-default-unavailable", "no verified default storage"
	}
	list := strings.Join(ids, ", ")
	if list == "" {
		list = "none"
	}
	return "", &StorageUnavailable{&QueueFailure{409, reason + "; available: " + list}, code, ids}
}

// A recent inspection can veto a typo before admitting another task. It
// never authorizes a write: the worker still inspects the live loader.
func checkInspectedStorage(ctx context.Context, tx *sql.Tx, d flashStreamBinding, actor string) error {
	if d.Chip != "k3" || d.Storage == "auto" || !slices.Contains(d.Media, "system") {
		return nil
	}
	var id, doc string
	err := tx.QueryRowContext(ctx, `SELECT t.id,f.document FROM task_flash_targets x
		JOIN tasks t ON t.id=x.task_id JOIN flash_details f ON f.task_id=t.id
		WHERE x.target_id=? AND t.actor=? AND t.kind=? AND t.state='completed'
		AND json_extract(t.result,'$.target_generation')=? AND json_extract(t.result,'$._task_outcome')='observed'
		AND json_extract(f.document,'$.native_prepare')=?
		ORDER BY t.created DESC,t.rowid DESC LIMIT 1`, d.TargetID, actor, flashPrepareKind, d.Generation, flashPrepareMarker).Scan(&id, &doc)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var source flashPrepareDetails
	if json.Unmarshal([]byte(doc), &source) != nil || !source.valid(id) || !source.Issued || !source.Cleanup || source.Recovery ||
		source.Serial != d.Serial || source.TargetID != d.TargetID || source.attachment(nil, actor, "").Generation != d.Generation {
		return nil
	}
	if fingerprint, err := flashExecuteFingerprint(string(source.Device)); err != nil || fingerprint != d.Fingerprint {
		return nil
	}
	_, err = StreamStorage(source.Inventory, d.Storage)
	return err
}
