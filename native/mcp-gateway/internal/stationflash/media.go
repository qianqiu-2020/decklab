package stationflash

import (
	"encoding/json"
	"reflect"
	"regexp"
	"strings"

	"decklab/mcp-gateway/internal/strictjson"
)

// Removable targets form their own inventory. Neither the board's default
// disk nor any automatically selected OS disk is a substitute for a card.
const (
	BootCard       = "boot-card"
	ProductionCard = "production-card"
)

var cardID = regexp.MustCompile(`^[0-9a-f]{64}$`)
var cardUSBHint = regexp.MustCompile(`^[a-f0-9]{4}:[a-f0-9]{4}(/[a-zA-Z0-9]{4})?$`)
var cardSlot = regexp.MustCompile(`^(mmc:0|usb:[0-6])$`)
var cardPartition = regexp.MustCompile(`^[A-Za-z0-9_-]{1,36}$`)

func CardMode(mode string) bool { return mode == BootCard || mode == ProductionCard }

func cardIntent(in Document, id, mode, verify string) (Document, error) {
	storage, media := str(in, "target_storage"), str(in, "media_id")
	if !cardSlot.MatchString(storage) || !cardID.MatchString(media) || !ValidVerification(verify) {
		return nil, invalidIntent("请核对制卡介质和写后校验选项。")
	}
	// The sealed preview contains an empty normalized selection array.
	if raw, provided := in["selections"]; provided {
		if rows, ok := raw.([]any); !ok || len(rows) != 0 {
			return nil, invalidIntent("制卡不能单选分区。")
		}
	}
	for _, key := range []string{"firmware_artifact_id", "firmware_table", "loader_source", "skip_ec", "reset_after"} {
		if _, present := in[key]; present {
			return nil, invalidIntent("制卡只能选择一份镜像，不能搭配刷机选项。")
		}
	}
	return Document{"mode": mode, "artifact_id": id, "target_storage": storage, "media_id": media, "verify": verify, "selections": []any{}}, nil
}

func validCard(d Document, chip string) bool {
	size := count64(d["size"])
	slot := str(d, "id")
	fields := 6
	if _, ok := d["usb_hint"]; ok {
		if d["kind"] != "usb" || !cardUSBHint.MatchString(str(d, "usb_hint")) {
			return false
		}
		fields++
	}
	return len(d) == fields && cardSlot.MatchString(slot) && cardID.MatchString(str(d, "media_id")) &&
		count64(d["sector_size"]) == 512 && d["capacity_verified"] == true && size >= 64<<20 && size < 0xffffffff*512 && size%512 == 0 &&
		(slot == "mmc:0" && d["kind"] == "sd" || chip == "k3" && strings.HasPrefix(slot, "usb:") && d["kind"] == "usb")
}

func validCards(cards Document, chip, serial, generation string) bool {
	rows, ok := cards["media"].([]any)
	if !ok || len(rows) > 8 || len(cards) != 6 || chip != "k1" && chip != "k3" || cards["read_only"] != true ||
		cards["full_backup"] != false || cards["removable"] != true || serial == "" || cards["board_serial"] != serial ||
		generation == "" || cards["target_generation"] != generation {
		return false
	}
	ids, slots := map[string]bool{}, map[string]bool{}
	for _, row := range rows {
		d, _ := row.(Document)
		if !validCard(d, chip) {
			return false
		}
		id, slot := str(d, "media_id"), str(d, "id")
		if ids[id] || slots[slot] {
			return false
		}
		ids[id], slots[slot] = true, true
	}
	return true
}

func CardInventory(raw Document, chip, serial, generation string) (Document, error) {
	inv := Document{"read_only": true, "full_backup": false, "removable": true, "media": raw["media"], "board_serial": raw["board_serial"], "target_generation": raw["target_generation"]}
	if raw["ok"] != true || !validCards(inv, chip, serial, generation) {
		return nil, badPlan("invalid removable media inventory")
	}
	return inv, nil
}

func ValidCardInventory(raw json.RawMessage, chip, serial, generation string) bool {
	v, e := strictjson.Decode(raw)
	inv, _ := v.(Document)
	return e == nil && validCards(inv, chip, serial, generation)
}

func CardSelected(inventory, intent Document, chip, serial, generation string) bool {
	if !validCards(inventory, chip, serial, generation) {
		return false
	}
	for _, entry := range inventory["media"].([]any) {
		disk := entry.(Document)
		if disk["id"] == intent["target_storage"] && disk["media_id"] == intent["media_id"] {
			return true
		}
	}
	return false
}

func checkCardScope(intent, plan Document) error {
	disk, mode := sub(plan, "media"), str(intent, "mode")
	writes, err := values(plan, "writes")
	storage := str(disk, "id")
	bad := badPlan("制卡预览与选择的介质、镜像或写入范围不一致，请重新查找介质。")
	// This is the exact version-1 layout emitted by the card component.
	// A board-flashing instruction must not hitch a ride on a card plan.
	for key := range plan {
		switch key {
		case "version", "board_serial", "target_id", "target_generation", "binding_digest", "mode", "media",
			"target_storage", "physical_storage", "image_type", "artifact", "ready", "write_layout", "verify", "total_bytes", "writes":
		default:
			return bad
		}
	}
	if !CardMode(mode) || mode != str(plan, "mode") || err != nil || len(writes) < 3 || len(writes) > 130 || plan["ready"] != true ||
		plan["write_layout"] != true || plan["image_type"] != "card" || !ValidVerification(str(intent, "verify")) || str(plan, "verify") != intent["verify"] ||
		!validCard(disk, "k3") || intent["media_id"] != disk["media_id"] || intent["target_storage"] != storage ||
		plan["target_storage"] != storage || plan["physical_storage"] != storage || plan["reset_after"] != nil || intent["reset_after"] != nil ||
		intent["firmware_artifact_id"] != nil || intent["firmware_table"] != nil || intent["loader_source"] != nil || intent["skip_ec"] != nil ||
		plan["ec"] != nil || plan["erase_ranges"] != nil || plan["steps"] != nil || plan["skip_ec"] != nil ||
		sub(plan, "artifact")["id"] != intent["artifact_id"] || !cardID.MatchString(str(sub(plan, "artifact"), "sha256")) ||
		!cardID.MatchString(str(plan, "binding_digest")) || count64(plan["version"]) != 1 {
		return bad
	}
	selections, e := values(intent, "selections")
	if e != nil || len(selections) != 0 {
		return bad
	}
	size, total := count64(disk["size"]), int64(0)
	end := int64(34 * 512)
	seen := map[string]bool{}
	for i, raw := range writes {
		d, _ := raw.(Document)
		at, n, limit := count64(d["offset"]), count64(d["write_size"]), count64(d["capacity"])
		name, kind := str(d, "partition"), str(d, "kind")
		for key := range d {
			switch key {
			case "storage", "partition", "target", "kind", "path", "sha256", "write_sha256", "size", "write_size", "offset", "capacity", "sector_size":
			default:
				return bad
			}
		}
		if !cardPartition.MatchString(name) || seen[name] || d["storage"] != storage || d["target"] != storage ||
			at < 0 || at%512 != 0 || at >= size || n <= 0 || n%512 != 0 || limit < n || limit > size-at || limit%512 != 0 ||
			count64(d["sector_size"]) != 512 || n != count64(d["size"]) || !cardID.MatchString(str(d, "sha256")) ||
			d["sha256"] != d["write_sha256"] || d["path"] != nil && d["path"] != "" {
			return bad
		}
		seen[name] = true
		switch i {
		case len(writes) - 2:
			if kind != "layout" || name != "backup-gpt" || at != size-33*512 || n != 33*512 || limit != n {
				return bad
			}
		case len(writes) - 1:
			if kind != "layout" || name != "primary-gpt" || at != 0 || n != 34*512 || limit != n {
				return bad
			}
		default:
			if kind == "card-image" {
				if i != 0 || len(writes) != 3 || name != "boot-image" || mode != BootCard || at != end || n != limit ||
					n+67*512 < 64<<20 || n+67*512 > size {
					return bad
				}
				break
			}
			if name == "boot-image" || at < end || at+limit > size-33*512 || (mode == ProductionCard && name == "bootfs") != (kind == "fat32") ||
				kind != "fat32" && kind != "boot-region" && kind != "partition" {
				return bad
			}
			end = at + limit
		}
		total += n
	}
	if count64(plan["total_bytes"]) != total {
		return bad
	}
	if seen["boot-image"] {
		return nil
	}
	if !seen["bootfs"] || !seen["fsbl"] || !seen["opensbi"] || !seen["uboot"] || !seen["env"] || seen["rootfs"] != (mode == BootCard) {
		return bad
	}
	return nil
}

func CardBinding(binding, plan Document) bool {
	chip := str(sub(binding, "profile"), "chip_family")
	return (chip == "k1" || chip == "k3") && validCard(sub(plan, "media"), chip) &&
		str(binding, "board_serial") != "" && binding["board_serial"] == plan["board_serial"] &&
		str(binding, "target_id") != "" && binding["target_id"] == plan["target_id"] &&
		str(binding, "target_generation") != "" && binding["target_generation"] == plan["target_generation"]
}

// CardRequestMatches checks an acknowledgement before it is associated
// with a submission. Only CardReceipt can establish completed writes.
func CardRequestMatches(plan Document, id, serial, target, generation string) bool {
	disk := sub(plan, "media")
	return id != "" && serial != "" && target != "" && generation != "" &&
		plan["id"] == id && plan["board_serial"] == serial && plan["target_id"] == target && plan["target_generation"] == generation &&
		CardMode(str(plan, "mode")) && ValidVerification(str(plan, "verify")) && validCard(disk, "k3") &&
		plan["image_type"] == "card" && plan["ready"] == true && plan["write_layout"] == true &&
		disk["id"] == plan["target_storage"] && disk["id"] == plan["physical_storage"] && disk["media_id"] == plan["media_id"]
}

// CardTransferMatches requires every planned byte even without readback.
// Both card loaders support readback, so neither enabled policy can silently
// downgrade a failed or missing verification to a successful write.
func CardTransferMatches(policy string, size, sent, checked any, status string) bool {
	total, written, verified := count64(size), count64(sent), count64(checked)
	if total <= 0 || written != total || !ValidVerification(policy) {
		return false
	}
	if policy == "none" {
		return status == "not-requested" && verified == 0
	}
	return status == "verified" && verified == total
}

func cardTransfer(plan, result Document) bool {
	return CardMode(str(plan, "mode")) && result["ok"] == true && result["write_result"] == "completed" &&
		result["boot_result"] == "not-requested" && CardTransferMatches(str(plan, "verify"), plan["total_bytes"],
		result["written_bytes"], result["verified_bytes"], str(result, "verify_result"))
}

// CardCompletionMatches validates the public media summary when an
// acknowledgement was lost and the original write has already finished.
func CardCompletionMatches(plan, result Document) bool {
	c := sub(result, "media_result")
	n := count64(plan["total_bytes"])
	digest := str(sub(plan, "artifact"), "sha256")
	// Verified receipts from earlier versions only carried verified_bytes.
	_, hasWritten := c["written_bytes"]
	return cardTransfer(plan, result) && result["plan_id"] == str(plan, "id") &&
		(count64(c["written_bytes"]) == n || !hasWritten && result["verify_result"] == "verified") &&
		count64(c["verified_bytes"]) == count64(result["verified_bytes"]) &&
		c["mode"] == str(plan, "mode") && c["board_serial"] == str(plan, "board_serial") && c["target_generation"] == str(plan, "target_generation") &&
		cardID.MatchString(digest) && c["artifact_sha256"] == digest && reflect.DeepEqual(c["media"], plan["media"])
}

func CardReceipt(plan, result Document) (Document, error) {
	disk := sub(plan, "media")
	if !cardTransfer(plan, result) || !validCard(disk, "k3") || str(plan, "board_serial") == "" || str(plan, "target_generation") == "" ||
		result["board_serial"] != plan["board_serial"] || result["target_generation"] != plan["target_generation"] ||
		!cardID.MatchString(str(sub(plan, "artifact"), "sha256")) || result["artifact_sha256"] != sub(plan, "artifact")["sha256"] ||
		result["media_id"] != disk["media_id"] || result["target_storage"] != disk["id"] ||
		result["mode"] != plan["mode"] || result["ec_result"] != nil {
		return nil, badPlan("制卡结果与预览的介质、写入量或校验选项不符，请核对原任务。")
	}
	return Document{"mode": plan["mode"], "media": Public(disk), "board_serial": plan["board_serial"], "target_generation": plan["target_generation"], "written_bytes": result["written_bytes"], "verified_bytes": result["verified_bytes"], "artifact_sha256": sub(plan, "artifact")["sha256"]}, nil
}
