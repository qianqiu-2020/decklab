package stationflash

import (
	"encoding/json"
	"maps"
	"slices"
)

// CombinedPackage identifies the pair of media selected by a system
// archive. Auxiliary partition files alone do not select firmware.
func CombinedPackage(prep Document) bool {
	gpt, nor := false, false
	tables, _ := prep["catalogue"].([]any)
	for _, entry := range tables {
		t, _ := entry.(Document)
		if t["selected"] != true || t["referenced"] != true {
			continue
		}
		if t["format"] == "gpt" && t["name"] == "partition_universal.json" {
			gpt = true
		}
		if t["format"] == "mtd" && str(t, "name") != "" && t["name"] != "partition_flash.json" {
			nor = true
		}
	}
	return gpt && nor
}

// SetCatalogue makes NOR writes opt-in when a system image includes a
// firmware table. EC follows the selected NOR table only.
func SetCatalogue(q, prep, intent Document, scope string) {
	tables, _ := prep["catalogue"].([]any)
	gpt, nor, selected := false, false, false
	for _, v := range tables {
		row, _ := v.(Document)
		if row["format"] == "gpt" && row["name"] == "partition_universal.json" && row["selected"] == true {
			gpt = true
		}
		if row["format"] != "mtd" {
			continue
		}
		if row["selected"] == true || scope != "" && row["name"] == scope {
			selected = true
		}
		parts, _ := row["partitions"].([]any)
		for _, p := range parts {
			part, _ := p.(Document)
			if part["payload"] == "factory/bootinfo_spinor.bin" {
				nor = true
			}
		}
	}
	if scope == "" && gpt && nor && q["mode"] == "full" && sub(q, "profile")["id"] == "auto-spacemit-gpt-v1" {
		scope = "system"
	}
	if scope != "" {
		q["package_scope"] = scope
	}
	// A system archive's EC belongs to its explicit full NOR component.
	// Reading its catalogue or selecting an individual partition is not enough.
	if prep["ec_checked"] == true && (scope == "" || q["mode"] != "full") {
		return
	}
	if selected && scope != "system" && intent["skip_ec"] != true && prep["ec"] != nil {
		q["ec"] = prep["ec"]
	}
}

func bundleFailure(message string) error { return &Failure{Status: 409, Message: message} }

const duplicateCompanion = "系统镜像和配套固件是同一份文件。请取消配套固件，或选择当前 OS 包内的 NOR 分区表。"

// CheckCompanion rejects a second OS as firmware before disk inspection. Two
// uploads may have different artifact IDs for the same immutable content.
// Auxiliary partition_flash.json is also shipped in standalone NOR archives.
func CheckCompanion(systemDigest, firmwareDigest string, prep Document) error {
	if firmwareDigest != "" && systemDigest == firmwareDigest {
		return bundleFailure(duplicateCompanion)
	}
	if hasEntry(prep, "catalogue", func(t Document) bool {
		return t["selected"] == true && t["format"] == "gpt" && t["name"] != "partition_flash.json"
	}) {
		return bundleFailure("配套固件选中了系统盘分区表。请选择独立 NOR 固件包，或使用当前 OS 包内的 NOR 分区表。")
	}
	return nil
}

func CheckFirmwareProfile(profile Document) error {
	if !hasEntry(profile, "storages", func(d Document) bool { return d["layout_source"] == "spacemit-nor" }) {
		return bundleFailure("配套 Firmware 镜像未提供 NOR 固件写入范围")
	}
	return nil
}

func stageIDs(result Document) []string {
	stages, _ := sub(result, "execution_profile")["prepare"].([]any)
	var ids []string
	for _, raw := range stages {
		step, _ := raw.(Document)
		if step["kind"] == "stage" {
			ids = append(ids, str(step, "sha256"))
		}
	}
	return ids
}
func hasEntry(m Document, list string, fn func(Document) bool) bool {
	entries, _ := m[list].([]any)
	for _, v := range entries {
		if d, ok := v.(Document); ok && fn(d) {
			return true
		}
	}
	return false
}
func checkBundle(base, firmware, system Document) error {
	fp := sub(firmware, "execution_profile")
	if fp == nil {
		fp = base
	}
	sp := sub(system, "execution_profile")
	if sp == nil {
		sp = base
	}
	if err := CheckFirmwareProfile(fp); err != nil {
		return err
	}
	p := sub(system, "plan")
	if !hasEntry(p, "catalogue", func(d Document) bool { return d["format"] == "gpt" && d["selected"] == true }) {
		return bundleFailure("OS 镜像必须包含刷机配置选中的 GPT 分区表")
	}
	if system["requires_prepare"] != true {
		live := sub(system, "inspection")
		stores, _ := live["storages"].([]any)
		active := sp["chip_family"] == "k1" && sp["system_storage"] == "active" && len(stores) == 1 && hasEntry(live, "storages", func(d Document) bool {
			return str(d, "layout_source_digest") != "" || p["write_layout"] == true && d["capacity_source"] == "fastboot-blk-size"
		})
		if !active && !hasEntry(live, "storages", func(d Document) bool { return !empty(d["physical_device"]) }) {
			return bundleFailure("OS 镜像未提供已核对的系统盘写入范围")
		}
	}
	if !slices.Equal(stageIDs(firmware), stageIDs(system)) {
		return bundleFailure("组合刷写需要两个镜像共用同一对临时加载器，请选择内置加载器")
	}
	return nil
}

// Bundle combines exactly two already checked component plans. The private
// steps stay in the journal. Its public write ranges name the component.
func Bundle(base, artifact, firmware, system Document) (Document, error) {
	if e := checkBundle(base, firmware, system); e != nil {
		return nil, e
	}
	fp, sp := sub(firmware, "plan"), sub(system, "plan")
	ready := fp["ready"] != false && sp["ready"] != false
	left, _ := json.Marshal(fp["layout_digest"])
	right, _ := json.Marshal(sp["layout_digest"])
	plan := Document{"version": 1, "image_type": "bundle", "artifact": artifact, "mode": "full", "verify": option(fp, "verify", "if-supported"), "ready": ready,
		"write_layout":          fp["write_layout"] == true || sp["write_layout"] == true,
		"confirm_after_prepare": fp["confirm_after_prepare"] == true || sp["confirm_after_prepare"] == true,
		"layout_digest":         checksum([]byte("[" + string(left) + ", " + string(right) + "]")), "base_profile": base,
		"writes": []any{}, "erase_ranges": []any{}, "storage_layouts": []any{}, "components": []any{}, "steps": []any{}, "warnings": []any{}, "ram_loaders": []any{}}
	for _, key := range []string{"ec", "ram_loaders"} {
		if fp[key] != nil {
			plan[key] = fp[key]
		}
	}
	for _, key := range []string{"target_storage", "physical_storage"} {
		if sp[key] != nil {
			plan[key] = sp[key]
		}
	}
	metadata := []any{}
	roots, pending := []string{}, []string{}
	push := func(k string, v any) { plan[k] = append(plan[k].([]any), v) }
	for index, d := range []Document{firmware, system} {
		label := []string{"Firmware", "OS"}[index]
		p := sub(d, "plan")
		source := sub(p, "artifact")
		push("steps", Document{"label": label, "result": d})
		push("components", Document{"label": label, "ready": p["ready"] != false, "id": source["id"], "name": source["name"], "size": source["size"], "sha256": source["sha256"]})
		for _, key := range []string{"writes", "erase_ranges", "storages"} {
			doc, dest, storage := p, key, "storage"
			if key == "storages" {
				doc, dest, storage = sub(d, "inspection"), "storage_layouts", "id"
			}
			list, e := values(doc, key)
			if e != nil {
				return nil, e
			}
			for _, value := range list {
				orig, _ := value.(Document)
				if orig == nil {
					return nil, badPlan("invalid bundle entry")
				}
				row := maps.Clone(orig)
				if index == 0 {
					row[storage] = "NOR"
				}
				row["component"] = label
				if key == "writes" {
					row["image_name"] = str(source, "name")
				}
				push(dest, row)
			}
		}
		warnings, _ := p["warnings"].([]any)
		for _, entry := range warnings {
			if warning, ok := entry.(string); ok {
				push("warnings", label+": "+warning)
			}
		}
		checks, _ := p["pending_checks"].([]any)
		for _, v := range checks {
			if check, ok := v.(string); ok {
				pending = append(pending, check)
			}
		}
		rows, _ := d["payload_metadata"].([]any)
		metadata = append(metadata, rows...)
		roots = append(roots, str(d, "workspace"))
		switch other := d["source_workspaces"].(type) {
		case []string:
			roots = append(roots, other...)
		case []any:
			for _, entry := range other {
				if v, ok := entry.(string); ok {
					roots = append(roots, v)
				}
			}
		}
	}
	slices.Sort(roots)
	slices.Sort(pending)
	plan["pending_checks"] = slices.Compact(pending)
	return Document{"plan": plan, "workspace": firmware["workspace"], "source_workspaces": slices.Compact(roots),
		"execution_profile": firmware["execution_profile"], "payload_candidates": []any{}, "payload_metadata": metadata,
		"inspection": system["inspection"], "requires_prepare": !ready && (firmware["requires_prepare"] == true || system["requires_prepare"] == true)}, nil
}
