//go:build decklab_registry_slice

package stationcore

import (
	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationtask"
	"fmt"
	"maps"
	"slices"
)

func (s *Station) flashCapabilities(r request) (object, error) {
	if r.connection != "" && (r.q.Get("resolve_target") == "1" || r.q.Get("target_id") != "") {
		return nil, problem(403, "刷机目标查询需要已登记板卡范围的授权")
	}
	id := r.q.Get("target_id")
	if id == "" {
		v, e := r.target(s)
		if e != nil {
			return nil, e
		}
		if v.b == nil {
			return nil, problem(404, "flashing requires a registered board")
		}
		route, e := s.route(v.serial(), r.actor, "enter-download")
		var provider, controllerState string
		if e == nil && (route.provider != serialProvider || r.canUseSerialDriver(route.managed.config)) {
			provider = route.provider
			if provider == espProvider {
				_, controllerState = s.controllerStatus(route.identity, route.key)
			}
		}
		return object{"supported": false, "board_serial": v.serial(), "modes": []string{}, "artifacts": []object{}, "storages": []object{},
			"can_upload": false, "controlled_download_supported": s.canResolveDownload(r, v, provider, controllerState),
			"reason": "请先选择已核实的 USB 下载设备。"}, nil
	}
	var gen *string
	if r.q.Has("target_generation") {
		g := r.q.Get("target_generation")
		gen = &g
	}
	row, e := s.getFlash(r.ctx, id, gen)
	if e != nil {
		return nil, e
	}
	unbound := r.allDeviceUSBReader() && !r.q.Has("serial") && gen != nil && *gen != ""
	if r.q.Has("serial") && r.q.Get("serial") != serialOf(row) || !r.owner && (serialOf(row) == "" && !unbound || !r.allFlash && !r.q.Has("serial")) {
		return nil, problem(403, "USB flash target board identity changed")
	}
	doc, e := usbDoc(row)
	if e != nil {
		return nil, e
	}
	return s.inspectCapabilities(r, row, doc)
}

func (s *Station) inspectCapabilities(r request, row flashRow, doc object) (object, error) {
	p := child(doc, "profile")
	usb := child(doc, "device")
	serial := serialOf(row)
	caps := s.presentFlash(row, doc)
	flags := s.flashFeatures(r.ctx)
	flashOptions(r, caps, flags)
	holds, e := s.registry.Probe(r.ctx, stationtask.FlashProbe{Action: "holds", TargetID: row.ID})
	if e != nil {
		return nil, e
	}
	stores, _ := child(doc, "inspection")["storages"].([]any)
	if stores == nil {
		stores = []any{}
	}
	reason := text(doc, "reason")
	if reason == "" {
		reason = "当前 USB 设备没有可用的刷机配置。"
	}
	if serial == "" && caps["eeprom_identity_supported"] == true && doc["supported"] == true {
		reason = "board-identity-read-required"
	} else if serial == "" && doc["mode"] == "bootrom" && doc["supported"] == true && (r.owner || r.allDeviceUSBReader()) && !flags["eeprom_identity"] && !flags["eeprom_identity_read"] {
		reason = "board-identity-reader-unavailable"
	}
	maps.Copy(caps, object{
		"board_serial": serial, "binding_revision": 1, "profile": text(p, "id"),
		"control": object{"provider": "manual", "node": "local"}, "console": object{"provider": "none"},
		"executor": object{"provider": "goflash", "node": "local", "endpoint": "auto-" + row.ID},
		"storages": stores, "maintenance": *holds.Holds, "modes": []string{}, "verification": []string{}, "artifacts": []object{},
		"can_upload": false, "reset_required": false, "supported": false, "reason": reason, "readback_supported": false,
		"reset_after_supported": false, "preparable": false, "can_prepare_from_image": false, "nor_workspace_supported": false,
		"stream_flash_supported": false, "storage_inventory_supported": false, "storage_inventory_only": false, "ram_boot_supported": false,
	})
	if serial == "" || s.config.Flash == nil || doc["supported"] != true || usb["usb_address"] == nil || !stationflash.ValidProfile(p) {
		return caps, nil
	}
	safe, e := s.registry.FlashSelection(r.ctx, row)
	if e != nil {
		return nil, e
	}
	if !safe {
		return caps, nil
	}
	gpt := p["id"] == "auto-spacemit-gpt-v1"
	k3 := p["chip_family"] == "k3"
	family := k3 || p["chip_family"] == "k1"
	rom := doc["mode"] == "bootrom" && gpt && family && doc["preparable"] == true && len(child(p, "bootrom_identity")) > 0
	ready := doc["mode"] != "bootrom" && (p["bootrom_identity"] == nil || p["bootrom_identity"] == false)
	// Use the same loader check as storage admission. An inventory-only
	// reply forces even an explicit workspace request into metadata mode.
	disk := diskAttempt{profile: p, device: usb, k1Disks: p["chip_family"] == "k1" && k1DiskListSupported(doc, flags)}
	readable := gpt && family && (rom || ready) && disk.canReadNOR(s)
	inventory := readable || gpt && ready && doc["mode"] == "loader" && disk.liveK1()
	caps["storage_inventory_supported"], caps["storage_inventory_only"] = inventory, inventory
	if inventory {
		caps["storage_inventory_versions_supported"] = k3
		if !k3 {
			caps["storage_inventory_scope"] = "active"
			if disk.k1Disks {
				caps["storage_inventory_scope"] = "physical"
			}
		}
	}
	if !r.canFlash() {
		return caps, nil
	}
	if inventory && flags["removable_media"] && (k3 || k1DiskWriteSupported(doc, flags)) {
		caps["removable_media_supported"] = true
		caps["removable_media_kinds"] = []string{"sd"}
		if k3 {
			caps["removable_media_kinds"] = []string{"sd", "usb"}
		}
		if media := child(doc, "removable_media"); media != nil && media["target_generation"] == row.Generation && media["board_serial"] == serial {
			caps["removable_media"] = stationflash.Public(media)
		}
	}
	if readable {
		caps["nor_workspace_supported"] = true
		caps["storage_inventory_only"], caps["storage_inventory_preferred"] = false, k3 && inventory
	}
	if !ready && !rom {
		return caps, nil
	}
	streamPrep := rom && readable && (k3 || disk.k1Disks)
	liveLoader := ready && doc["mode"] == "loader"
	if disk.k1Disks && inventory && k1DiskWriteSupported(doc, flags) {
		caps["k1_disk_write"] = true
		caps["storage_inventory_preferred"] = true
	}
	if gpt && family && (streamPrep || liveLoader) {
		caps["stream_flash_supported"] = true
		caps["stream_prepare_only"] = streamPrep
		if caps["k1_disk_write"] != true && (streamPrep && disk.k1Disks || liveLoader && (k1MaintenanceLoader(doc) || k1NamedLoader(p))) {
			caps["stream_active_only"] = true
		}
		caps["stream_nor_supported"] = caps["stream_active_only"] != true && streamNOR(flags, caps["k1_disk_write"] == true)
		if k3 && liveLoader && fmt.Sprint(caps["usb_link_speed"]) == "3" {
			caps["stream_prefer_usb3"] = s.loaderAvailable("k3", "nor", false) && !s.useUSB2(usb) && serial == text(child(doc, "identity"), "eeprom-serial")
		}
	}
	if r.owner && r.actor == "web" && k3 && gpt && (liveLoader || streamPrep) {
		caps["calibrate_supported"] = true
		caps["flash_configuration"] = s.tuning.Find(s.flashRoot(), usb)
	}
	if gpt && family && (rom || ready && k3 && p["ram_loader_protocol"] == stationflash.K3RAM) {
		reason := s.ramReason(p, flags)
		caps["ram_boot_supported"] = reason == ""
		if reason != "" {
			caps["ram_boot_reason"] = reason
		}
	}
	artifacts, e := s.registry.Artifact(r.ctx, stationtask.ArtifactRequest{Action: "scan", Scan: "flash-ready"})
	if e != nil {
		return nil, e
	}
	list := []object{}
	for _, row := range *artifacts.Rows {
		a := row.Artifact
		if r.actor != "web" && (a.Actor != r.actor || a.Serial != serial) {
			continue
		}
		item := object{"id": a.ID, "name": a.Name, "size": a.Size, "sha256": a.SHA256}
		s.directoryInfo(&a, item)
		list = append(list, item)
	}
	verify := len(stores) > 0
	for _, v := range stores {
		store, _ := v.(object)
		verify = verify && store["verify"] == true
	}
	modes, _ := doc["modes"].([]any)
	if len(modes) == 0 {
		modes = []any{"full"}
	}
	maps.Copy(caps, object{"supported": true, "reason": "", "modes": modes, "can_upload": true, "artifacts": list, "readback_supported": verify,
		"verification": object{"required": verify}, "reset_after_supported": true, "skip_verification_supported": true, "image_preparation_supported": true})
	if rom {
		caps["bootrom_preview_supported"], caps["preparable"], caps["can_prepare_from_image"] = true, true, true
		sources := []string{"image"}
		if s.loaderAvailable(text(p, "chip_family"), "flash", disk.usb2(s)) {
			sources = []string{"builtin", "image"}
		}
		caps["loader_sources"] = sources
	}
	if readable && (rom || k3 && liveLoader && reason == "live-gpt-unavailable") && !slices.Contains(modes, any("partitions")) {
		caps["modes"] = append(slices.Clone(modes), "partitions")
	}
	return caps, nil
}
