package stationapi

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"decklab/mcp-gateway/internal/stationflash"
)

var invalidPreparation = errors.New("Check the completed preparation task and use its result.stream_preparation.target_id and target_generation for this USB loader")

// Confirmation only accepts a task ID and a target. Reconstruct the full
// immutable request from its receipt, never from a second set of AI choices.
func (s *Session) streamFields(ctx context.Context, v flashScope, args, fields Object, name string) (string, error) {
	id := str(args, "task_id")
	switch name {
	case "confirm_stream_flash_layout":
		if !receiptID.MatchString(id) || !revisionHash.MatchString(str(args, "layout_sha256")) {
			return "", errors.New("Use the original task ID and the selected archive SHA-256")
		}
		fields["builtin_layout_from"], fields["builtin_layout_sha256"] = id, args["layout_sha256"]
	case "confirm_prepared_stream_flash":
		if !receiptID.MatchString(id) {
			return "", invalidPreparation
		}
		reply, e := s.flashTask(ctx, v, id, "")
		if e != nil {
			return "", e
		}
		t := obj(reply, "task")
		f, r := obj(t, "flash"), obj(t, "result")
		p := obj(r, "stream_preparation")
		if t["id"] != id || t["kind"] != "flash-preview" || t["state"] != "completed" || f["operation"] != "stream-prepare" || f["recovery_required"] == true ||
			f["prepared_loader_observed"] != true || r["write_result"] != "not-started" || p["target_id"] != v.ID || p["target_generation"] != v.Generation || v.Generation != f["prepared_target_generation"] ||
			v.Generation == f["target_generation"] || v.Serial != "" && p["serial"] != v.Serial {
			return "", invalidPreparation
		}
		if (f["bootrom_chip"] == "k1" || p["system_storage"] == "active") && !validK1Preparation(f, p) {
			return "", invalidPreparation
		}
		for dst, key := range map[string]string{"url": "source_url", "sha256": "source_sha256", "system_storage": "system_storage", "media": "media", "reset_after": "reset_after", "memory_budget": "memory_budget", "verify_archive": "verify_archive"} {
			if p[key] == nil {
				return "", invalidPreparation
			}
			fields[dst] = p[key]
		}
		fields["prepared_stream_from"] = id
	default:
		fields["url"], fields["system_storage"] = args["url"], str(args, "system_storage")
		fields["sha256"], fields["reset_after"] = str(args, "sha256"), args["reset_after"] != false
		if args["media"] != nil {
			fields["media"] = args["media"]
		}
		if args["verify_archive"] == true {
			fields["verify_archive"] = true
		}
		if name == "prepare_stream_flash" {
			fields["binding_revision"], fields["prepare_only"] = args["binding_revision"], true
			return "stream-prepare", nil
		}
	}
	return "stream", nil
}

func validK1Preparation(f, p Object) bool {
	media := list(p, "media")
	if f["bootrom_chip"] != "k1" || len(media) == 0 || len(media) > 2 {
		return false
	}
	original := list(obj(f, "stream_options"), "media")
	if slices.Contains(media, any("nor")) || slices.Contains(original, any("nor")) {
		if str(f, "request_serial") == "" || str(f, "request_serial") != p["serial"] ||
			!slices.EqualFunc(media, original, func(a, b any) bool { s, ok := a.(string); return ok && s == b }) {
			return false
		}
	}
	if media[0] == "nor" {
		return len(media) == 1 && f["prepared_k1_disk_loader"] == true && p["system_storage"] == "auto" &&
			f["prepared_system_storage"] == nil && f["storage_inventory"] == nil
	}
	inventory := obj(f, "storage_inventory")
	if media[0] != "system" || len(media) == 2 && media[1] != "nor" ||
		f["prepared_system_storage"] != nil && str(f, "prepared_system_storage") != p["system_storage"] ||
		inventory["inventory_scope"] != "physical" || inventory["read_only"] != true || inventory["default_storage"] != "" || len(list(inventory, "storages")) == 0 {
		return false
	}
	if p["system_storage"] == "active" {
		return len(media) == 1
	}
	raw, _ := json.Marshal(inventory)
	disk, err := stationflash.K1SystemDisk(raw, str(p, "system_storage"))
	return err == nil && disk == p["system_storage"] && disk == f["prepared_system_storage"] && f["prepared_k1_disk_loader"] == true
}

func streamMatches(task Object, op string, input Object) bool {
	d := obj(task, "flash")
	if op == "stream-prepare" {
		if task["kind"] != "flash-preview" {
			return false
		}
		d = obj(d, "stream_options")
	} else if task["kind"] != "flash" {
		return false
	}
	if original := str(input, "builtin_layout_from"); original != "" {
		return d["builtin_layout_from"] == original && d["source_sha256"] == input["builtin_layout_sha256"]
	}
	if d["source_url"] != input["url"] || str(d, "source_sha256") != str(input, "sha256") || d["reset_after"] != input["reset_after"] ||
		(d["verify_archive"] == true) != (input["verify_archive"] == true) || str(d, "prepared_stream_from") != str(input, "prepared_stream_from") || d["builtin_layout_from"] != nil {
		return false
	}
	storage := str(input, "system_storage")
	media := list(input, "media")
	if media == nil {
		media = []any{"system"}
	}
	if storage == "" || !slices.Contains(media, any("system")) {
		storage = "auto"
	}
	if d["system_storage"] != storage {
		return false
	}
	received := list(d, "media")
	if len(received) != len(media) {
		return false
	}
	for _, name := range []string{"system", "nor"} {
		if slices.Contains(received, any(name)) != slices.Contains(media, any(name)) {
			return false
		}
	}
	if requested, ok := number64(input, "memory_budget"); ok {
		actual, valid := number64(d, "memory_budget")
		return valid && actual == requested
	}
	return true
}
