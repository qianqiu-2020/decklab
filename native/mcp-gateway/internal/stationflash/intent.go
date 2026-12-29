package stationflash

import (
	"regexp"
	"slices"
	"strings"
)

var (
	imageID      = regexp.MustCompile(`^[0-9a-f]{24}$`)
	physicalDisk = regexp.MustCompile(`^(nvme|scsi|mmc|usb):[0-3]$`)
	diskChoice   = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,128}$`)
	norTable     = regexp.MustCompile(`^partition_[a-zA-Z0-9_-]{1,80}\.json$`)
)

func option(d Document, key string, fallback string) string {
	if _, ok := d[key]; !ok {
		return fallback
	}
	return str(d, key)
}
func invalidIntent(msg string) error { return &Failure{Status: 400, Message: msg} }

func IsPhysicalDisk(storage string) bool { return physicalDisk.MatchString(storage) }

// DefaultVerification applies to new full-image and card previews. Partition
// and recovery workflows retain their own verification requirements.
func DefaultVerification(mode, partitionPolicy string) string {
	if mode == "full" || CardMode(mode) {
		return "none"
	}
	return partitionPolicy
}

func ValidVerification(policy string) bool {
	return policy == "none" || policy == "if-supported" || policy == "required"
}

// Intent normalizes the shared, untrusted part of preview and selection.
// Execution never accepts replacement paths, layouts or a client-supplied plan.
func Intent(in Document) (Document, error) {
	id := str(in, "artifact_id")
	if !imageID.MatchString(id) {
		return nil, invalidIntent("invalid flash artifact")
	}
	mode := option(in, "mode", "full")
	verify := option(in, "verify", DefaultVerification(mode, "if-supported"))
	if CardMode(mode) {
		return cardIntent(in, id, mode, verify)
	}
	if _, ok := in["media_id"]; ok {
		return nil, invalidIntent("普通刷机不接受制卡介质。")
	}
	if mode != "full" && mode != "partitions" || !ValidVerification(verify) {
		return nil, invalidIntent("invalid flash mode or verification policy")
	}
	target := str(in, "target_storage")
	if raw, ok := in["target_storage"]; ok && (raw != target || target != "" && !IsPhysicalDisk(target) && (mode != "full" || !diskChoice.MatchString(target))) {
		return nil, invalidIntent("invalid full disk target storage")
	}
	raw, ok := in["selections"].([]any)
	if _, supplied := in["selections"]; supplied && !ok || len(raw) > 128 {
		return nil, invalidIntent("invalid flash selections")
	}
	selections := make([]any, 0, len(raw))
	seen := make(map[[2]string]bool, len(raw))
	for _, value := range raw {
		sel, _ := value.(Document)
		k := [2]string{str(sel, "storage"), str(sel, "partition")}
		for key := range sel {
			if key != "storage" && key != "partition" && key != "artifact_id" {
				return nil, invalidIntent("invalid flash partition selection")
			}
		}
		if k[0] == "" || k[1] == "" || len(k[0]) > 128 || len(k[1]) > 128 || strings.ContainsRune(k[0]+k[1], 0) {
			return nil, invalidIntent("invalid flash partition selection")
		}
		source := option(sel, "artifact_id", id)
		if !imageID.MatchString(source) {
			return nil, invalidIntent("invalid partition artifact")
		}
		if seen[k] {
			return nil, invalidIntent("duplicate flash partition selection")
		}
		seen[k] = true
		selections = append(selections, Document{"storage": k[0], "partition": k[1], "artifact_id": source})
	}
	if mode == "full" && len(selections) > 0 {
		return nil, invalidIntent("full image mode does not accept partition selections")
	}
	out := Document{"artifact_id": id, "mode": mode, "selections": selections, "verify": verify, "target_storage": target}
	if in["firmware_artifact_id"] != nil {
		f := str(in, "firmware_artifact_id")
		if mode != "full" || !imageID.MatchString(f) {
			return nil, invalidIntent("invalid companion firmware image")
		}
		if f == id {
			return nil, invalidIntent(duplicateCompanion)
		}
		out["firmware_artifact_id"] = f
	}
	if in["firmware_table"] != nil {
		t := str(in, "firmware_table")
		if mode != "full" || out["firmware_artifact_id"] != nil || !norTable.MatchString(t) || t == "partition_flash.json" {
			return nil, invalidIntent("请选择 OS 包内的一张 NOR 分区表")
		}
		out["firmware_table"] = t
	}
	for _, k := range []string{"reset_after", "skip_ec"} {
		if v, present := in[k]; present {
			if _, ok := v.(bool); !ok {
				return nil, invalidIntent("invalid " + k + " option")
			}
			if v == true {
				out[k] = true
			}
		}
	}
	if v, present := in["loader_source"]; present {
		if v != "builtin" && v != "image" {
			return nil, invalidIntent("invalid flash loader source")
		}
		out["loader_source"] = v
	}
	return out, nil
}

// SourceIDs is also the lock order when more than one upload is needed.
func SourceIDs(intent Document) []string {
	ids := []string{str(intent, "artifact_id")}
	if f := str(intent, "firmware_artifact_id"); f != "" {
		ids = append(ids, f)
	}
	sels, _ := intent["selections"].([]any)
	for _, v := range sels {
		m, _ := v.(Document)
		ids = append(ids, str(m, "artifact_id"))
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}
