//go:build decklab_registry_slice

package stationcore

import (
	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationtask"
	"encoding/json"
	"time"
)

func (s *Station) startPriority(r request) (int, object, error) {
	m := r.data
	if r.connection != "" || r.share != "" || !r.owner && (r.actor == "web" || !r.flashMaintainer) {
		return 403, nil, problem(403, "修改优先启动介质需要目标板维护权限")
	}
	if !r.only("action", "id", "target_id", "target_generation", "expected", "value") || m["kind"] != nil || m["connection_id"] != nil || !requestPattern.MatchString(text(m, "request_id")) {
		return 400, nil, problem(400, "invalid boot priority request")
	}
	for _, k := range []string{"target_id", "target_generation", "id"} {
		if !taskID.MatchString(text(m, k)) {
			return 409, nil, problem(409, "请选择当前 USB 连接对应的存储读取任务")
		}
	}
	q := stationtask.FlashPrepare{Action: "priority-match", Actor: r.actor, RequestID: text(m, "request_id"), InputDigest: r.priorityDigest(), Maintainer: r.flashMaintainer, Expected: text(m, "expected"), Value: text(m, "value"), ParentTaskID: text(m, "id"), TargetID: text(m, "target_id"), Generation: text(m, "target_generation")}
	respond := func(code int, body object, e error) (int, object, error) {
		if e == nil {
			t, ok := body["task"].(*stationtask.TaskReceipt)
			var details map[string]json.RawMessage
			if !ok || t == nil || json.Unmarshal(t.Flash, &details) != nil || details["boot_priority_change"] == nil {
				return 503, object{"request_id": q.RequestID}, problem(503, "boot priority receipt unavailable; query the original request")
			}
			body["change"] = details["boot_priority_change"]
		}
		return code, body, e
	}
	old, e := s.registry.Prepare(r.ctx, q)
	if e != nil {
		return 0, nil, e
	}
	if old.TaskID != nil {
		return respond(s.acceptedFlash(r, *old.TaskID))
	}
	row, e := s.submittedFlash(r)
	if e != nil {
		return 0, nil, e
	}
	q.Serial = serialOf(row)
	doc, e := usbDoc(row)
	if e != nil {
		return 0, nil, e
	}
	obs, e := stationtask.ObserveUSB(doc)
	if e != nil {
		return 0, nil, e
	}
	if s.config.Flash == nil || q.Serial == "" || child(doc, "device")["usb_address"] == nil {
		return 409, nil, problem(409, "请先读取已核实板卡的 USB 存储")
	}
	q.TaskID, q.ClientID, q.Selector = randomID(), r.client, obs.Selector
	if q.Proof, e = r.proof(); e != nil {
		return 0, nil, e
	}
	a := &diskAttempt{q: q, prefix: "priority-", device: child(doc, "device")}
	return respond(a.launch(s, r, func(j *job) error {
		end := a.record("finish")
		result, err := a.setPriority(j, row)
		if err == nil {
			verified := object{}
			for _, k := range []string{"ok", "priority_source", "value", "verify_result", "effective", "changed"} {
				if v, ok := result[k]; ok {
					verified[k] = v
				}
			}
			end.Result, err = flashDocument(verified, 8192)
		}
		return a.finish(j, end, err)
	}))
}

// A prior inventory is a single-use precondition. The registry checks its
// actor, attachment and last observed value again in the dispatch transaction.
func (a *diskAttempt) setPriority(j *job, row flashRow) (object, error) {
	if e := a.check(j); e != nil {
		return nil, e
	}
	facts, e := j.s.inspectUSB(j.ctx, row, probeExpectation{board: a.q.Serial})
	if e != nil {
		return nil, e
	}
	d := facts.doc
	a.profile = child(d, "profile")
	if facts.strong != a.q.Serial || facts.selector != a.q.Selector || d["mode"] != "loader" || d["supported"] != true || a.profile["ram_loader_protocol"] != stationflash.K3RAM {
		return nil, problem(409, "优先启动介质修改需要确认此板卡的 K3 临时加载器")
	}
	obs := object{"device": a.device, "mode": "loader", "supported": true, "profile": object{"id": a.profile["id"], "chip_family": a.profile["chip_family"], "ram_loader_protocol": a.profile["ram_loader_protocol"]}, "identity": object{"serialno": child(d, "identity")["serialno"], "eeprom-serial": child(d, "identity")["eeprom-serial"]}}
	q := a.record("issue")
	if q.Observation, e = flashDocument(obs, 8192); e != nil {
		return nil, e
	}
	if e = a.check(j); e != nil {
		return nil, e
	}
	issued, e := j.s.registry.Prepare(j.ctx, q)
	if e != nil {
		return nil, e
	}
	if issued.Generation != a.q.Generation || issued.Expected != a.q.Expected || issued.Value != a.q.Value {
		j.s.registry.Fence()
		return nil, stationtask.ErrRegistryLost
	}
	sink := a.events(j)
	if e = sink(object{"event": "phase", "phase": "writing-boot-priority"}); e != nil {
		return nil, e
	}
	req := a.binding()
	req["boot_priority"] = object{"expected": issued.Expected, "value": issued.Value}
	return j.flashCall("boot-priority", req, time.Minute, func() error { return a.check(j) }, sink)
}
