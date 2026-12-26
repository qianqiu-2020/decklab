package stationtask

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"reflect"

	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/strictjson"
)

func initialCardIntent(raw, target json.RawMessage, chip, serial, generation string) (json.RawMessage, error) {
	v, err := strictjson.Decode(raw)
	intent, ok := v.(map[string]any)
	if err != nil || !ok {
		return nil, flashPreviewInvalid
	}
	clean, err := stationflash.Intent(intent)
	mode, _ := clean["mode"].(string)
	if err != nil || !stationflash.CardMode(mode) {
		return nil, flashPreviewInvalid
	}
	v, err = strictjson.Decode(target)
	fields, _ := v.(map[string]any)
	media, _ := fields["removable_media"].(map[string]any)
	if err != nil || !stationflash.CardSelected(media, clean, chip, serial, generation) {
		return nil, flashPreviewStale
	}
	return json.Marshal(clean)
}

// Both the preview transaction and the execute transaction compare the
// target's most recent card inventory. Never consult the ordinary system
// disk list or infer a removable device from the name mmc:0.
func (p flashExecutePlan) validMode(ctx context.Context, tx *sql.Tx, raw []byte) bool {
	if !stationflash.CardMode(p.Intent.Mode) {
		return (p.Intent.Mode == "full" || p.Intent.Mode == "partitions") && p.Intent.MediaID == "" && len(p.ExecutorPlan.Media) == 0 && p.ExecutorPlan.ImageType != "card"
	}
	if p.SelectionTask != "" || p.Workspace == "" || p.RequiresPrepare == nil || *p.RequiresPrepare || p.ExecutorPlan.Review || p.ExecutorPlan.Ready == nil || !*p.ExecutorPlan.Ready || len(p.SourceWorkspaces) > 0 {
		return false
	}
	var inventory []byte
	var chip string
	if err := tx.QueryRowContext(ctx, `SELECT json_extract(document,'$.removable_media'), json_extract(document,'$.profile.chip_family')
  FROM flash_targets WHERE id=? AND generation=?`, p.TargetID, p.Generation).Scan(&inventory, &chip); err != nil {
		return false
	}
	parsed, err := strictjson.Decode(raw)
	record, ok := parsed.(map[string]any)
	if err != nil || !ok {
		return false
	}
	intent, _ := record["intent"].(map[string]any)
	plan, _ := record["executor_plan"].(map[string]any)
	doc, e := strictjson.Decode(inventory)
	inv, _ := doc.(map[string]any)
	if e != nil || !stationflash.CardSelected(inv, intent, chip, p.Serial, p.Generation) || stationflash.CheckScope(intent, plan) != nil ||
		plan["board_serial"] != p.Serial || plan["target_id"] != p.TargetID || plan["target_generation"] != p.Generation ||
		record["execution_profile"] != nil || record["execution_device"] != nil {
		return false
	}
	media, _ := json.Marshal(plan["media"])
	for _, item := range inv["media"].([]any) {
		row, _ := json.Marshal(item)
		if bytes.Equal(media, row) {
			return true
		}
	}
	return false
}

func (p flashExecutePlan) cardReceipt() json.RawMessage {
	verified := p.ExecutorPlan.TotalBytes
	if p.Intent.Verify == "none" {
		verified = 0
	}
	expected, _ := json.Marshal(map[string]any{
		"mode": p.Intent.Mode, "media": p.ExecutorPlan.Media, "board_serial": p.Serial,
		"target_generation": p.Generation, "written_bytes": p.ExecutorPlan.TotalBytes, "verified_bytes": verified, "artifact_sha256": p.ExecutorPlan.Artifact.SHA256,
	})
	return expected
}

func matchesCardResult(expected json.RawMessage, policy string, result map[string]json.RawMessage) bool {
	if len(expected) == 0 {
		return len(result["media_result"]) == 0
	}
	raw, err := strictjson.Decode(expected)
	want, ok := raw.(map[string]any)
	got, parseErr := strictjson.Decode(result["media_result"])
	written, writeErr := strictjson.Decode(result["written_bytes"])
	verified, verifyErr := strictjson.Decode(result["verified_bytes"])
	return err == nil && ok && parseErr == nil && writeErr == nil && verifyErr == nil &&
		reflect.DeepEqual(want, got) && reflect.DeepEqual(want["verified_bytes"], verified) &&
		stationflash.CardTransferMatches(policy, want["written_bytes"], written, verified, flashExecuteDetailsString(result, "verify_result")) &&
		flashExecuteDetailsString(result, "boot_result") == "not-requested" &&
		len(result["ec_result"]) == 0 && len(result["component_results"]) == 0 && len(result["system_os"]) == 0
}
