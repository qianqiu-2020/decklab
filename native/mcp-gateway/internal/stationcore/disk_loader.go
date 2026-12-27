//go:build decklab_registry_slice

package stationcore

import (
	"bytes"
	"encoding/json"
	"maps"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationtask"
)

// A ready K3 loader needs no host files. Require the exact automatic
// catalogue returned at discovery. Missing and null identity are equivalent.
func sameLiveLoader(original, prepared object) bool {
	if !stationflash.ValidProfile(prepared) || prepared["ram_loader_protocol"] != stationflash.K3RAM {
		return false
	}
	a, b := maps.Clone(original), maps.Clone(prepared)
	if a["identity"] == nil && b["identity"] == nil {
		delete(a, "identity")
		delete(b, "identity")
	}
	x, e := json.Marshal(a)
	y, f := json.Marshal(b)
	return e == nil && f == nil && bytes.Equal(x, y)
}
func (a *diskAttempt) makeLoader(j *job, mode string) error {
	s := j.s
	path, budget, release, e := s.reserveWorkspace(j.ctx, 800<<20, 32<<20)
	if e != nil {
		return e
	}
	defer release()
	a.workspace = path
	root := s.flashRoot()
	req := a.binding()
	req["mode"], req["workspace"], req["max_cache_bytes"] = "partitions", path, budget
	op := "nor-read-profile"
	if mode == "ram-boot" {
		op = "ram-boot-profile"
	}
	var bundle object
	if len(child(a.profile, "bootrom_identity")) > 0 {
		mat, e := stationflash.LoadMaterials(s.config.Loaders)
		if e != nil {
			return e
		}
		train := s.training.Find(root, a.device, mat.FSBLDigest())
		bundle, e = mat.Stage(j.ctx, root, path, text(a.profile, "chip_family"), mode, a.usb2(s), train)
		if e != nil {
			return e
		}
		req["boot_materials"] = bundle
	}
	prepared, e := j.flashCall(op, req, time.Minute, j.flashCheck, nil)
	if e != nil {
		return e
	}
	if bundle != nil {
		if e = stationflash.ValidateLoader(j.ctx, root, path, a.profile, prepared, bundle); e != nil {
			return e
		}
	} else if !sameLiveLoader(a.profile, prepared) {
		return problem(409, "detected USB loader profile changed")
	}
	q := a.record("workspace")
	q.Workspace = path
	if a.storage || a.prefix == "preview-" {
		q = a.record("details")
		q.Details, e = flashDocument(object{"workspace": path}, 4096)
		if e != nil {
			return e
		}
	}
	if e = a.persist(j, q); e != nil {
		return e
	}
	a.profile = prepared
	return nil
}

func (a *diskAttempt) prepareLoader(j *job) error {
	return a.loadRAM(j, false)
}

func (a *diskAttempt) loadRAM(j *job, identityOnly bool) error {
	base := a.binding()
	if identityOnly {
		base["identity_only"] = true
	}
	if a.usb2(j.s) {
		if !j.s.flashFeatures(j.ctx)["k3_usb_speed"] {
			return problem(503, "USB 2 transfer requires an updated executor")
		}
		base["skip_usb3"] = true
	}
	base["task_id"], base["attempt_id"] = a.q.TaskID, a.q.TaskID
	if a.profile["ram_loader_protocol"] == stationflash.K1NOR {
		base["mode"] = "partitions"
	}
	check := j.flashCheck
	if a.storage {
		if e := a.persist(j, a.record("workspace-prepare")); e != nil {
			return e
		}
		check = func() error {
			if e := j.flashCheck(); e != nil {
				return e
			}
			return a.persist(j, a.record("workspace-checkpoint"))
		}
	}
	prepared, e := j.flashCall("prepare", base, time.Hour, check, a.events(j))
	if e != nil {
		return e
	}
	k1Inventory := (a.q.Action == "match" || a.q.StreamOptions != nil || a.prefix == "preview-" && a.profile["ram_loader_protocol"] == stationflash.K1NOR) && a.profile["chip_family"] == "k1"
	k1Loader := (a.prefix == "ram-" || a.storage || k1Inventory) && a.profile["chip_family"] == "k1"
	if (identityOnly || k1Loader) && (prepared["prepared"] != true || prepared["final_checked"] != true || prepared["write_result"] != "not-started") {
		return problem(409, "临时加载器未确认准备完成")
	}
	identity := child(prepared, "final_identity")
	if identity["serialno"] != a.q.Serial || identity["eeprom-serial"] != a.q.Serial {
		return problem(409, stationflash.LoaderIdentityUnconfirmed)
	}
	observed, final, e := j.observedLoader(child(prepared, "final_device"))
	if e != nil {
		return e
	}
	if k1Inventory && (a.profile["ram_loader_protocol"] != stationflash.K1NOR ||
		stationflash.PhysicalPort(a.device) != stationflash.PhysicalPort(final) || observed.Selector == a.q.Selector) {
		return problem(409, "未在原 USB 接口确认 K1 临时加载器。请核对接口并重新进入下载模式。")
	}
	// USB backends may lowercase the descriptor. Keep both board readings above exact.
	if serial := text(final, "usb_serial"); serial != "" && stationflash.PhysicalPort(a.device) != stationflash.PhysicalPort(final) &&
		!strings.EqualFold(serial, a.q.Serial) {
		return problem(409, "临时加载器的 USB 序列号与原板号不符。请核对板卡和刷机线，重新进入下载模式后再检测。")
	}
	if e = j.flashCheck(); e != nil {
		return e
	}
	hand := a.record("handoff")
	hand.Selector, hand.Serial = observed.Selector, a.q.Serial
	reply, e := j.s.registry.Prepare(j.ctx, hand)
	if e != nil {
		return e
	}
	if !taskID.MatchString(reply.Generation) || reply.Generation == a.q.Generation {
		j.s.registry.Fence()
		return stationtask.ErrRegistryLost
	}
	a.device, a.q.Generation = final, reply.Generation
	if k1Inventory {
		a.k1LoaderIdentity = identity
	}
	return nil
}

func (j *job) observedLoader(device object) (*stationtask.FlashObservation, object, error) {
	changed := problem(409, "准备后的 USB 连接已变化，请重新读取")
	obs, e := stationtask.ObserveUSB(object{"device": device, "mode": "loader"})
	if e != nil || device["usb_address"] == nil {
		return nil, nil, changed
	}
	var final object
	if json.Unmarshal([]byte(obs.Selector), &final) != nil {
		return nil, nil, changed
	}
	list, e := j.s.usbDevices(j.ctx, nil, "")
	if e != nil {
		return nil, nil, e
	}
	var matched *stationtask.FlashObservation
	for _, candidate := range list {
		v, e := stationtask.ObserveUSB(candidate)
		if e != nil {
			return nil, nil, changed
		}
		if stationflash.PhysicalPort(child(candidate, "device")) == stationflash.PhysicalPort(final) {
			if matched != nil || v.Selector != obs.Selector {
				return nil, nil, changed
			}
			matched = &v
		}
	}
	if matched == nil {
		return nil, nil, changed
	}
	return matched, final, nil
}

func (a *diskAttempt) observeLoader(j *job, protocol string) (object, json.RawMessage, error) {
	row, e := j.s.getFlash(j.ctx, a.q.TargetID, &a.q.Generation)
	if e != nil {
		return nil, nil, e
	}
	facts, e := j.s.inspectUSB(j.ctx, row, probeExpectation{board: a.q.Serial})
	if e != nil {
		return nil, nil, e
	}
	profile := child(facts.doc, "profile")
	if facts.strong != a.q.Serial || facts.doc["mode"] != "loader" || facts.doc["supported"] != true || profile["chip_family"] != a.profile["chip_family"] || len(child(profile, "bootrom_identity")) != 0 || protocol != "" && protocol != stationflash.K1NOR && profile["ram_loader_protocol"] != protocol {
		return nil, nil, problem(409, "无法确认临时加载器对应原板卡和芯片。请核对板卡和刷机线，重新进入下载模式后再检测。")
	}
	if e = a.check(j); e != nil {
		return nil, nil, e
	}
	delete(facts.doc, "inspection")
	raw, e := flashDocument(facts.doc, 64<<10)
	return profile, raw, e
}

func (a *diskAttempt) publishLoader(j *job, protocol string) error {
	q := a.record("loader-observation")
	profile, observation, e := a.observeLoader(j, protocol)
	if e != nil {
		return e
	}
	q.Observation = observation
	if e = a.persist(j, q); e != nil {
		return e
	}
	if !a.storage || protocol != stationflash.K1NOR {
		a.profile = profile
	}
	return a.check(j)
}
