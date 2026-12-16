package stationflash

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"decklab/mcp-gateway/internal/stationimage"
)

type norRegion struct {
	name        string
	start, size int64
}

func regions(protocol string) []norRegion {
	if protocol == K1NOR {
		return []norRegion{{"opensbi", 448 << 10, 192 << 10}}
	}
	return []norRegion{{"bootinfo", 0, 128 << 10}, {"fsbl", 128 << 10, 512 << 10}, {"env", 640 << 10, 64 << 10}, {"esos", 704 << 10, 1024 << 10}, {"opensbi", 1728 << 10, 384 << 10}, {"uboot", 2112 << 10, 4096 << 10}}
}
func SameCapacity(disk, snapshot Document) bool {
	size := count64(disk["size"])
	return size > 0 && size == count64(snapshot["size"])
}
func norCapacity(n int64, protocol string) bool {
	if protocol == K1NOR {
		return n == 4<<20 || n == 8<<20 || n == 16<<20
	}
	return n >= 8<<20 && n <= 256<<20
}

// NORPlan refers to the checked firmware component, even when the enclosing
// plan also writes a system disk. A storage inspection has no writes yet.
type NORPlan struct {
	Profile, Inspection Document
	Writes              []any
}

func (r norRegion) matches(part Document) bool {
	return part["name"] == r.name && count64(part["offset"]) == r.start && count64(part["size"]) == r.size
}

func (p NORPlan) catalogue(raw Document) ([]norRegion, error) {
	protocol, n := str(p.Profile, "ram_loader_protocol"), count64(raw["size"])
	fill := p.Profile["nor_fill_tail"] == true
	if !norCapacity(n, protocol) && !(fill && n == 4<<20) {
		return nil, badPlan("invalid whole NOR snapshot capacity")
	}
	parts := regions(protocol)
	if !fill {
		return parts, nil
	}
	// Only the checked K3 RAM map may extend (or shorten) uboot to the
	// end of the chip. Neither the file nor its receipt selects this map.
	stores, _ := p.Inspection["storages"].([]any)
	if protocol != K3RAM || len(stores) != 1 || p.Inspection["layout_digest"] != raw["layout_digest"] {
		return nil, badPlan("NOR snapshot layout differs from checked firmware")
	}
	disk, _ := stores[0].(Document)
	live, _ := disk["partitions"].([]any)
	if disk["id"] != "active" || !empty(disk["physical_device"]) || disk["capacity_source"] != K3RAM || disk["capacity_verified"] != true || disk["verify"] != true || !SameCapacity(disk, raw) || len(live) != len(parts) {
		return nil, badPlan("NOR snapshot does not cover the checked storage")
	}
	last := &parts[len(parts)-1]
	last.size = n - last.start
	for i, r := range parts {
		part, _ := live[i].(Document)
		if !r.matches(part) {
			return nil, badPlan("checked NOR partition extent changed")
		}
	}
	return parts, nil
}

// A whole NOR readback carries hashes over complete partitions. A prefix
// comparison is meaningful only with the exact size of one confirmed write.
type NORReadback struct {
	*os.File
	Size  int64
	Parts []any
}

func OpenNOR(ctx context.Context, dir, task, phase string, raw Document, plan NORPlan) (*NORReadback, error) {
	n := count64(raw["size"])
	if !targetID.MatchString(task) || phase != "before" && phase != "after" || !digestRE.MatchString(str(raw, "layout_digest")) || !digestRE.MatchString(str(raw, "sha256")) {
		return nil, badPlan("invalid whole NOR snapshot receipt")
	}
	base := filepath.Join(dir, "nor-"+task+"-"+task+"-")
	path := str(raw, "path")
	if path != base+phase+".bin" && !(phase == "before" && path == base+"prewrite.bin") {
		return nil, badPlan("NOR snapshot escaped its managed workspace")
	}
	catalogue, e := plan.catalogue(raw)
	if e != nil {
		return nil, e
	}
	parts, _ := raw["partitions"].([]any)
	if len(parts) != len(catalogue) {
		return nil, badPlan("NOR snapshot partition catalogue is incomplete")
	}
	f, e := payloadFile([]string{dir}, path)
	if e != nil {
		return nil, e
	}
	keep := false
	defer func() {
		if !keep {
			f.Close()
		}
	}()
	st, e := f.Stat()
	if e != nil || st.Size() != n {
		return nil, badPlan("whole NOR snapshot size changed")
	}
	result := &NORReadback{File: f, Size: n}
	for i, r := range catalogue {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		part, _ := parts[i].(Document)
		if !r.matches(part) || r.start+r.size > n {
			return nil, badPlan("NOR snapshot partition extent changed")
		}
		content, e := partitionContent(f, r)
		if e != nil {
			return nil, e
		}
		if part["sha256"] != content["sha256"] {
			return nil, badPlan("NOR snapshot partition checksum changed")
		}
		content["sha256_scope"] = "partition"
		if phase == "after" {
			matched, e := payloadMatch(f, r, plan.Writes)
			if e != nil {
				return nil, e
			}
			if matched != nil {
				content["payload_comparison"] = matched
			}
		}
		result.Parts = append(result.Parts, Document{"name": r.name, "offset": r.start, "size": r.size, "content": content})
	}
	keep = true
	return result, nil
}
func norDigest(f *os.File, start, n int64) (string, error) {
	h := sha256.New()
	if _, e := io.CopyN(h, io.NewSectionReader(f, start, n), n); e != nil {
		return "", badPlan("NOR snapshot partition is incomplete")
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

func partitionContent(f *os.File, r norRegion) (Document, error) {
	if r.size <= firmwareMetadataLimit {
		b := make([]byte, r.size)
		if _, e := f.ReadAt(b, r.start); e != nil {
			return nil, badPlan("NOR snapshot partition is incomplete")
		}
		return stationimage.Firmware(b, r.name), nil
	}
	// A fill-to-end partition can span most of a 256 MiB chip. Verify all
	// bytes without treating its erased tail as a firmware image to parse.
	sum, e := norDigest(f, r.start, r.size)
	if e != nil {
		return nil, e
	}
	return Document{"size": r.size, "sha256": sum, "format": "raw", "version": nil, "version_state": "unknown", "versions": []any{}}, nil
}

func payloadMatch(f *os.File, r norRegion, writes []any) (Document, error) {
	var match Document
	for _, raw := range writes {
		w, _ := raw.(Document)
		offset := r.start
		if v, exists := w["offset"]; exists {
			offset = count64(v)
		}
		n := count64(w["size"])
		if w["storage"] != "active" || w["partition"] != r.name || w["kind"] != "partition" || r.start != offset || n < 1 || n > r.size || !digestRE.MatchString(str(w, "sha256")) {
			continue
		}
		if match != nil {
			return nil, nil
		}
		match = w
	}
	if match == nil {
		return nil, nil
	}
	n := count64(match["size"])
	actual, e := norDigest(f, r.start, n)
	if e != nil {
		return nil, e
	}
	return Document{"size": n, "sha256": actual, "expected_sha256": match["sha256"], "matches": match["sha256"] == actual}, nil
}
func CompareSnapshot(ctx context.Context, f *os.File, receipt Document, protocol string, metadata []any) error {
	artifact := sub(receipt, "artifact")
	size := count64(artifact["size"])
	if !norCapacity(size, protocol) {
		return badPlan("invalid snapshot capacity")
	}
	before, e := f.Stat()
	if e != nil || before.Size() != size {
		return badPlan("NOR comparison backup size changed")
	}
	hash := sha256.New()
	if _, e := io.CopyN(hash, f, size); e != nil || fmt.Sprintf("%x", hash.Sum(nil)) != artifact["sha256"] {
		return badPlan("NOR comparison backup checksum changed")
	}
	for _, item := range metadata {
		d, _ := item.(Document)
		if e = ctx.Err(); e != nil {
			return e
		}
		n := count64(sub(d, "content")["size"])
		if n <= 0 || !digestRE.MatchString(str(d, "sha256")) {
			continue
		}
		for _, r := range regions(protocol) {
			if r.name != d["partition"] || n > r.size {
				continue
			}
			b := make([]byte, n)
			if _, e = f.ReadAt(b, r.start); e != nil {
				return badPlan("NOR comparison backup is incomplete")
			}
			sum := checksum(b)
			d["board_comparison"] = Document{"size": n, "sha256": sum, "expected_sha256": d["sha256"], "matches": d["sha256"] == sum,
				"phase": "before", "backup_id": artifact["id"], "backup_sha256": artifact["sha256"]}
		}
	}
	after, e := f.Stat()
	if e != nil || after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		return badPlan("NOR comparison backup changed")
	}
	return nil
}
