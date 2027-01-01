package stationflash

import (
	"context"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"decklab/mcp-gateway/internal/stationimage"
	"decklab/mcp-gateway/internal/stationpath"
	"decklab/mcp-gateway/internal/strictjson"
)

const firmwareMetadataLimit = 16 << 20

// ReadReceipt reads only a regular file directly under the owned preparation.
// An executor may use this indirection for results that exceed its line limit.
func ReadReceipt(dir, name string, limit int64) (Document, error) {
	bad := badPlan("invalid image preparation receipt")
	if filepath.Base(name) != name {
		return nil, bad
	}
	root, e := os.OpenRoot(dir)
	if e != nil {
		return nil, bad
	}
	defer root.Close()
	f, e := openPayload(root, name)
	if e != nil {
		return nil, bad
	}
	defer f.Close()
	data, e := io.ReadAll(io.LimitReader(f, limit+1))
	if e != nil || int64(len(data)) > limit {
		return nil, bad
	}
	raw, e := strictjson.Decode(data)
	doc, ok := raw.(Document)
	if e != nil || !ok {
		return nil, bad
	}
	return doc, nil
}
func openPayload(root *os.Root, name string) (*os.File, error) {
	stale := badPlan("prepared image member changed")
	if !filepath.IsLocal(name) {
		return nil, stale
	}
	info, e := root.Lstat(name)
	if e != nil || !info.Mode().IsRegular() {
		return nil, stale
	}
	f, e := root.Open(name)
	if e != nil {
		return nil, stale
	}
	after, e := f.Stat()
	if e != nil || !os.SameFile(info, after) || after.Size() != info.Size() {
		f.Close()
		return nil, stale
	}
	return f, nil
}
func payloadFile(roots []string, path string) (*os.File, error) {
	bad := badPlan("image payload escaped its managed workspace")
	if path == "" || !filepath.IsAbs(path) {
		return nil, bad
	}
	for _, base := range roots {
		rel, e := filepath.Rel(base, path)
		if e != nil || !filepath.IsLocal(rel) {
			continue
		}
		if !stationpath.Physical(path) {
			return nil, bad
		}
		r, e := os.OpenRoot(base)
		if e != nil {
			return nil, bad
		}
		defer r.Close()
		return openPayload(r, rel)
	}
	return nil, bad
}

// A raw, uncompressed upload need not have a second copy in the image
// cache. Use only the handle pinned by this preview for its exact digest.
type SealedPayload struct {
	File   *os.File
	SHA256 string
}

// Inspect returns filesystem facts on the image itself or on each GPT/MBR
// partition. Check both shapes before deciding to read a large executable.
func anyPayloadFS(image Document, match func(Document) bool) bool {
	parts, _ := image["partitions"].([]Document)
	return match(image) || slices.ContainsFunc(parts, match)
}

func payloadInfo(d Document, folders []string, part string, inputs map[string]SealedPayload) (Document, error) {
	firmware := slices.Contains([]string{"bootinfo", "fsbl", "env", "esos", "opensbi", "uboot"}, part)
	if !firmware && d["kind"] != "partition" && d["kind"] != "disk" {
		return nil, nil
	}
	n := count64(d["size"])
	if n <= 0 || firmware && n > firmwareMetadataLimit {
		return nil, nil
	}
	path := str(d, "path")
	var file *os.File
	if sealed, ok := inputs[path]; ok {
		if sealed.SHA256 != d["sha256"] || sealed.File == nil {
			return nil, badPlan("selected image checksum changed")
		}
		file = sealed.File
	} else {
		var e error
		file, e = payloadFile(folders, path)
		if e != nil {
			if !firmware {
				return nil, nil
			}
			return nil, e
		}
		defer file.Close()
	}
	info, e := file.Stat()
	if e != nil || info.Size() != n {
		return nil, badPlan("image payload size changed during metadata read")
	}
	if firmware {
		raw, e := io.ReadAll(io.NewSectionReader(file, 0, n+1))
		if e != nil || int64(len(raw)) != n || checksum(raw) != d["sha256"] {
			return nil, badPlan("NOR payload checksum changed during metadata read")
		}
		doc := stationimage.Firmware(raw, part)
		doc["sha256"], doc["sha256_scope"] = d["sha256"], "payload"
		return doc, nil
	}
	doc, e := stationimage.Inspect(file, n, true, 32<<20)
	if e != nil {
		return nil, nil
	}
	// Only a local, prepared payload can afford to inspect a large kernel
	// or EFI executable. Keep the directory facts if the deeper read is
	// over budget or cannot identify the executable.
	if anyPayloadFS(doc, func(fs Document) bool {
		boot := sub(fs, "boot")
		return boot["kernel_files"] != nil || boot["efi"] != nil && boot["loader"] == nil
	}) {
		full, err := stationimage.Inspect(file, n, false, 32<<20)
		if err == nil && anyPayloadFS(full, func(fs Document) bool {
			return fs["kernels"] != nil || sub(fs, "boot")["loader"] != nil
		}) {
			doc = full
		}
	}
	return doc, nil
}
func payloadKey(d Document) [3]string {
	return [3]string{str(d, "storage"), str(d, "partition"), str(d, "sha256")}
}

// WrittenSystem identifies the console login hint from the exact planned
// payload. true with an empty family invalidates an older system hint.
// Firmware and unrelated partition writes leave it untouched.
func WrittenSystem(record Document) (string, bool) {
	if CardMode(str(sub(record, "intent"), "mode")) || sub(record, "executor_plan")["image_type"] == "card" {
		return "", false
	}
	content, replaced := WrittenContents(sub(record, "executor_plan"), record["payload_metadata"])
	family, found := "", false
	for _, row := range content {
		info := sub(row, "os")
		if len(info) == 0 {
			continue
		}
		id := strings.ToLower(strings.Trim(strings.TrimSpace(str(info, "id")), "\"'"))
		switch id {
		case "debian", "bianbu", "buildroot":
		default:
			id = ""
		}
		if found && family != id {
			return "", true
		}
		family, found = id, true
	}
	return family, found || replaced
}

// WrittenContents joins inspection results only to ranges in this system
// write. The same selection is used for login hints and plan verification.
func WrittenContents(plan Document, metadata any) ([]Document, bool) {
	writes, _ := plan["writes"].([]any)
	selected := make(map[[3]string]bool)
	replaced := false
	for _, raw := range writes {
		d, _ := raw.(Document)
		switch strings.ToLower(str(d, "storage")) {
		case "nor", "mtd":
			continue
		}
		if d["kind"] == "disk" || strings.EqualFold(str(d, "target"), "gpt") {
			replaced = true
		}
		switch strings.ToLower(str(d, "partition")) {
		case "os", "system", "root", "rootfs":
			replaced = true
		}
		if (d["kind"] == "disk" || d["kind"] == "partition") && digestRE.MatchString(str(d, "sha256")) {
			selected[payloadKey(d)] = true
		}
	}
	rows, _ := metadata.([]any)
	var contents []Document
	for _, raw := range rows {
		d, _ := raw.(Document)
		if selected[payloadKey(d)] {
			contents = append(contents, sub(d, "content"))
		}
	}
	return contents, replaced
}

func PayloadMetadata(ctx context.Context, base string, folders []string, result Document, inputs map[string]SealedPayload) ([]any, error) {
	cached := []any{}
	for _, dir := range folders {
		if !OwnedWorkspace(base, dir) {
			return nil, staleLoader
		}
		if _, err := os.Lstat(filepath.Join(dir, "image-metadata.json")); err == nil {
			meta, e := ReadReceipt(dir, "image-metadata.json", 8<<20)
			if e != nil {
				return nil, e
			}
			rows, e := values(meta, "payload_metadata")
			if e != nil {
				return nil, e
			}
			if count64(meta["metadata_version"]) != MetadataVersion {
				continue
			}
			cached = append(cached, rows...)
		}
	}
	writes, e := values(sub(result, "plan"), "writes")
	if e != nil {
		return nil, e
	}
	cand, e := values(result, "payload_candidates")
	if e != nil {
		return nil, e
	}
	rows := []any{}
	seen := map[[3]string]bool{}
	for _, raw := range slices.Concat(writes, cand) {
		if e := ctx.Err(); e != nil {
			return nil, e
		}
		if len(rows) >= 128 {
			break
		}
		d, _ := raw.(Document)
		key := payloadKey(d)
		if seen[key] || !digestRE.MatchString(key[2]) {
			continue
		}
		var row Document
		for _, item := range cached {
			hit, _ := item.(Document)
			if hit["sha256"] == key[2] && (hit["partition"] == key[1] || hit["partition"] == "" && sub(hit, "content")["filesystem"] != nil) {
				row = maps.Clone(hit)
				break
			}
		}
		if row == nil {
			data, e := payloadInfo(d, folders, key[1], inputs)
			if e != nil {
				return nil, e
			}
			if data == nil {
				continue
			}
			row = Document{"sha256": key[2], "content": data}
		}
		row["partition"], row["storage"] = key[1], key[0]
		rows = append(rows, row)
		seen[key] = true
	}
	return rows, nil
}
