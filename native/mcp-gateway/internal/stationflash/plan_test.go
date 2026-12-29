package stationflash

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExcludedEC(t *testing.T) {
	intent := Document{"mode": "full", "skip_ec": true}
	for _, bad := range []Document{
		{"skip_ec": false},
		{"ec": Document{"state": "selected"}},
		{"ec": Document{"state": "unchecked"}},
		{"writes": []any{Document{"partition": "ec"}}},
		{"writes": []any{Document{"component": "EC"}}},
		{"erase_ranges": []any{Document{"storage": "EC"}}},
		{"erase_ranges": []any{Document{"target": "ec"}}},
	} {
		if CheckScope(intent, bad) == nil {
			t.Errorf("accepted excluded EC in %v", bad)
		}
	}
	for _, valid := range []Document{
		{"writes": []any{Document{"partition": "uboot"}}},
		{"skip_ec": true, "ec": Document{"state": "not-applicable"}},
	} {
		if err := CheckScope(intent, valid); err != nil {
			t.Error(err)
		}
	}
	if CheckScope(Document{"mode": "full"}, Document{"skip_ec": true}) == nil {
		t.Error("changed EC policy")
	}
}

func TestECReceiptMatchesReviewedWork(t *testing.T) {
	for _, tc := range []struct{ state, result string }{
		{"", ""}, {"selected", "completed"}, {"not-applicable", "not-applicable"}, {"pending", "invalid"},
	} {
		p := Document{}
		if tc.state != "" {
			p["ec"] = Document{"state": tc.state}
		}
		if ConfirmsEC(p, Document{}) != (tc.result == "") {
			t.Errorf("unexpected absent EC receipt for %q", tc.state)
		}
		for _, v := range []any{"completed", "not-applicable", "", "unknown", nil, false, Document{}} {
			if ConfirmsEC(p, Document{"ec_result": v}) != (tc.result != "" && v == tc.result) {
				t.Errorf("unexpected EC receipt %v for %q", v, tc.state)
			}
		}
	}
}

func TestCompatibleBindingDigest(t *testing.T) {
	b := Document{"version": 1, "board_serial": "BOARD-1", "profile": Document{"id": "auto-live-layout-v1", "note": "镜像"}, "device": Document{"usb_address": 1}, "endpoint": "auto-one", "target_id": "one", "target_generation": "two", "max_expanded_bytes": int64(32 << 30), "max_cache_bytes": int64(64 << 30)}
	const want = "6fca28db44c2729e6f4fc5cb3245e326b92fc0d9b4f3d44ba6a6b3756d049379"
	if got := BindingDigest(b, []string{"/example/flash"}); got != want {
		t.Fatal(got)
	}
	b["target_generation"] = "three"
	if BindingDigest(b, []string{"/example/flash"}) == want {
		t.Fatal("digest lost generation")
	}
}
func TestFullImageReadbackIsOptIn(t *testing.T) {
	for _, tc := range []struct{ mode, explicit, want string }{
		{"", "", "none"}, {"full", "", "none"}, {"full", "required", "required"}, {"full", "if-supported", "if-supported"}, {"partitions", "", "if-supported"}, {"partitions", "required", "required"},
	} {
		in := Document{"artifact_id": strings.Repeat("2", 24)}
		if tc.mode != "" {
			in["mode"] = tc.mode
		}
		if tc.explicit != "" {
			in["verify"] = tc.explicit
		}
		got, err := Intent(in)
		if err != nil || got["verify"] != tc.want {
			t.Fatal(tc, got, err)
		}
	}
}

func TestIntentLimits(t *testing.T) {
	id, other := strings.Repeat("1", 24), strings.Repeat("2", 24)
	base := Document{"artifact_id": id}
	sel := Document{"storage": "active", "partition": "os", "artifact_id": other}
	for i, patch := range []Document{
		{"loader_source": nil}, {"reset_after": 1}, {"mode": "invalid"}, {"verify": "optional"}, {"selections": nil},
		{"selections": []any{sel}}, {"mode": "partitions", "selections": []any{sel, sel}}, {"mode": "partitions", "selections": []any{nil}},
		{"target_storage": "scsi:4"}, {"firmware_table": "partition_flash.json"}, {"firmware_artifact_id": id},
		{"firmware_table": "partition_nor.json", "firmware_artifact_id": other}, {"firmware_table": "../partition_nor.json"},
		{"mode": "partitions", "target_storage": "active"}, {"mode": "partitions", "firmware_artifact_id": other},
	} {
		input := maps.Clone(base)
		maps.Copy(input, patch)
		if _, e := Intent(input); e == nil {
			t.Errorf("invalid request %d", i)
		}
	}
	in, e := Intent(Document{"mode": "partitions", "artifact_id": id, "selections": []any{sel, Document{"storage": "active", "partition": "env"}}})
	if e != nil || strings.Join(SourceIDs(in), "") != id+other {
		t.Fatal("source set", e)
	}
}
func TestBundleScopeAndPresentation(t *testing.T) {
	sys := "/example/path"
	image := Document{"name": "os", "path": sys}
	fw := Document{"plan": Document{"ready": true, "artifact": image, "layout_digest": "a", "writes": []any{Document{"path": sys, "storage": "active"}}},
		"workspace": sys, "execution_profile": Document{"storages": []any{Document{"layout_source": "spacemit-nor"}}}}
	system := Document{"plan": Document{"ready": true, "artifact": image, "layout_digest": "b", "writes": []any{Document{"storage": "mmc:0"}}, "catalogue": []any{Document{"format": "gpt", "selected": true}}},
		"workspace": sys, "inspection": Document{"storages": []any{Document{"physical_device": "mmc:0"}}}}
	bundle, e := Bundle(Document{}, image, fw, system)
	if e != nil {
		t.Fatal(e)
	}
	binding := Document{"board_serial": "BOARD-1", "target_id": "port-a", "target_generation": "first"}
	record, e := PlanRecord("web", binding, strings.Repeat("0", 64), Document{"mode": "full"}, bundle, nil)
	if e != nil {
		t.Fatal(e)
	}
	out := Preview(record, "id", "digest")
	raw, _ := json.Marshal(out)
	if strings.Contains(string(raw), sys) || out["steps"] != nil {
		t.Fatal("host path visible")
	}
	writes := out["writes"].([]any)
	if len(writes) != 2 || writes[0].(Document)["storage"] != "NOR" || writes[1].(Document)["component"] != "OS" {
		t.Fatal("combined range labels")
	}
	for key, expected := range binding {
		if out[key] != expected {
			t.Errorf("bundle preview lost %s", key)
		}
		for _, component := range []Document{fw, system} {
			step := sub(component, "plan")
			step[key] = "different"
			bad, err := Bundle(Document{}, image, fw, system)
			if err == nil {
				_, err = PlanRecord("web", binding, "digest", Document{"mode": "full"}, bad, nil)
			}
			if err == nil {
				t.Errorf("accepted mismatched %s in bundle", key)
			}
			delete(step, key)
		}
	}
	delete(system, "inspection")
	if _, e = Bundle(Document{}, image, fw, system); e == nil {
		t.Fatal("system layout not verified")
	}
}
func TestImageCatalogueAndMemberChecks(t *testing.T) {
	base := physicalTempDir(t)
	dir := filepath.Join(base, "images", strings.Repeat("c", 64))
	if e := os.MkdirAll(dir, 0700); e != nil {
		t.Fatal(e)
	}
	q := Document{"mode": "full", "profile": Document{"id": "auto-spacemit-gpt-v1"}}
	prep := Document{"ec": Document{"name": "ec.bin"}, "catalogue": []any{
		Document{"format": "gpt", "name": "partition_universal.json", "selected": true},
		Document{"format": "mtd", "name": "partition_nor.json", "selected": true, "partitions": []any{Document{"payload": "factory/bootinfo_spinor.bin"}}},
	}}
	SetCatalogue(q, prep, Document{}, "")
	if q["ec"] != nil || q["package_scope"] != "system" {
		t.Fatal("implicit firmware")
	}
	SetCatalogue(q, prep, Document{}, "partition_nor.json")
	if q["ec"] == nil || q["package_scope"] != "partition_nor.json" {
		t.Fatal("missing explicit firmware")
	}
	data := []byte("test")
	f := filepath.Join(dir, "bootinfo.bin")
	if e := os.WriteFile(f, data, 0600); e != nil {
		t.Fatal(e)
	}
	w := Document{"path": f, "partition": "bootinfo", "sha256": checksum(data), "size": len(data)}
	inspect := func() error {
		_, e := PayloadMetadata(context.Background(), base, []string{dir}, Document{"plan": Document{"writes": []any{w}}}, nil)
		return e
	}
	if e := inspect(); e != nil {
		t.Fatal(e)
	}
	w["path"] = filepath.Join(base, "foreign")
	if inspect() == nil {
		t.Fatal("foreign payload accepted")
	}
	w["path"] = f
	w["sha256"] = strings.Repeat("0", 64)
	if inspect() == nil {
		t.Fatal("changed payload accepted")
	}
}

func TestPreviewWarnsAboutRetainedFirmwareByWriteScope(t *testing.T) {
	disk := Document{"kind": "partition", "storage": "nvme:0", "partition": "rootfs"}
	nor := Document{"kind": "layout", "storage": "active", "target": "mtd"}
	for _, tc := range []struct {
		mode           string
		writes, erases []any
		warn           bool
	}{
		{"full", []any{disk}, nil, true},
		{"full", []any{Document{"storage": "active", "target": "gpt"}}, nil, true},
		{"full", []any{disk, nor}, nil, false},
		{"full", []any{disk, Document{"storage": "NOR", "component": "Firmware"}}, nil, false},
		{"full", []any{disk}, []any{nor}, false},
		{"full", []any{nor}, nil, false},
		{"full", nil, nil, false},
		{"partitions", []any{disk}, nil, false},
	} {
		p := Document{"writes": tc.writes, "erase_ranges": tc.erases, "warnings": []any{"prior"}}
		record := Document{"intent": Document{"mode": tc.mode}, "executor_plan": p}
		preview := Preview(record, "plan", "digest")
		w := preview["warnings"].([]any)
		if w[0] != "prior" || (len(w) == 2 && w[1] == retainedNORWarning) != tc.warn || len(p["warnings"].([]any)) != 1 || preview["digest"] != "digest" {
			t.Fatalf("%+v: %v", tc, w)
		}
	}
}

func TestCheckCompanion(t *testing.T) {
	id := strings.Repeat("1", 24)
	if _, err := Intent(Document{"artifact_id": id, "firmware_artifact_id": id, "mode": "full"}); err == nil || !strings.Contains(err.Error(), "同一份文件") {
		t.Fatalf("expected an actionable duplicate image error, got %v", err)
	}
	os, firmware := strings.Repeat("a", 64), strings.Repeat("b", 64)
	nor := Document{"format": "mtd", "name": "partition_4M.json", "selected": true}
	for _, tc := range []struct {
		name, digest string
		tables       []any
		wantError    bool
	}{
		{"identical-uploads", os, nil, true},
		{"legacy-reader", firmware, nil, false},
		{"independent", firmware, []any{nor}, false},
		{"independent-with-block-bootinfo", firmware, []any{nor, Document{"format": "gpt", "name": "partition_flash.json", "selected": true}}, false},
		{"OS-table", firmware, []any{Document{"format": "gpt", "name": "partition_universal.json", "selected": true}}, true},
		{"combined", firmware, []any{nor, Document{"format": "gpt", "name": "partition_universal.json", "selected": true}}, true},
		{"unselected-OS", firmware, []any{nor, Document{"format": "gpt", "name": "partition_universal.json", "selected": false}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := CheckCompanion(os, tc.digest, Document{"catalogue": tc.tables}); (err != nil) != tc.wantError {
				t.Fatalf("unexpected check: %v", err)
			}
		})
	}
}
