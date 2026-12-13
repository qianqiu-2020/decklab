package stationflash

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNORReadbackChecks(t *testing.T) {
	for _, protocol := range []string{K1NOR, K3RAM} {
		t.Run(protocol, func(t *testing.T) {
			dir, task := t.TempDir(), strings.Repeat("d", 24)
			data := make([]byte, 8<<20)
			if protocol == K1NOR {
				data = data[:4<<20]
			}
			entries := []any{}
			for _, r := range regions(protocol) {
				b := data[r.start : r.start+r.size]
				copy(b, r.name)
				entries = append(entries, Document{"name": r.name, "offset": r.start, "size": r.size, "sha256": checksum(b)})
			}
			path := filepath.Join(dir, "nor-"+task+"-"+task+"-after.bin")
			if e := os.WriteFile(path, data, 0600); e != nil {
				t.Fatal(e)
			}
			raw := Document{"size": len(data), "sha256": checksum(data), "layout_digest": checksum([]byte("layout")), "partitions": entries, "path": path}
			first := entries[0].(Document)
			wr := Document{"storage": "active", "kind": "partition", "partition": first["name"], "size": len(str(first, "name")), "sha256": checksum([]byte(str(first, "name")))}
			read := func() (*NORReadback, error) {
				return OpenNOR(context.Background(), dir, task, "after", protocol, raw, []any{wr})
			}
			out, e := read()
			if e != nil {
				t.Fatal(e)
			}
			content := sub(out.Parts[0].(Document), "content")
			if content["sha256_scope"] != "partition" || sub(content, "payload_comparison")["matches"] != true {
				t.Fatal("confirmed prefix missing")
			}
			m := []any{Document{"partition": first["name"], "sha256": wr["sha256"], "content": Document{"size": wr["size"]}}}
			if err := CompareSnapshot(context.Background(), out.File, Document{"artifact": raw}, protocol, m); err != nil || sub(m[0].(Document), "board_comparison")["matches"] != true {
				t.Fatal("before comparison", err)
			}
			out.Close()
			for k, bad := range map[string]any{"size": 11, "path": filepath.Join(dir, "other.bin"), "partitions": []any{}, "layout_digest": "unknown"} {
				saved := raw[k]
				raw[k] = bad
				if snap, e := read(); e == nil {
					snap.Close()
					t.Errorf("accepted invalid %s", k)
				}
				raw[k] = saved
			}
			first["sha256"] = strings.Repeat("a", 64)
			if snap, e := read(); e == nil {
				snap.Close()
				t.Error("checksum mismatch accepted")
			}
		})
	}
}
func TestBundleWriteAccounting(t *testing.T) {
	fw := Document{"write_result": "completed", "written_bytes": 9, "verify_result": "verified"}
	sys := Document{"write_result": "completed", "written_bytes": 4, "verify_result": "verified"}
	all := CombinedResult(fw, sys, false)
	if all["verified_bytes"] != int64(0) || all["written_bytes"] != int64(13) || all["verify_result"] != "verified" {
		t.Fatal("verified")
	}
	sys["verify_result"] = "unavailable"
	if CombinedResult(fw, sys, false)["verify_result"] != "unavailable" {
		t.Fatal("verification overclaimed")
	}
	if CombinedResult(fw, nil, true)["write_result"] != "partial" {
		t.Fatal("lost firmware writes")
	}
	sys["write_result"] = "unknown"
	if CombinedResult(fw, sys, true)["write_result"] != "unknown" {
		t.Fatal("unknown reclassified")
	}
}
