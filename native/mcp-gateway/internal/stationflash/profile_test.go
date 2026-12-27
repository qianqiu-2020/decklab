package stationflash

import (
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestFlashProfileOnlyKnownTemplates(t *testing.T) {
	gpt := Document{"id": "active", "layout_source": "spacemit-gpt", "size_getvar": "__decklab_gpt_capacity"}
	p := Document{"id": "auto-spacemit-gpt-v1", "chip_family": "k3", "ram_loader_protocol": "spacemit-ram-v1", "storages": []any{gpt}}
	live := Document{"id": "e", "size_getvar": "storage-size:e", "sector_size_getvar": "logical-sector-size:e", "layout_getvar": "partition-layout:e"}
	if !ValidProfile(p) || !ValidProfile(Document{"id": "auto-live-layout-v1", "storages": []any{live}}) {
		t.Fatal("template rejected")
	}
	for k, v := range (Document{"argv": "abc", "storages": []any{gpt, gpt}, "bootrom_identity": true, "chip_family": "k1", "new_capability": true, "identity": []any{Document{"path": "other"}}}) {
		bad := maps.Clone(p)
		bad[k] = v
		if ValidProfile(bad) {
			t.Errorf("accepted %s", k)
		}
	}
	for _, k := range []string{"id", "layout_source", "size_getvar", "sector_size_getvar", "select_oem", "verify_getvar", "layout_target", "full_disk_target"} {
		storage := maps.Clone(gpt)
		storage[k] = "bad"
		p["storages"] = []any{storage}
		if ValidProfile(p) {
			t.Errorf("accepted %s", k)
		}
	}
}
func TestExecutorUpdatesCapabilities(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("shell fixture")
	}
	path := filepath.Join(t.TempDir(), "executor")
	features := Features(path, "")
	if features(t.Context()) != nil {
		t.Fatal("missing executable")
	}
	for _, expected := range []string{"ram_boot", "eeprom_identity"} {
		path2 := path + ".ready"
		if e := os.WriteFile(path2, []byte("#!/bin/sh\ntest \"$1\" = --capabilities || exit 1\necho '{\""+expected+"\":true,\"unknown\":true}'\n"), 0700); e != nil {
			t.Fatal(e)
		}
		if e := os.Rename(path2, path); e != nil {
			t.Fatal(e)
		}
		got := features(t.Context())
		if !got[expected] || got["unknown"] || got["ram_boot"] == got["eeprom_identity"] {
			t.Fatal(got)
		}
	}
}
