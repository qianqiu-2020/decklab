package stationflash

import (
	"encoding/json"
	"regexp"
)

var storageName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func empty(value any) bool { return value == nil || value == "" || value == false }

// Only automatically generated fixed queries may be persisted as a device
// profile. Never accept a replacement USB selector, executable or host path.
func ValidProfile(p Document) bool {
	b, e := json.Marshal(p)
	if e != nil || len(b) > 512<<10 || !allowed(p, true) {
		return false
	}
	for k := range p {
		switch k {
		case "id", "identity", "storages", "chip_family", "bootrom_identity", "ram_loader_protocol":
		default:
			return false
		}
	}
	id, family := p["id"], p["chip_family"]
	if family != nil && family != "" && family != "k1" && family != "k3" {
		return false
	}
	if protocol := p["ram_loader_protocol"]; !empty(protocol) && (protocol != "spacemit-ram-v1" || id != "auto-spacemit-gpt-v1" || family != "k3" || !empty(p["bootrom_identity"])) {
		return false
	}
	stores, _ := p["storages"].([]any)
	if len(stores) != 1 {
		return false
	}
	storage, _ := stores[0].(Document)
	name, _ := storage["id"].(string)
	if !storageName.MatchString(name) || !empty(storage["select_oem"]) || !empty(storage["layout_target"]) || !empty(storage["verify_getvar"]) {
		return false
	}
	switch id {
	case "auto-live-layout-v1":
		return storage["size_getvar"] == "storage-size:"+name && storage["sector_size_getvar"] == "logical-sector-size:"+name &&
			storage["layout_getvar"] == "partition-layout:"+name && empty(storage["layout_source"]) &&
			(empty(storage["full_disk_target"]) || storage["full_disk_target"] == "disk")
	case "auto-spacemit-gpt-v1":
		return name == "active" && storage["layout_source"] == "spacemit-gpt" && storage["size_getvar"] == "__decklab_gpt_capacity" &&
			empty(storage["full_disk_target"]) && empty(storage["sector_size_getvar"]) && empty(storage["layout_getvar"])
	}
	return false
}
