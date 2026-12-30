package stationflash

import (
	"context"
	"encoding/json"
	"maps"
)

func norCatalogue() Document {
	return Document{"id": "active", "label": "NOR (package payload catalogue)", "layout_source": "spacemit-gpt", "size_getvar": "__decklab_gpt_capacity", "sector_size": 512, "partitions": []any{}, "package_tables": []string{"partition_nor.json"}, "sparse": false}
}

// NORSelectionProfile binds individual uploads to the same catalogue as a
// firmware archive. Only the NOR workspace has a checked snapshot to select from.
func NORSelectionProfile(original Document) Document {
	p := maps.Clone(original)
	p["storages"] = []any{norCatalogue()}
	return p
}

// CheckExecutionProfile permits the fixed system or NOR catalogue produced
// during image import. It must preserve the observed chip and identity.
// In particular an image can never supply arbitrary commands or host paths.
func CheckExecutionProfile(ctx context.Context, base, workspace string, original, prepared, bundle Document) error {
	if !OwnedWorkspace(base, workspace) || original["id"] != "auto-spacemit-gpt-v1" || !ValidProfile(original) {
		return staleLoader
	}
	raw, e := json.Marshal(prepared)
	if e != nil || len(raw) > 512<<10 {
		return staleLoader
	}
	family := str(original, "chip_family")
	if family != "k1" && family != "k3" {
		return staleLoader
	}
	a, b := maps.Clone(original), maps.Clone(prepared)
	proto := str(b, "ram_loader_protocol")
	if !empty(b["ram_loader_protocol"]) && proto != "stock" && proto != K3RAM {
		return staleLoader
	}
	if !empty(a["ram_loader_protocol"]) && a["ram_loader_protocol"] != proto {
		return staleLoader
	}
	rom := len(sub(a, "bootrom_identity")) > 0
	steps, _ := b["prepare"].([]any)
	if !rom {
		if len(steps) != 0 || b["prepare"] != nil || !(family == "k1" && proto == "" || family == "k3" && proto == K3RAM && a["ram_loader_protocol"] == proto) {
			return staleLoader
		}
	} else if len(steps) != 4 {
		return staleLoader
	}
	system := str(b, "system_storage")
	if !empty(b["system_storage"]) && system != "active" && system != "auto" && !physicalDisk.MatchString(system) {
		return staleLoader
	}
	delete(b, "prepare")
	delete(b, "system_storage")
	delete(b, "ram_loader_protocol")
	delete(a, "ram_loader_protocol")
	if a["identity"] == nil && b["identity"] == nil {
		delete(a, "identity")
		delete(b, "identity")
	}
	stores, _ := b["storages"].([]any)
	if len(stores) != 1 {
		return staleLoader
	}
	live, _ := a["storages"].([]any)
	src, _ := live[0].(Document)
	dst, _ := stores[0].(Document)
	if dst == nil {
		return staleLoader
	}
	row := maps.Clone(dst)
	if system != "" {
		k1 := family == "k1" && (system == "active" && (proto == "stock" || proto == "") ||
			!rom && proto == "" && IsK1Disk(system) && sub(a, "identity")["version-bootloader"] == K1DiskVersion && !empty(sub(a, "identity")["eeprom-serial"]))
		if !k1 && (family != "k3" || proto != K3RAM || system == "active") || !identical(row["package_tables"], []string{"partition_universal.json"}) || row["sparse"] != true {
			return staleLoader
		}
		if k1 && count64(row["sector_size"]) == 512 || family == "k3" && proto == K3RAM {
			if row["layout_target"] == "gpt" {
				delete(row, "layout_target")
				if k1 {
					row["sector_size"] = src["sector_size"]
				}
			}
		}
		row["sparse"] = src["sparse"]
		if _, ok := src["sparse"]; !ok {
			delete(row, "sparse")
		}
	}
	universal := identical(row["package_tables"], []string{"partition_universal.json"})
	if universal && src["package_tables"] == nil {
		delete(row, "package_tables")
	}
	mtd := Document{"id": "active", "label": "MTD (NOR firmware package)", "layout_source": "spacemit-nor", "size_getvar": "mtd-size", "sector_size": 512, "partitions": nil, "package_tables": []string{"partition_nor.json"}, "layout_target": "mtd", "sparse": false}
	if proto == K3RAM && identical(row, norCatalogue()) {
		row = src
	}
	if identical(row, mtd) {
		if b["nor_fill_tail"] == true {
			delete(b, "nor_fill_tail")
		}
		row = src
	}
	b["storages"] = []any{row}
	if !identical(a, b) {
		return staleLoader
	}
	if !rom {
		return ctx.Err()
	}
	if bundle == nil {
		// Package-supplied loaders must still be the two fixed members of
		// this preparation, with their recorded hashes checked on disk.
		bundle = Document{}
		for i, k := range []string{"fsbl", "uboot"} {
			bundle[k], _ = steps[i*2].(Document)
		}
	} else if bundle["chip_family"] != family || bundle["protocol"] != proto && !(bundle["protocol"] == "stock" && proto == "") {
		return staleLoader
	}
	return verifyStages(ctx, workspace, steps, bundle)
}
