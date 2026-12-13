//go:build decklab_registry_slice

package stationcore

import (
	"encoding/json"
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
	m, e := materials.Stage(j.ctx, root, path, family, "identity", true, nil)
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
	base["profile"], base["task_id"], base["attempt_id"], base["skip_usb3"], base["identity_only"] = execution, a.q.TaskID, a.q.TaskID, true, family == "k3"
	if family == "k1" {
		base["mode"] = "partitions"
	}
	prepared, e := j.flashCall("prepare", base, time.Hour, check, func(d object) error { return a.event(j, d) })
	if e != nil {
		return e
	}
	return a.handoff(j, prepared)
}

// A physical port is necessary but insufficient. Require a fresh USB
// enumeration, an unambiguous passive scan and the registry's loader proof.
func (a *eepromAttempt) handoff(j *job, prepared object) error {
	changed := problem(409, "准备后的 USB 连接已变化，请重新读取")
	obs, e := stationtask.ObserveUSB(object{"device": prepared["final_device"], "mode": "loader"})
	if e != nil || obs.Selector == a.q.Selector {
		return changed
	}
	var final object
	if json.Unmarshal([]byte(obs.Selector), &final) != nil || stationflash.PhysicalPort(final) != stationflash.PhysicalPort(a.device) {
		return changed
	}
	list, e := j.s.usbDevices(j.ctx, nil, "")
	if e != nil {
		return e
	}
	matched := false
	for _, c := range list {
		v, e := stationtask.ObserveUSB(c)
		if e != nil {
			return changed
		}
		if stationflash.PhysicalPort(child(c, "device")) == stationflash.PhysicalPort(final) {
			if matched || v.Selector != obs.Selector {
				return changed
			}
			matched = true
		}
	}
	if !matched {
		return changed
	}
	if e = a.check(j, true); e != nil {
		return e
	}
	m := object{"final_device": final}
	for _, k := range []string{"prepared", "final_checked", "final_identity", "write_result"} {
		if val, ok := prepared[k]; ok {
			m[k] = val
		}
	}
	q := a.record("handoff")
	q.Selector = obs.Selector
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
	a.device, a.q.Generation, a.q.Selector = final, receipt.Generation, obs.Selector
	return a.check(j, false)
}
