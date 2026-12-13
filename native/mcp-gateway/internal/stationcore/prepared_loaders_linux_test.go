//go:build decklab_registry_slice

package stationcore

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"decklab/mcp-gateway/internal/stationflash"
)

// This test intentionally has no Station, discovery or check-plan operation.
// Only the filesystem-only image importer receives the synthetic binding.
func TestOfflinePreparedLoaders(t *testing.T) {
	program, manifest := os.Getenv("DECKLAB_TEST_FLASH_EXECUTOR"), os.Getenv("DECKLAB_TEST_RAM_MANIFEST")
	if program == "" || manifest == "" {
		t.Skip("no offline loader fixture selected")
	}
	base := t.TempDir()
	execute := stationflash.Executor(program, base)
	if execute == nil {
		t.Fatal("invalid flash executor")
	}
	source := os.Getenv("DECKLAB_TEST_NOR_PACKAGE")
	nor := source != ""
	running := os.Getenv("DECKLAB_TEST_LOADER_RUNNING") == "1"
	if !nor {
		if running {
			t.Fatal("running loader requires a NOR package")
		}
		source = filepath.Join(base, "opensbi.itb")
		if e := os.WriteFile(source, []byte("offline partition"), 0600); e != nil {
			t.Fatal(e)
		}
	}
	info, e := os.Lstat(source)
	if e != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		t.Fatal("expected a regular image")
	}
	f, e := os.Open(source)
	if e != nil {
		t.Fatal(e)
	}
	h := sha256.New()
	n, e := io.Copy(h, f)
	f.Close()
	if e != nil || n != info.Size() {
		t.Fatal("invalid image")
	}
	digest := hex.EncodeToString(h.Sum(nil))
	workspace := filepath.Join(base, "cache", "plan-12345678")
	if e = os.MkdirAll(workspace, 0700); e != nil {
		t.Fatal(e)
	}
	target := bootUSB("k3")
	profile := child(target, "profile")
	store := profile["storages"].([]any)[0].(object)
	delete(store, "label")
	store["sparse"] = false
	profile["bootrom_identity"] = object{"version-IC": "SPA3609", "version-brom": "1.0"}
	var bundle object
	expected := 2
	if running {
		delete(profile, "bootrom_identity")
		profile["ram_loader_protocol"] = stationflash.K3RAM
		profile["identity"] = object{"version-IC": "spacemit,k3-pico"}
		expected = 0
	} else {
		materials, e := stationflash.LoadMaterials(manifest)
		if e != nil {
			t.Fatal(e)
		}
		bundle, e = materials.Stage(t.Context(), base, workspace, "k3", "flash", false, nil)
		if e != nil {
			t.Fatal(e)
		}
	}
	q := flashBinding(randomID(), randomID(), "", child(target, "device"), profile)
	q["mode"], q["verify"], q["workspace"], q["selections"] = "partitions", "required", workspace, []any{}
	q["artifact"] = object{"id": "offline-image", "name": filepath.Base(source), "path": source, "size": n, "sha256": digest}
	if !running {
		q["boot_materials"] = bundle
	}
	result, e := execute(t.Context(), "image-plan", q, nil)
	if e != nil {
		t.Fatal(e)
	}
	plan, prepared := child(result, "plan"), child(result, "execution_profile")
	if e = stationflash.CheckExecutionProfile(t.Context(), base, workspace, profile, prepared, bundle); e != nil {
		t.Fatal(e)
	}
	if e = stationflash.CheckScope(q, plan); e != nil {
		t.Fatal(e)
	}
	writes, ok := plan["writes"].([]any)
	loaders, _ := plan["ram_loaders"].([]any)
	steps, _ := prepared["prepare"].([]any)
	if !ok || len(writes) != 0 || plan["write_layout"] != false || len(loaders) != expected ||
		len(steps) != 2*expected || prepared["ram_loader_protocol"] != stationflash.K3RAM {
		t.Fatal("unexpected offline image plan")
	}
	candidates, _ := result["payload_candidates"].([]any)
	partitions := []string{}
	for _, c := range candidates {
		item, _ := c.(object)
		partitions = append(partitions, text(item, "partition"))
	}
	if nor {
		stores, _ := prepared["storages"].([]any)
		store, _ := stores[0].(object)
		tables, _ := store["package_tables"].([]any)
		if len(partitions) != 6 || !slices.Equal(tables, []any{"partition_nor.json"}) || text(store, "layout_target") != "" {
			t.Fatal("unexpected NOR catalogue")
		}
	}
	report := object{"ok": true, "external_operations": []string{"image-plan"}, "usb_phase": "not-run", "storage_writes": writes, "ram_loaders": stationflash.Public(loaders), "payload_sha256": digest, "package_partitions": partitions}
	raw, e := json.Marshal(report)
	if e != nil {
		t.Fatal(e)
	}
	t.Logf("offline-loader-report %s", raw)
}
