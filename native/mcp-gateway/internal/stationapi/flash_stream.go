package stationapi

import (
	"context"
	"errors"
	"net/url"
	"slices"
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
		reply, e := s.read(ctx, "/api/task", url.Values{"id": {id}, "target_id": {v.ID}})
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
