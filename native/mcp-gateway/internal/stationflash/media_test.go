package stationflash

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/strictjson"
)

func TestRemovableErrorsUseReviewedAdvice(t *testing.T) {
	for code, advice := range map[string]string{
		"card-loader-unavailable": "读取板号", "card-media-changed": "查找介质",
		"card-capacity": "空间不足", "card-layout-unsupported": "量产分区表",
		"card-plan-changed": "重新选择镜像", "verify-failed": "请勿使用",
		"card-media-ambiguous": "标识重复", "card-bootfs-installer": "量产标记", "card-bootfs-unreadable": "无法核对启动分区",
	} {
		if strings.HasPrefix(code, "card-bootfs-") {
			for _, op := range []string{"prepare-image", "prepare-directory"} {
				issue := &Failure{Code: code}
				issue.diagnostic(op, "private-test")
				if !strings.Contains(issue.Message, advice) {
					t.Fatalf("%s %s missing guidance", op, code)
				}
			}
		}
		row := `{"event":"error","code":"` + code + `","message":"private-test"}`
		for _, operation := range []string{"media-inventory", "media-plan", "media-execute", "execute"} {
			_, err := readEvents(strings.NewReader(row), operation, nil)
			failed, ok := err.(*Failure)
			if !ok || failed.Code != code || strings.Contains(failed.Message, "private-test") ||
				failed.DiagnosticID == "" || strings.Contains(failed.Message, advice) != (operation != "execute") {
				t.Fatalf("%s %s: unexpected diagnostic %v", operation, code, err)
			}
		}
	}
}

func TestRemovableInterruptedProtocolAdvice(t *testing.T) {
	for _, tc := range []struct{ operation, code, write, advice string }{
		{"media-inventory", "protocol-failed", "", "查找介质"},
		{"media-plan", "flash-operation-failed", "", "预览"},
		{"media-execute", "protocol-failed", "unknown-or-partial", "写入可能不完整"},
		{"media-execute", "flash-operation-failed", "", "请勿"},
		{"media-execute", "target-not-found", "completed", "回读"},
		{"media-execute", "unknown", "unknown-or-partial", "核对原任务"},
	} {
		row := `{"event":"error","code":"` + tc.code + `","result":{"write_result":"` + tc.write + `"},"message":"private-test"}`
		_, err := readEvents(strings.NewReader(row), tc.operation, nil)
		failed, ok := err.(*Failure)
		if !ok || failed.Code != tc.code || failed.DiagnosticID == "" || strings.Contains(failed.Message, "private-test") ||
			!strings.Contains(failed.Message, tc.advice) || tc.operation == "media-execute" && !strings.Contains(failed.Message, "请勿") {
			t.Fatalf("%s %s: %v", tc.operation, tc.code, err)
		}
	}
}

func removableDisk(slot string) Document {
	kind := "sd"
	if strings.HasPrefix(slot, "usb:") {
		kind = "usb"
	}
	return Document{"id": slot, "kind": kind, "sector_size": 512, "size": int64(16 << 30), "capacity_verified": true, "media_id": strings.Repeat("f", 64)}
}

func TestRemovableUSBHintIsBoundAndLimited(t *testing.T) {
	for _, slot := range []string{"mmc:0", "usb:1"} {
		d := removableDisk(slot)
		if !validCard(d, "k3") {
			t.Fatal("old inventory without hints should remain valid")
		}
		for _, hint := range []any{"1209:7abc", "1209:7abc/9Ab1", "1209:7abc/12345", "1209:7ABC/12??", "", nil, 123, "note"} {
			d["usb_hint"] = hint
			want := slot == "usb:1" && (hint == "1209:7abc" || hint == "1209:7abc/9Ab1")
			if validCard(d, "k3") != want {
				t.Fatalf("unexpected hint validation for %s %v", slot, hint)
			}
		}
		delete(d, "usb_hint")
		d["serial"] = "private-stick-id"
		if validCard(d, "k3") {
			t.Fatal("unexpected raw name in card metadata")
		}
	}
}

func TestRemovableInventoryAndIntent(t *testing.T) {
	sd, usb := removableDisk("mmc:0"), removableDisk("usb:6")
	usb["media_id"] = strings.Repeat("e", 64)
	query := Document{"ok": true, "board_serial": "board", "target_generation": "gen", "media": []any{sd, usb}}
	inv, e := CardInventory(query, "k3", "board", "gen")
	if e != nil {
		t.Fatal(e)
	}
	encoded, _ := json.Marshal(inv)
	if !ValidCardInventory(encoded, "k3", "board", "gen") || ValidCardInventory(encoded, "k1", "board", "gen") ||
		ValidCardInventory(encoded, "k3", "other", "gen") || ValidCardInventory(encoded, "k3", "board", "next") {
		t.Fatal("inventory must bind chip, serial and USB generation")
	}
	base := Document{"artifact_id": strings.Repeat("a", 24), "mode": ProductionCard, "media_id": usb["media_id"], "target_storage": "usb:6"}
	in, e := Intent(base)
	if e != nil || in["verify"] != "none" || !CardSelected(inv, in, "k3", "board", "gen") {
		t.Fatal(in, e)
	}
	if _, e = Intent(in); e != nil {
		t.Fatal("normalized intent not reusable", e)
	}
	for k, v := range (Document{"mode": "full", "firmware_table": "partition_flash.json", "target_storage": "mmc:2", "reset_after": false, "verify": "off",
		"firmware_artifact_id": base["artifact_id"], "media_id": "", "selections": []any{Document{}}, "loader_source": "image", "skip_ec": false}) {
		q := maps.Clone(base)
		q[k] = v
		if _, e := Intent(q); e == nil {
			t.Error("accepted", k)
		}
	}
	for k, v := range (Document{"capacity_verified": false, "kind": "sd", "sector_size": 4096, "size": int64(512), "id": "usb:7", "media_id": sd["media_id"], "path": "device"}) {
		bad, other := maps.Clone(query), maps.Clone(usb)
		other[k] = v
		bad["media"] = []any{sd, other}
		if _, e := CardInventory(bad, "k3", "board", "gen"); e == nil {
			t.Error("accepted disk", k)
		}
	}
	query["media"] = []any{usb, usb}
	if _, e := CardInventory(query, "k3", "board", "gen"); e == nil {
		t.Error("duplicate medium")
	}
	query["media"] = []any{}
	if empty, e := CardInventory(query, "k3", "board", "gen"); e != nil || CardSelected(empty, in, "k3", "board", "gen") {
		t.Fatal("empty inventory should revoke prior choice")
	}
}

func TestRemovableReceipt(t *testing.T) {
	sd := removableDisk("mmc:0")
	hash := strings.Repeat("a", 64)
	plan := Document{"mode": BootCard, "verify": "required", "media": sd, "board_serial": "one", "target_generation": "two", "total_bytes": 1024, "artifact": Document{"sha256": hash}}
	result := Document{"ok": true, "mode": BootCard, "write_result": "completed", "verify_result": "verified", "boot_result": "not-requested",
		"verified_bytes": 1024, "written_bytes": 1024, "media_id": sd["media_id"], "board_serial": "one", "target_generation": "two", "target_storage": "mmc:0", "artifact_sha256": hash}
	receipt, e := CardReceipt(plan, result)
	if e != nil || sub(receipt, "media")["media_id"] != sd["media_id"] {
		t.Fatal(receipt, e)
	}
	for k := range result {
		for _, v := range []any{nil, "changed"} {
			x := maps.Clone(result)
			x[k] = v
			if _, e := CardReceipt(plan, x); e == nil {
				t.Error("accepted mismatched", k)
			}
		}
	}
	for k, v := range (Document{"boot_result": "completed", "written_bytes": 512, "verified_bytes": 1536, "verify_result": "skipped", "ec_result": "verified"}) {
		x := maps.Clone(result)
		x[k] = v
		if _, e := CardReceipt(plan, x); e == nil {
			t.Error("accepted mismatched", k)
		}
	}
}

// Optional cross-module check against the actual executor's JSON, including
// all 64-bit fields and omissions made by its encoder.
func TestRemovableExecutorContract(t *testing.T) {
	dir := os.Getenv("DECKLAB_CARD_PLAN_OUTPUT")
	if dir == "" {
		t.Skip("use TestCardTransport and TestCardBootImage to export the executor's isolated previews")
	}
	paths, err := filepath.Glob(filepath.Join(dir, "k*-*-*card.json"))
	if err != nil || len(paths) != 10 {
		t.Fatal(err, len(paths))
	}
	for _, file := range paths {
		t.Run(filepath.Base(file), func(t *testing.T) {
			raw, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			decoded, err := strictjson.Decode(raw)
			if err != nil {
				t.Fatal(err)
			}
			p := decoded.(Document)
			q, err := Intent(Document{"mode": p["mode"], "media_id": sub(p, "media")["media_id"], "target_storage": p["target_storage"], "artifact_id": sub(p, "artifact")["id"], "verify": p["verify"]})
			if err != nil {
				t.Fatal(err)
			}
			b := Document{"board_serial": p["board_serial"], "target_generation": p["target_generation"], "target_id": p["target_id"], "profile": Document{"chip_family": filepath.Base(file)[:2]}}
			rec, e := PlanRecord("web", b, "digest", q, Document{"plan": p, "requires_prepare": false}, nil)
			if e != nil {
				t.Fatal(e)
			}
			out := Preview(rec, "preview", "digest")
			if sub(out, "media")["media_id"] != sub(p, "media")["media_id"] || sub(out, "artifact")["path"] != nil || out["target_generation"] != p["target_generation"] {
				t.Fatalf("incomplete or unsanitized preview: %v", out)
			}
			for field, value := range (Document{"boot_result": "forged", "target_generation": "other", "board_serial": "other", "image_type": "package", "physical_storage": "mmc:2", "verify": "none", "reset_after": true, "mode": "full", "media": nil, "binding_digest": "", "requires_prepare": true}) {
				x := maps.Clone(p)
				x[field] = value
				if _, e := PlanRecord("web", b, "digest", q, Document{"plan": x, "requires_prepare": false}, nil); e == nil {
					t.Error("accepted", field)
				}
			}
			writes := p["writes"].([]any)
			for i, raw := range writes {
				for k, v := range (Document{"offset": 2, "target": "mmc:2", "write_size": 0, "write_sha256": "", "storage": "active", "path": "device", "kind": "firmware"}) {
					other := maps.Clone(raw.(Document))
					other[k] = v
					writes[i] = other
					if CheckScope(q, p) == nil {
						t.Error("accepted", i, k)
					}
					writes[i] = raw
				}
			}
		})
	}
}

func TestCardPolicyAndCompletion(t *testing.T) {
	disk := removableDisk("mmc:0")
	hash := strings.Repeat("a", 64)
	for _, mode := range []string{BootCard, ProductionCard} {
		for _, policy := range []string{"none", "required", "if-supported"} {
			plan := Document{"id": "card", "mode": mode, "media": disk, "board_serial": "board", "target_generation": "gen", "total_bytes": 1024, "artifact": Document{"sha256": hash}, "verify": policy}
			result := Document{"ok": true, "plan_id": "card", "mode": mode, "board_serial": "board", "target_generation": "gen", "media_id": disk["media_id"], "target_storage": disk["id"], "artifact_sha256": hash, "write_result": "completed", "written_bytes": 1024, "boot_result": "not-requested", "verified_bytes": 1024, "verify_result": "verified"}
			if policy == "none" {
				result["verify_result"], result["verified_bytes"] = "not-requested", 0
			}
			receipt, err := CardReceipt(plan, result)
			if err != nil {
				t.Fatal(err)
			}
			result["media_result"] = receipt
			if !CardCompletionMatches(plan, result) {
				t.Fatal(policy, result)
			}
			for field, value := range (Document{"verified_bytes": nil, "written_bytes": 512, "verify_result": "skipped", "boot_result": "completed", "plan_id": "other"}) {
				mod := maps.Clone(result)
				mod[field] = value
				if CardCompletionMatches(plan, mod) {
					t.Errorf("%s accepted wrong %s", policy, field)
				}
			}
			delete(receipt, "written_bytes")
			if CardCompletionMatches(plan, result) != (policy != "none") {
				t.Errorf("legacy counts %s", policy)
			}
			receipt["written_bytes"] = 1024
			if policy == "none" {
				plan["verify"] = "required"
			} else {
				plan["verify"] = "none"
			}
			if CardCompletionMatches(plan, result) {
				t.Fatal("accepted changed policy")
			}
		}
	}
}
