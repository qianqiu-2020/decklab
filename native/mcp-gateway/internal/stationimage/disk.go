package stationimage

import (
	"bytes"
	"cmp"
	"fmt"
	"io"
	"slices"
)

var gptNames = map[string]string{
	"c12a7328-f81f-11d2-ba4b-00a0c93ec93b": "EFI System Partition",
	"0fc63daf-8483-4772-8e79-3d69d8477de4": "Linux filesystem",
	"72ec70a6-cf74-40e6-bd49-4bda08e8f224": "Linux root (RISC-V 64)",
	"bc13c2ff-59e6-4262-a352-b275fd6f7172": "Linux extended boot",
	"0657fd6d-a4ab-43c4-84e5-0933c84b4f4f": "Linux swap",
	"ebd0a0a2-b9e5-4433-87c0-68b6b72699c7": "Basic data",
}

func partitions(d *device) (string, []Doc, error) {
	var parts []Doc
	for _, sector := range []int64{512, 4096} {
		if d.size < sector*3 {
			continue
		}
		h := d.load(sector, 92)
		if h == nil || string(h[:8]) != "EFI PART" {
			continue
		}
		lba, count, step := u64(h, 72), u32(h, 80), u32(h, 84)
		if count > 256 || step < 128 || step > 1024 || lba < 1 || lba >= d.size/sector {
			return "", nil, errImage
		}
		data := d.load(lba*sector, count*step)
		if data == nil {
			return "", nil, errImage
		}
		for i := range count {
			p := data[step*i:]
			if u64(p, 0) == 0 && u64(p, 8) == 0 {
				continue
			}
			first, last := u64(p, 32), u64(p, 40)
			if first < 0 || last < first || last >= d.size/sector {
				return "", nil, errImage
			}
			id := guid(p, true)
			parts = append(parts, Doc{"index": i + 1, "name": text([]byte(wide(p[56:128]))), "type": cmp.Or(gptNames[id], id), "offset": first * sector, "size": (last - first + 1) * sector})
		}
		return "gpt", parts, nil
	}
	boot := d.load(0, 512)
	if boot == nil {
		return "", nil, errImage
	}
	if u16(boot, 510) != 0xaa55 {
		return "", nil, nil
	}
	for i := range 4 {
		p := boot[446+16*i:]
		kind, start, n := p[4], u32(p, 8), u32(p, 12)
		if kind == 0 || kind == 0xee || n == 0 {
			continue
		}
		parts = append(parts, Doc{"index": i + 1, "name": "", "type": fmt.Sprintf("0x%02x", kind), "offset": start * 512, "size": n * 512})
	}
	if len(parts) > 0 {
		return "mbr", parts, nil
	}
	return "", nil, nil
}
func scanDisk(d *device, out Doc, metadata bool) []Doc {
	table, parts, e := partitions(d)
	if e != nil {
		out["version_state"] = "invalid-format"
		return nil
	}
	if table == "" {
		return nil
	}
	parts = parts[:min(16, len(parts))]
	out["format"], out["partitions"] = table, parts
	var versions []Doc
	for _, p := range parts {
		start, n := p["offset"].(int64), p["size"].(int64)
		if n > d.size-start {
			continue
		}
		part := &device{io.NewSectionReader(d.raw, start, n), n, d.budget}
		if f := detect(part); f != nil {
			versions = append(versions, inspectFS(f, p, metadata)...)
		} else if name := p["name"].(string); firmwareBanner[name] != nil && n <= maxFirmware {
			payload := part.load(0, n)
			if payload == nil {
				continue
			}
			info := Firmware(payload, name)
			view := Doc{}
			for _, key := range []string{"format", "version", "version_state", "description", "built_at"} {
				if v, ok := info[key]; ok {
					view[key] = v
				}
			}
			p["content"] = view
			if items := info["versions"].([]Doc); len(items) > 0 {
				versions = append(versions, Doc{"partition": name, "value": items[0]["value"], "source": "firmware"})
			}
		}
	}
	return versions
}

// Inspect reads partition or disk metadata from a bounded source. A caller
// inspecting a live USB session must additionally cap device reads across disks.
func Inspect(src io.ReaderAt, size int64, metadata bool, limit int64) (Doc, error) {
	if size < 0 || limit < 0 || limit > 256<<20 {
		return nil, errImage
	}
	if limit == 0 {
		limit = 256 << 20
	}
	d := &device{src, size, &budget{left: limit}}
	out := Doc{"size": size, "format": "raw", "version": nil, "version_state": "unknown", "versions": []Doc{}}
	if h := d.load(0, 4); size >= 28 && h != nil && u32(h, 0) == 0xed26ff3a {
		expanded, e := expand(d)
		if e != nil {
			out["format"], out["version_state"] = "android-sparse", "invalid-format"
			return out, d.budget.err
		}
		d = expanded
		out["sparse"], out["expanded_size"] = true, d.size
	}
	head := d.load(0, min(d.size, 6))
	for _, prefix := range []string{"\xfd7zXZ\x00", "\x1f\x8b", "\x28\xb5\x2f\xfd"} {
		if bytes.HasPrefix(head, []byte(prefix)) {
			out["format"] = "compressed"
			return out, d.budget.err
		}
	}
	var versions []Doc
	if f := detect(d); f != nil {
		out["format"] = f.kind
		versions = inspectFS(f, out, metadata)
	} else {
		versions = scanDisk(d, out, metadata)
	}
	if d.budget.err != nil {
		return nil, d.budget.err
	}
	order := map[any]int{"os-release": 0, "kernel-banner": 1, "module-directory": 2, "bootloader": 3, "firmware": 4}
	slices.SortStableFunc(versions, func(a, b Doc) int { return order[a["source"]] - order[b["source"]] })
	unique := uniqueVersions(versions)
	out["versions"] = unique
	if len(unique) > 0 {
		out["version_state"], out["version"] = "identified", unique[0]["value"]
	} else if out["format"] != "raw" {
		out["version_state"] = "no-version-files"
	}
	return out, nil
}
