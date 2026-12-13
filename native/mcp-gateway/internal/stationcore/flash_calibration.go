//go:build decklab_registry_slice

package stationcore

import (
	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationtask"
	"time"
)

func (a *diskAttempt) usb2(s *Station) bool {
	return a.profile["chip_family"] == "k3" && a.profile["id"] == "auto-spacemit-gpt-v1" && len(child(a.profile, "bootrom_identity")) > 0 && stationflash.UseUSB2(a.device, s.config.K3USBSpeed, s.config.USB2Ports)
}
func (a *diskAttempt) tuning(s *Station) object {
	if a.profile["chip_family"] != "k3" || a.profile["id"] != "auto-spacemit-gpt-v1" {
		return nil
	}
	return s.tuning.Find(s.flashRoot(), a.device)
}

func (s *Station) startCalibration(r request) (int, object, error) {
	if r.actor != "web" || !r.owner || r.share != "" || r.connection != "" {
		return 403, nil, problem(403, "USB calibration requires the web owner")
	}
	m := r.data
	if !r.only("target_id", "target_generation", "system_storage", "measure_write", "action") {
		return 400, nil, problem(400, "unsupported calibration option")
	}
	for _, k := range []string{"kind", "connection_id", "execution_lease"} {
		if _, ok := m[k]; ok {
			return 400, nil, problem(400, "unsupported calibration option")
		}
	}
	action, storage := "measure", "auto"
	if _, ok := m["action"]; ok {
		action = text(m, "action")
	}
	if m["system_storage"] != nil && m["system_storage"] != "" {
		storage = text(m, "system_storage")
	}
	write, ok := m["measure_write"].(bool)
	if _, set := m["measure_write"]; set && !ok || action != "measure" && action != "forget" || !stationflash.CalibrationDisk(storage) {
		return 400, nil, problem(400, "invalid calibration action, disk or write mode")
	}
	forget := action == "forget"
	id := text(m, "request_id")
	if forget {
		id = "forget-" + randomID()
	}
	if !requestPattern.MatchString(id) {
		return 400, nil, problem(400, "calibration requires a request ID")
	}
	identity := object{"operation": "calibrate", "target_id": m["target_id"], "target_generation": m["target_generation"], "system_storage": storage, "measure_write": write}
	q := stationtask.FlashPrepare{Action: "calibrate-match", Actor: r.actor, RequestID: id, BindingRevision: 1, InputDigest: fingerprint(stationconfig.CompactASCII(identity))}
	old, e := s.registry.Prepare(r.ctx, q)
	if e != nil {
		return 0, nil, e
	}
	if old.TaskID != nil {
		return s.acceptedFlash(r, *old.TaskID)
	}
	a, e := s.newDiskAttempt(r, q)
	if e != nil {
		return 0, nil, e
	}
	if a.profile["chip_family"] != "k3" {
		return 409, nil, problem(409, "flash calibration requires a detected K3 USB target")
	}
	a.prefix = "calibrate-"
	a.q.Details, e = flashDocument(object{"system_storage": storage, "measure_write": write, "forget": forget}, 512)
	if e != nil {
		return 0, nil, e
	}
	if forget {
		a.settled = make(chan error, 1)
	}
	var configuration object
	status, reply, e := a.launch(s, r, func(j *job) error {
		value, measuring, err := a.calibrate(j, storage, write, forget)
		end := a.record("finish")
		if err == nil {
			configuration = value
			end.Result, err = flashDocument(object{"ok": true, "configuration": value}, 16<<10)
		}
		if err != nil && measuring && write {
			// A failed write measurement retains its workspace for manual recovery,
			// even if the child is known to have exited.
			err = &stationflash.Failure{Status: 502, Message: flashFailure(err), CleanupUnknown: true}
		}
		return a.finish(j, end, err)
	})
	if e != nil || !forget {
		return status, reply, e
	}
	select {
	case e = <-a.settled:
		if e != nil {
			return 0, nil, e
		}
		return 200, object{"ok": true, "configuration": configuration}, nil
	case <-r.ctx.Done():
		return status, reply, nil
	}
}

func (a *diskAttempt) calibrate(j *job, storage string, write, forget bool) (object, bool, error) {
	orig := a.device
	s := j.s
	if e := a.issue(j); e != nil {
		return nil, false, e
	}
	if forget {
		if e := a.check(j); e != nil {
			return nil, false, e
		}
		if e := s.discardTraining(orig); e != nil {
			return nil, false, e
		}
		config, e := s.tuning.Forget(s.flashRoot(), orig)
		return config, false, e
	}
	obs := object{}
	if len(child(a.profile, "bootrom_identity")) != 0 {
		if e := a.makeLoader(j, "nor"); e != nil {
			return nil, false, e
		}
		if e := a.events(j)(object{"event": "phase", "phase": "preparing-loader"}); e != nil {
			return nil, false, e
		}
		if e := a.prepareLoader(j); e != nil {
			return nil, false, e
		}
		if e := a.publishLoader(j, stationflash.K3RAM); e != nil {
			return nil, false, e
		}
	} else {
		row, e := s.getFlash(j.ctx, a.q.TargetID, &a.q.Generation)
		if e != nil {
			return nil, false, e
		}
		facts, e := s.inspectUSB(j.ctx, row, probeExpectation{board: a.q.Serial})
		if e != nil {
			return nil, false, e
		}
		if facts.strong != a.q.Serial {
			return nil, false, problem(409, "calibration board changed")
		}
		obs = facts.doc
		delete(obs, "inspection")
	}
	measure := a.record("measure")
	raw, e := flashDocument(obs, 64<<10)
	if e != nil {
		return nil, false, e
	}
	measure.Observation = raw
	if e = a.check(j); e != nil {
		return nil, false, e
	}
	if e = a.persist(j, measure); e != nil {
		return nil, false, e
	}
	payload := object{"version": 1, "device": a.device, "chip_family": "k3", "system_storage": storage, "measure_write": write}
	result, e := j.flashCall("calibrate", payload, 600*time.Second, func() error { return a.check(j) }, a.events(j))
	if e != nil {
		return nil, true, e
	}
	if e = a.check(j); e != nil {
		return nil, true, e
	}
	config, e := s.tuning.Record(s.flashRoot(), orig, a.q.Serial, storage, write, result)
	return config, true, e
}
