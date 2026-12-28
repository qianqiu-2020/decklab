//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"errors"
	"maps"
	"time"

	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationtask"
)

func (a *eepromAttempt) prepareReader(j *job, candidate object) error {
	profile := child(candidate, "profile")
	if !stationflash.ValidProfile(profile) {
		return problem(409, "unsupported USB identity profile")
	}
	family := text(profile, "chip_family")
	q := a.record("bootrom")
	obs := object{"device": a.device, "mode": "bootrom", "profile": profile, "supported": candidate["supported"] == true, "preparable": candidate["preparable"] == true || candidate["can_prepare_from_image"] == true}
	var e error
	if q.Observation, e = flashDocument(obs, 8192); e != nil {
		return e
	}
	if _, e = j.s.registry.EEPROM(j.ctx, q); e != nil {
		return e
	}
	if e = a.event(j, object{"event": "phase", "phase": "preparing-loader"}); e != nil {
		return e
	}
	if e = a.check(j, false); e != nil {
		return e
	}
	materials, e := stationflash.LoadMaterials(j.s.config.Loaders)
	if e != nil {
		return e
	}
	path, budget, release, e := j.s.reserveWorkspace(j.ctx, 800<<20, 32<<20)
	if e != nil {
		return e
	}
	defer release()
	a.workspace = path
	root := j.s.flashRoot()
	// Slot identification and USB-only controller children must stay on
	// the parent's verified socket. A standalone read prepares the loader
	// reused by disk discovery, preview and the actual flash.
	preferUSB3 := family == "k3" && a.q.ParentTaskID == "" && j.s.flashFeatures(j.ctx)["k3_usb_speed"] && !j.s.useUSB2(a.device)
	m, e := materials.Stage(j.ctx, root, path, family, "identity", !preferUSB3, nil)
	if e != nil {
		return e
	}
	base := flashBinding(a.q.TargetID, q.Generation, "", a.device, profile)
	request := maps.Clone(base)
	request["mode"], request["workspace"], request["max_cache_bytes"], request["boot_materials"] = "partitions", path, budget, m
	check := func() error { return a.check(j, true) }
	execution, e := j.flashCall("nor-read-profile", request, time.Minute, check, nil)
	if e != nil {
		return e
	}
	if e = stationflash.ValidateLoader(j.ctx, root, path, profile, execution, m); e != nil {
		return e
	}
	ready := a.record("workspace")
	ready.Workspace = path
	if _, e = j.s.registry.EEPROM(j.ctx, ready); e != nil {
		return e
	}
	base["profile"], base["task_id"], base["attempt_id"] = execution, a.q.TaskID, a.q.TaskID
	// No disk inspection is needed to establish identity, at either speed.
	base["identity_only"] = family == "k3"
	if !preferUSB3 {
		base["skip_usb3"] = true
	}
	if family == "k1" {
		base["mode"] = "partitions"
	}
	// Identity preparation only transfers the small RAM loaders and waits for
	// re-enumeration. Do not hold the USB port for an image-write timeout.
	prepared, e := j.flashCall("prepare", base, 2*time.Minute, check, func(d object) error { return a.event(j, d) })
	if errors.Is(e, context.DeadlineExceeded) && confirmedCleanup(e) {
		return problem(504, "准备临时加载器超时，未读取板载身份。")
	}
	if e != nil {
		return e
	}
	return a.handoff(j, prepared, preferUSB3)
}

// The executor matches a relocated loader against the SPL serial. Require
// a fresh passive observation before the registry can bind the new port.
func (a *eepromAttempt) handoff(j *job, prepared object, preferUSB3 bool) error {
	observed, final, e := j.observedLoader(child(prepared, "final_device"))
	if e != nil {
		return e
	}
	if observed.Selector == a.q.Selector || !preferUSB3 && stationflash.PhysicalPort(final) != stationflash.PhysicalPort(a.device) {
		return problem(409, "准备后的 USB 连接已变化，请重新读取")
	}
	if e = a.check(j, true); e != nil {
		return e
	}
	m := object{"final_device": final, "usb_link_speed": observed.LinkSpeed}
	for _, k := range []string{"prepared", "final_checked", "final_identity", "write_result"} {
		if val, ok := prepared[k]; ok {
			m[k] = val
		}
	}
	q := a.record("handoff")
	q.Selector = observed.Selector
	if q.Result, e = flashDocument(m, 8192); e != nil {
		return e
	}
	receipt, e := j.s.registry.EEPROM(j.ctx, q)
	if e != nil {
		return e
	}
	if receipt.Generation == a.q.Generation || !taskID.MatchString(receipt.Generation) {
		j.s.registry.Fence()
		return stationtask.ErrRegistryLost
	}
	a.device, a.q.Generation, a.q.Selector = final, receipt.Generation, observed.Selector
	return a.check(j, false)
}
