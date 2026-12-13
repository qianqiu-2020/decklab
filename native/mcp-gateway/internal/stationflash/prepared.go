package stationflash

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
)

func identical(x, y any) bool {
	a, e := json.Marshal(x)
	b, f := json.Marshal(y)
	return e == nil && f == nil && bytes.Equal(a, b)
}

// ValidateLoader permits only the two installed files, in order. A profile
// returned by the executor cannot retarget a board or add preparation commands.
func ValidateLoader(ctx context.Context, base, workspace string, original, prepared, bundle Document) error {
	if !OwnedWorkspace(base, workspace) || !ValidProfile(original) || original["id"] != "auto-spacemit-gpt-v1" || len(sub(original, "bootrom_identity")) == 0 ||
		original["chip_family"] != bundle["chip_family"] || prepared["ram_loader_protocol"] != bundle["protocol"] {
		return staleLoader
	}
	if b, e := json.Marshal(prepared); e != nil || len(b) > 512<<10 {
		return staleLoader
	}
	if prev := original["ram_loader_protocol"]; prev != nil && prev != prepared["ram_loader_protocol"] {
		return staleLoader
	}
	a, b := maps.Clone(original), maps.Clone(prepared)
	steps, _ := b["prepare"].([]any)
	delete(b, "prepare")
	delete(b, "ram_loader_protocol")
	delete(a, "ram_loader_protocol")
	if a["identity"] == nil && b["identity"] == nil {
		delete(a, "identity")
		delete(b, "identity")
	}
	if bundle["protocol"] == K1NOR || bundle["protocol"] == K3RAM {
		nor := Document{"id": "active", "label": "NOR (package payload catalogue)", "layout_source": "spacemit-gpt", "size_getvar": "__decklab_gpt_capacity", "sector_size": 512, "partitions": []any{}, "package_tables": []string{"partition_nor.json"}, "sparse": false}
		if identical(b["storages"], []Document{nor}) {
			b["storages"] = a["storages"]
		}
	}
	if !identical(a, b) || len(steps) != 4 {
		return staleLoader
	}
	return verifyStages(ctx, workspace, steps, bundle)
}

func verifyStages(ctx context.Context, workspace string, steps []any, bundle Document) error {
	root, e := os.OpenRoot(workspace)
	if e != nil {
		return staleLoader
	}
	defer root.Close()
	for i, k := range []string{"fsbl", "uboot"} {
		if e := ctx.Err(); e != nil {
			return e
		}
		entry := sub(bundle, k)
		stage, _ := steps[2*i].(Document)
		next, _ := steps[2*i+1].(Document)
		if len(next) != 1 || next["kind"] != "continue" || len(stage) != 3 || stage["kind"] != "stage" || str(stage, "path") != str(entry, "path") || str(stage, "sha256") != str(entry, "sha256") {
			return staleLoader
		}
		path := str(stage, "path")
		resolved, e := filepath.EvalSymlinks(path)
		if e != nil || resolved != path {
			return staleLoader
		}
		rel, e := filepath.Rel(workspace, path)
		if e != nil || !filepath.IsLocal(rel) || i == 0 && (filepath.Base(path) != "FSBL.bin" || filepath.Base(filepath.Dir(path)) != "factory") || i == 1 && filepath.Base(path) != "u-boot.itb" {
			return staleLoader
		}
		data, e := regular(root, rel, loaderLimit)
		if e != nil || checksum(data) != stage["sha256"] {
			return staleLoader
		}
	}
	return ctx.Err()
}
