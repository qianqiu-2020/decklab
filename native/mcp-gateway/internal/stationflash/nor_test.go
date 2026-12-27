package stationflash

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNORCheckedTail(t *testing.T) {
	for _, mib := range []int{4, 8, 32} {
		t.Run(fmt.Sprintf("%dMiB", mib), func(t *testing.T) {
			dir, id := physicalTempDir(t), strings.Repeat("b", 24)
			data := make([]byte, mib<<20)
			const start = 2112 << 10
			const payload = "U-Boot 2026.01"
			copy(data[start:], payload)
			data[len(data)-1] = 0x7f
			var live, reported []any
			offset := 0
			for i, name := range []string{"bootinfo", "fsbl", "env", "esos", "opensbi", "uboot"} {
				size := []int{128 << 10, 512 << 10, 64 << 10, 1024 << 10, 384 << 10, len(data) - start}[i]
				r := Document{"name": name, "offset": offset, "size": size}
				live = append(live, maps.Clone(r))
				r["sha256"] = checksum(data[offset : offset+size])
				reported = append(reported, r)
				offset += size
			}
			digest := checksum([]byte("checked firmware"))
			disk := Document{"id": "active", "capacity_source": K3RAM, "capacity_verified": true, "verify": true, "size": len(data), "partitions": live}
			inspection := Document{"layout_digest": digest, "storages": []any{disk}}
			profile := Document{"ram_loader_protocol": K3RAM, "nor_fill_tail": true}
			write := Document{"storage": "active", "kind": "partition", "partition": "uboot", "offset": start, "size": len(payload), "sha256": checksum([]byte(payload))}
			source := NORPlan{Profile: profile, Inspection: inspection, Writes: []any{write}}
			base := filepath.Join(dir, "nor-"+id+"-"+id+"-")
			raw := Document{"path": base + "after.bin", "size": len(data), "layout_digest": digest, "sha256": checksum(data), "partitions": reported}
			if e := os.WriteFile(str(raw, "path"), data, 0600); e != nil {
				t.Fatal(e)
			}
			read := func() (*NORReadback, error) {
				return OpenNOR(t.Context(), dir, id, "after", raw, source)
			}
			out, e := read()
			if e != nil {
				t.Fatal(e)
			}
			tail := reported[5].(Document)
			content := sub(out.Parts[5].(Document), "content")
			if count64(content["size"]) != int64(len(data)-start) || content["sha256"] != tail["sha256"] || sub(content, "payload_comparison")["matches"] != true {
				t.Errorf("incorrect digest scope: %v", content)
			}
			if pos, e := out.Seek(0, 1); e != nil || pos != 0 {
				t.Error("consumed snapshot before publication")
			}
			if duplicate, e := payloadMatch(out.File, norRegion{"uboot", start, int64(len(data) - start)}, []any{write, write}); e != nil || duplicate != nil {
				t.Error("ambiguous prefix comparison")
			}
			out.Close()
			if mib == 8 {
				for _, tc := range []struct {
					doc   Document
					key   string
					value any
				}{
					{profile, "nor_fill_tail", false}, {profile, "ram_loader_protocol", K1NOR},
					{inspection, "layout_digest", checksum([]byte("another layout"))}, {inspection, "storages", []any{disk, disk}},
					{disk, "size", 16 << 20}, {disk, "capacity_verified", false}, {disk, "physical_device", "scsi:0"},
					{disk, "verify", false}, {disk, "capacity_source", "other"},
					{live[4].(Document), "offset", 0}, {live[5].(Document), "size", 4 << 20},
					{reported[1].(Document), "size", 1}, {tail, "size", 4 << 20}, {tail, "offset", start + 512},
					{tail, "sha256", checksum(data[start : start+(4<<20)])},
				} {
					v, present := tc.doc[tc.key]
					tc.doc[tc.key] = tc.value
					if snap, e := read(); e == nil {
						snap.Close()
						t.Errorf("accepted changed %s", tc.key)
					}
					if present {
						tc.doc[tc.key] = v
					} else {
						delete(tc.doc, tc.key)
					}
				}
			}
			if e := os.Rename(str(raw, "path"), base+"before.bin"); e != nil {
				t.Fatal(e)
			}
			raw["path"] = base + "before.bin"
			before, e := OpenNOR(t.Context(), dir, id, "before", raw, source)
			if e != nil {
				t.Fatal(e)
			}
			defer before.Close()
			if sub(before.Parts[5].(Document), "content")["payload_comparison"] != nil {
				t.Error("claimed a write when reading before execution")
			}
		})
	}
}

func TestNORReadbackChecks(t *testing.T) {
	for _, protocol := range []string{K1NOR, K3RAM} {
		t.Run(protocol, func(t *testing.T) {
			dir, task := physicalTempDir(t), strings.Repeat("d", 24)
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
				return OpenNOR(context.Background(), dir, task, "after", raw, NORPlan{Profile: Document{"ram_loader_protocol": protocol}, Writes: []any{wr}})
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
