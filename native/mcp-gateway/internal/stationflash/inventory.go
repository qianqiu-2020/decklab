package stationflash

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationimage"
	"decklab/mcp-gateway/internal/strictjson"
)

const (
	K1DiskVersion = "U-Boot 2022.10-disk-decklab-k1-nor"
	metaPage      = 64 << 10
	metaLimit     = 32 << 20
	maxDisk       = 16 << 40
)

var diskName = regexp.MustCompile(`^(nvme|scsi|mmc|usb):[0-3]$`)

type ReadExtent func(Document) (Document, error)
type extentReader struct {
	id     string
	size   int64
	budget *int64
	fetch  ReadExtent
	cache  map[int64][]byte
}

func invalidStorage(detail string) error { return &Failure{Status: 502, Message: detail} }
func count64(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case int:
		return int64(n)
	case json.Number:
		i, e := n.Int64()
		if e == nil {
			return i
		}
	}
	return -1
}

// ReadAt pages only the selected disk. Validate every returned extent before
// admitting its bytes into the cache. A changed or short response is terminal.
func (d *extentReader) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 || off > d.size-int64(len(p)) {
		return 0, io.ErrUnexpectedEOF
	}
	n := 0
	for n < len(p) {
		base := off / metaPage * metaPage
		b := d.cache[base]
		if b == nil {
			size := min(d.size-base, metaPage)
			if *d.budget < size {
				return n, stationimage.ErrBudget
			}
			*d.budget -= size
			doc, e := d.fetch(Document{"storage_id": d.id, "storage_size": d.size, "offset": base, "size": size})
			if e != nil {
				return n, e
			}
			if doc["ok"] != true || doc["storage_id"] != d.id || count64(doc["offset"]) != base || count64(doc["size"]) != size || doc["storage_size"] != nil && count64(doc["storage_size"]) != d.size {
				return n, invalidStorage("system metadata read identity changed")
			}
			encoded := str(doc, "data_b64")
			if len(encoded) != base64.StdEncoding.EncodedLen(int(size)) || strings.ContainsAny(encoded, "\r\n") {
				return n, invalidStorage("invalid system metadata bytes")
			}
			b, e = base64.StdEncoding.Strict().DecodeString(encoded)
			if e != nil || int64(len(b)) != size {
				return n, invalidStorage("short system metadata read")
			}
			d.cache[base] = b
		}
		k := copy(p[n:], b[off-base:])
		n += k
		off += int64(k)
	}
	return n, nil
}

type partition struct {
	name        string
	start, size int64
}

func layout(row Document) ([]partition, error) {
	size, sector := count64(row["size"]), count64(row["sector_size"])
	list, ok := row["partitions"].([]any)
	if !ok || len(list) > 128 {
		return nil, invalidStorage("invalid system storage geometry")
	}
	if size == 0 && sector == 0 && row["state"] == "layout-unavailable" && row["capacity_verified"] == false && len(list) == 0 {
		return nil, nil
	}
	if size < 512 || size > maxDisk || sector != 512 && sector != 4096 || size%sector != 0 {
		return nil, invalidStorage("invalid system storage geometry")
	}
	parts := make([]partition, 0, len(list))
	for _, raw := range list {
		doc, _ := raw.(Document)
		name, ok := doc["name"].(string)
		start, n := count64(doc["offset"]), count64(doc["size"])
		if !ok || utf8.RuneCountInString(name) > 160 || start < 0 || n <= 0 || start > size-n || start%sector != 0 || n%sector != 0 {
			return nil, invalidStorage("invalid system storage partition")
		}
		parts = append(parts, partition{name, start, n})
	}
	slices.SortFunc(parts, func(a, b partition) int { return int(a.start - b.start) })
	var end int64
	for _, p := range parts {
		if p.start < end {
			return nil, invalidStorage("overlapping system storage partitions")
		}
		end = p.start + p.size
	}
	return parts, nil
}

// K1 discovery validates the live GPT of the loader's current block device.
// Its last LBA describes the GPT extent, not a measured physical capacity.
// Only expose the checked ranges. Never pass active to K3 metadata commands.
func K1Inventory(inspection Document) (Document, error) {
	stores, _ := inspection["storages"].([]any)
	if len(stores) != 1 {
		return nil, invalidStorage("K1 active system disk has no readable GPT")
	}
	store, _ := stores[0].(Document)
	if store["id"] != "active" || store["capacity_source"] != "gpt-header" ||
		store["capacity_verified"] != false || !digestRE.MatchString(str(store, "layout_source_digest")) ||
		!empty(store["physical_device"]) {
		return nil, invalidStorage("K1 active system disk GPT was not confirmed")
	}
	parts, err := layout(store)
	if err != nil {
		return nil, err
	}
	if len(parts) == 0 {
		return nil, invalidStorage("K1 active system disk has no readable GPT partitions")
	}
	entries, err := k1Partitions(parts)
	if err != nil {
		return nil, err
	}
	disk := Document{"id": "active", "state": "ready", "read_only": true, "verify": false, "partitions": entries,
		"size": count64(store["size"]), "sector_size": count64(store["sector_size"]),
		"capacity_verified": false, "capacity_source": "gpt-header", "layout_source_digest": store["layout_source_digest"]}
	return k1Readout("active", "active", []Document{disk}), nil
}

func k1Partitions(parts []partition) ([]Document, error) {
	entries := make([]Document, 0, len(parts))
	seen := make(map[string]bool, len(parts))
	for _, p := range parts {
		if strings.TrimSpace(p.name) == "" || seen[p.name] || p.start == 0 || strings.IndexFunc(p.name, unicode.IsControl) >= 0 {
			return nil, invalidStorage("invalid K1 GPT partition")
		}
		seen[p.name] = true
		entries = append(entries, Document{"name": p.name, "offset": p.start, "size": p.size})
	}
	return entries, nil
}

func k1Readout(scope, selected string, disks []Document) Document {
	return Document{"storages": disks, "default_storage": selected, "inventory_scope": scope, "read_only": true,
		"full_backup": false, "boot_priority_editable": false, "versions_supported": false, "metadata_bytes_read": 0}
}

// The maintenance loader reports physical devices independently of its
// Fastboot write target. Even a single reported disk is not an alias for active.
func K1PhysicalInventory(doc Document) (Document, error) {
	stores, ok := doc["storages"].([]any)
	if !ok || len(stores) > 12 || doc["inventory_scope"] != "physical" || doc["read_only"] != true ||
		doc["full_backup"] != false || doc["default_storage"] != "" || doc["boot_priority_editable"] == true {
		return nil, invalidStorage("invalid K1 physical disk inventory")
	}
	disks := make([]Document, 0, len(stores))
	seen := make(map[string]bool)
	for _, value := range stores {
		row, _ := value.(Document)
		id, media := str(row, "id"), str(row, "media_type")
		bus, _, _ := strings.Cut(id, ":")
		size, sector := count64(row["size"]), count64(row["sector_size"])
		if !diskName.MatchString(id) || seen[id] || row["read_only"] != true || size <= 0 || size > maxDisk ||
			sector != 512 && sector != 4096 || size%sector != 0 {
			return nil, invalidStorage("invalid K1 disk identity or capacity")
		}
		seen[id] = true
		if bus == "mmc" && media != "emmc" && media != "sd" {
			return nil, invalidStorage("invalid K1 MMC type")
		}
		if bus == "mmc" && row["capacity_source"] == "mmc-info" {
			if row["capacity_verified"] != false {
				return nil, invalidStorage("invalid K1 MMC disk")
			}
			// U-Boot print_size rounds to the nearest tenth of a binary
			// unit. A final partition can extend just past the display value.
			unit := int64(1)
			for unit*1024 <= size {
				unit *= 1024
			}
			row = maps.Clone(row)
			row["size"] = min(maxDisk, size+(unit/20/sector+1)*sector)
		} else if bus != "mmc" && (bus != "nvme" && bus != "usb" || media != bus) || row["capacity_source"] != "block-count" || row["capacity_verified"] != true {
			return nil, invalidStorage("invalid K1 block device")
		}
		parts, err := layout(row)
		if err != nil {
			return nil, err
		}
		if len(parts) == 0 && row["state"] != "layout-unavailable" || len(parts) > 0 && row["state"] != "ready" {
			return nil, invalidStorage("invalid K1 disk layout state")
		}
		entries, err := k1Partitions(parts)
		if err != nil {
			return nil, err
		}
		disks = append(disks, Document{"id": id, "media_type": media, "state": row["state"], "read_only": true, "verify": false,
			"size": size, "sector_size": sector, "capacity_verified": row["capacity_verified"], "capacity_source": row["capacity_source"], "partitions": entries})
	}
	out := k1Readout("physical", "", disks)
	if raw, present := doc["unresponsive_slots"]; present {
		slots, ok := raw.([]any)
		if !ok || len(slots) == 0 || len(slots) > 4 {
			return nil, invalidStorage("invalid K1 slot report")
		}
		missing := make([]string, 0, len(slots))
		for _, slot := range slots {
			id, _ := slot.(string)
			if !strings.HasPrefix(id, "mmc:") || !diskName.MatchString(id) || seen[id] {
				return nil, invalidStorage("invalid K1 unresponsive slot")
			}
			seen[id] = true
			missing = append(missing, id)
		}
		out["unresponsive_slots"] = missing
	}
	return out, nil
}

// The journal accepts only the read-only projection. In particular an active
// disk cannot acquire physical identifiers or an editable boot priority.
func ValidK1Inventory(raw json.RawMessage) bool {
	_, ok := checkedK1Inventory(raw)
	return ok
}

func checkedK1Inventory(raw json.RawMessage) (Document, bool) {
	value, err := strictjson.Decode(raw)
	doc, ok := value.(Document)
	if err != nil || !ok {
		return nil, false
	}
	project := K1Inventory
	if doc["inventory_scope"] == "physical" {
		project = K1PhysicalInventory
	}
	checked, err := project(doc)
	return checked, err == nil && identical(checked, doc)
}

func IsK1Disk(id string) bool {
	return IsPhysicalDisk(id) && !strings.HasPrefix(id, "scsi:")
}

// Resolve a read-only K1 receipt without equating any device with "active".
// Only the new loader reports an exact user-area block count for MMC.
func K1SystemDisk(raw json.RawMessage, requested string) (string, error) {
	if len(raw) > 64<<10 {
		return "", invalidStorage("K1 physical inventory is too large")
	}
	inv, ok := checkedK1Inventory(raw)
	disks, _ := inv["storages"].([]Document)
	if !ok || inv["inventory_scope"] != "physical" || len(disks) == 0 {
		return "", invalidStorage("invalid K1 physical inventory")
	}
	if requested == "active" {
		return requested, nil
	}
	var ids []string
	for _, d := range disks {
		id := str(d, "id")
		if IsK1Disk(id) && d["capacity_verified"] == true && d["capacity_source"] == "block-count" && count64(d["size"])/count64(d["sector_size"]) < 1<<32 {
			ids = append(ids, id)
		}
	}
	if requested == "auto" && len(disks) == 1 && len(ids) == 1 {
		return ids[0], nil
	}
	if slices.Contains(ids, requested) {
		return requested, nil
	}
	message := "K1 没有可选的系统盘，请检查介质和加载器后重新查盘。"
	if len(ids) > 0 {
		message = "请从 K1 磁盘列表中选择已核实容量的系统盘。" + strings.Join(ids, ", ")
	}
	return "", &Failure{Status: 409, Code: "storage-not-found", Message: message}
}

func PriorityDisk(disks []Document, source string) string {
	prefix := map[string]string{"eeprom:SSD": "nvme:", "eeprom:MMC": "mmc:", "eeprom:UFS": "scsi:", "eeprom:USB": "usb:"}[source]
	if prefix == "" {
		return ""
	}
	match := ""
	for _, row := range disks {
		if id := str(row, "id"); strings.HasPrefix(id, prefix) && count64(row["size"]) != 0 {
			if match != "" {
				return ""
			}
			match = id
		}
	}
	return match
}

// AutoSystemDisk consumes Inventory's validated, live K3 result. A single
// attached disk can be the executor's default even when EEPROM names a
// missing medium. Never substitute that disk for an explicit boot priority.
func AutoSystemDisk(inventory Document) (string, string, error) {
	disks, _ := inventory["storages"].([]Document)
	source := str(inventory, "priority_source")
	disk := PriorityDisk(disks, source)
	if len(disks) == 1 && (source == "ram-policy" || source == "eeprom-unavailable") {
		disk, source = str(disks[0], "id"), "single"
	}
	if inventory["read_only"] != true || disk == "" || str(inventory, "default_storage") != disk {
		return "", "", &Failure{Status: 409, Code: "system-disk-selection-required", Message: "no unique system disk for the current boot priority"}
	}
	for _, row := range disks {
		if row["id"] == disk && row["capacity_verified"] == true && count64(row["size"]) > 0 {
			return disk, source, nil
		}
	}
	return "", "", &Failure{Status: 409, Code: "system-disk-unavailable", Message: "system disk capacity not verified"}
}

// Inventory validates all geometry before starting optional version reads.
// No choice is inferred from disk order. Each partition and the whole request
// have separate limits so metadata reads cannot turn into a disk copy.
func Inventory(doc Document, fetch ReadExtent, progress EventSink) (Document, error) {
	storages, ok := doc["storages"].([]any)
	if doc["ok"] != true || !ok || len(storages) > 16 {
		return nil, invalidStorage("invalid live system storage inventory")
	}
	layouts := make([][]partition, len(storages))
	disks := make([]Document, 0, len(storages))
	seen := map[string]int64{}
	for i, raw := range storages {
		row, _ := raw.(Document)
		id, size := str(row, "id"), count64(row["size"])
		if !diskName.MatchString(id) {
			return nil, invalidStorage("invalid system storage geometry")
		}
		if _, ok := seen[id]; ok {
			return nil, invalidStorage("duplicate system storage identity")
		}
		entries, e := layout(row)
		if e != nil {
			return nil, e
		}
		seen[id] = size
		layouts[i] = entries
		msg := []rune(str(row, "error"))
		state := str(row, "state")
		if state == "" {
			state = "ready"
		}
		disks = append(disks, Document{"id": id, "size": size, "sector_size": count64(row["sector_size"]), "capacity_verified": row["capacity_verified"] == true,
			"state": state, "read_only": true, "error": string(msg[:min(len(msg), 500)])})
	}
	selected := str(doc, "default_storage")
	if doc["default_storage"] != nil && doc["default_storage"] != selected || selected != "" && seen[selected] == 0 {
		return nil, invalidStorage("default storage identity changed")
	}
	out := Document{"storages": disks, "default_storage": selected, "default_candidate": str(doc, "default_candidate"), "priority_source": str(doc, "priority_source"),
		"read_only": true, "full_backup": false, "boot_priority_editable": doc["boot_priority_editable"] == true}
	if ec := sub(doc, "ec"); ec != nil {
		switch ec["state"] {
		case "unavailable", "not-applicable":
			out["ec"] = Document{"state": ec["state"]}
		case "ready":
			v := str(ec, "version")
			if v == "" || utf8.RuneCountInString(v) > 64 || strings.IndexFunc(v, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 || ec["copy"] != "RO" && ec["copy"] != "RW" {
				return nil, invalidStorage("invalid running EC version")
			}
			out["ec"] = Document{"state": "ready", "copy": ec["copy"], "version": v}
		}
	}
	budget := int64(metaLimit)
	for i, row := range disks {
		src := extentReader{str(row, "id"), count64(row["size"]), &budget, fetch, nil}
		entries := make([]Document, 0, len(layouts[i]))
		for _, p := range layouts[i] {
			part := Document{"name": p.name, "offset": p.start, "size": p.size}
			if fetch != nil {
				src.cache = map[int64][]byte{}
				content, e := stationimage.Inspect(io.NewSectionReader(&src, p.start, p.size), p.size, true, 8<<20)
				if e != nil {
					if !errors.Is(e, stationimage.ErrBudget) {
						return nil, e
					}
					content = Document{"version_state": "unknown", "error": e.Error(), "description": "已达到版本识别读取上限"}
				}
				part["content"] = content
				if progress != nil {
					// The budget limits USB reads. It is not a transfer length.
					if e = progress(Document{"event": "progress", "phase": "reading-system-metadata", "done": metaLimit - budget, "total": 0}); e != nil {
						return nil, e
					}
				}
			}
			entries = append(entries, part)
		}
		row["partitions"] = entries
	}
	out["metadata_bytes_read"] = metaLimit - budget
	if b, e := json.Marshal(out); e != nil || len(b) > 48<<10 {
		return nil, invalidStorage("system storage metadata exceeds display limit")
	}
	return out, nil
}
