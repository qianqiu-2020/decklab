//go:build decklab_registry_slice

package stationcore

import (
	"decklab/mcp-gateway/internal/stationtask"
	"encoding/json"
	"time"
)

// Use the existing serial readers, starting a fresh nonce for each USB
// generation. A silent console is only acceptable for verification.
func (a *slotAttempt) linkedDevice(j *job, device object, selector string, allowROM bool) (object, error) {
	s := j.s
	if e := a.plan.console(s, j.r); e != nil {
		return nil, e
	}
	nonce := randomID()[:16]
	p := s.echo.begin(nonce)
	defer s.echo.cancel(p)
	devices, e := s.usbDevices(j.ctx, device, nonce)
	if e != nil {
		return nil, e
	}
	if len(devices) != 1 {
		return nil, problem(409, "无法核实当前 USB 下载设备的串口回显")
	}
	candidate := devices[0]
	obs, e := stationtask.ObserveUSB(candidate)
	if e != nil || obs.Selector != selector {
		return nil, problem(409, "USB 连接已变化，请重新读取")
	}
	if allowROM && obs.Mode == "bootrom" {
		a.evidence["loader"] = object{"mode": "bootrom", "prepared": false, "reason": "prepare-failed"}
		return candidate, nil
	}
	if !a.pair {
		if obs.Mode != "loader" {
			return nil, problem(409, "当前 USB 设备没有可读取 EEPROM 的下载加载器")
		}
		a.evidence["loader"] = object{"mode": "loader", "prepared": true}
	}
	evidence := object{"sent": false, "status": "not-sent", "consoles": []object{}}
	a.evidence["echo"] = evidence
	if candidate["link_sent"] != true {
		return nil, problem(409, "无法核实当前 USB 下载设备的串口回显")
	}
	evidence["sent"], evidence["status"] = true, "none"
	select {
	case <-j.ctx.Done():
		return nil, j.ctx.Err()
	case <-time.After(time.Second):
	}
	s.echo.mu.Lock()
	hits := make([]*attachment, 0, len(p.hits))
	for port := range p.hits {
		hits = append(hits, port)
	}
	s.echo.mu.Unlock()
	verify := a.plan.admission.Verify
	if len(hits) == 0 && verify {
		return candidate, nil
	}
	consoles := []object{}
	s.mu.RLock()
	for _, port := range hits[:min(len(hits), 8)] {
		v := view{port, port.board}
		consoles = append(consoles, slotPort(v))
		if len(hits) == 1 {
			a.echo = v
		}
	}
	s.mu.RUnlock()
	evidence["consoles"] = consoles
	if len(hits) != 1 {
		if len(hits) > 1 {
			evidence["status"] = "ambiguous"
		}
		return nil, problem(409, "未收到此 USB 设备的唯一串口回显，请核对接线")
	}
	v := a.echo
	eligible := v.b == nil
	if a.batch != nil {
		eligible = (eligible || v.serial() == a.plan.admission.PriorSerial) && !a.batch.consoles[v.connection()]
	} else if verify {
		eligible = v.serial() == a.plan.admission.PriorSerial
	}
	if a.plan.selected.a != nil && a.plan.selected.a != v.a || v.byPort() || v.a.controllerReady() || !s.current(v) || !v.live() || !eligible {
		evidence["status"] = "other"
		return nil, problem(409, "回显来自其他串口，未绑定")
	}
	if v.a.transfer.Load() != nil || v.a.operation.Load() != nil {
		return nil, problem(423, "回显串口正在使用")
	}
	if o := v.a.input.owner(); o != nil && !j.r.owns(o) {
		return nil, problem(423, "回显串口正在使用")
	}
	evidence["status"] = "unique"
	if a.onEcho != nil {
		if e = a.onEcho(v); e != nil {
			return nil, e
		}
	}
	if e = a.plan.console(s, j.r); e != nil {
		return nil, e
	}
	return candidate, nil
}
func (a *slotAttempt) observation(j *job, reader *eepromAttempt, sn string) (json.RawMessage, error) {
	id := object{"status": "not-read", "serial": sn, "source": "eeprom"}
	a.evidence["identity"] = id
	if sn == "" {
		id["status"] = "empty"
		return nil, problem(409, "板载序列号为空，请先由工位管理员初始化板卡身份")
	}
	if stationtask.SequenceSerial(sn) == "" {
		id["status"] = "placeholder"
		return nil, problem(409, "板载序列号是占位值，请先初始化板卡身份")
	}
	slot := a.plan.admission
	if a.probed != "" && a.probed != sn || (slot.Verify || slot.Provider == espProvider && slot.PriorSerial != "") && sn != slot.PriorSerial {
		id["status"] = "mismatch"
		return nil, problem(409, "最终下载连接的 EEPROM 身份不一致，未关联串口")
	}
	if a.echo.a != nil && !j.s.current(a.echo) {
		return nil, staleWiring()
	}
	result, e := j.s.registry.Directory(j.ctx, stationtask.DirectoryRequest{Action: "lookup", Serial: &sn})
	if e != nil {
		return nil, e
	}
	if result.Record != nil && result.Record.DetectedAt != nil {
		id["status"] = "conflict"
		return nil, problem(409, "该序列号与其他板卡冲突，未绑定串口")
	}
	id["status"] = "confirmed"
	a.serial = sn
	return flashDocument(object{"serial": sn, "connection_id": a.echo.connection(), "device": reader.device}, 8192)
}
func (a *slotAttempt) read(j *job, requestID string, input object) error {
	digest, e := j.s.registry.Digest(j.ctx, input)
	if e != nil {
		return e
	}
	q := stationtask.FlashPrepare{Actor: "web", TaskID: randomID(), Action: "accept", EEPROMOperation: "eeprom-read", ParentTaskID: j.id, RequestID: requestID, ClientID: j.r.client, InputDigest: digest}
	reader, e := j.s.beginEEPROM(j.ctx, a.target, q)
	if e != nil {
		return e
	}
	reader.slot = a
	accepted, e := flashAccepted(j.s.registry.EEPROM(j.ctx, reader.q))
	if e != nil {
		return e
	}
	if accepted.TaskID != q.TaskID || accepted.Replayed {
		return problem(409, "EEPROM reader is already active")
	}
	a.reader = q.TaskID
	if e = reader.run(j); e != nil {
		if a.evidence["identity"] == nil && child(a.evidence, "loader")["prepared"] == true && child(a.evidence, "echo")["status"] == "unique" {
			a.evidence["identity"] = object{"status": "unreadable"}
		}
		return e
	}
	reply, e := j.s.registry.Receipt(j.ctx, stationtask.ReceiptQuery{Actor: "web", TaskID: &q.TaskID})
	if e != nil {
		return e
	}
	task := reply.Task
	var result object
	if a.serial == "" || task == nil || task.State != "completed" || json.Unmarshal(task.Result, &result) != nil ||
		result["target_generation"] != reader.q.Generation || result["serial"] != a.serial {
		return problem(409, "未能核实下载设备的板载序列号")
	}
	return nil
}

func (a *slotAttempt) pairConsole(j *job) error {
	if e := j.stage("pairing-usb-uart"); e != nil {
		return e
	}
	doc, e := usbDoc(a.target)
	if e != nil {
		return e
	}
	obs, e := stationtask.ObserveUSB(doc)
	if e != nil {
		return e
	}
	if _, e = a.linkedDevice(j, child(doc, "device"), obs.Selector, false); e != nil {
		return e
	}
	a.evidence["identity"] = object{"status": "pending"}
	a.evidence["binding"] = object{"status": "requested"}
	raw, e := flashDocument(a.evidence, 16<<10)
	if e != nil {
		return e
	}
	pair := &stationtask.SlotPair{TargetID: a.target.ID, Generation: a.target.Generation, Selector: obs.Selector, Endpoint: text(doc, "endpoint"), Evidence: raw}
	if p := a.plan; p.inventory != nil {
		pair.Origin, pair.SlotKey, pair.SlotName, pair.SlotArea = p.origin, p.key, text(p.inventory, "name"), text(p.inventory, "area")
		entities := child(p.inventory, "entities")
		pair.Entities = &stationtask.SlotEntities{Reset: text(entities, "reset"), EnterDownload: text(entities, "enter-download")}
	}
	if e = j.stage("classifying-wiring"); e != nil {
		return e
	}
	v, s := a.echo, j.s
	s.scan.Lock()
	defer s.scan.Unlock()
	if !v.live() || !s.current(v) || v.a.operation.Load() != nil || !v.a.write.TryLock() {
		return staleWiring()
	}
	defer v.a.write.Unlock()
	if e = a.plan.check(s, j.r); e != nil {
		return e
	}
	_, e = s.registry.Identity(j.ctx, stationtask.IdentityRequest{Action: "pair-slot-control", Path: v.a.port.Key, Device: v.a.port.Device, ConnectionID: &v.a.id, SlotTaskID: j.id, Pair: pair})
	return e
}

func (a *slotAttempt) verify(j *job) error {
	a.evidence["binding"] = object{"status": "not-requested"}
	if e := a.record(j); e != nil {
		return e
	}
	s := j.s
	s.scan.Lock()
	defer s.scan.Unlock()
	if e := a.plan.check(s, j.r); e != nil {
		return e
	}
	req := stationtask.IdentityRequest{Action: "record-identification", Serial: a.serial, SlotTaskID: j.id, SourceEvent: "slot-verified"}
	if v := a.echo; v.a != nil {
		if !v.live() || !s.current(v) {
			return staleWiring()
		}
		req.ConnectionID, req.Path = &v.a.id, v.a.port.Key
	} else {
		doc, e := usbDoc(a.target)
		if e != nil {
			return e
		}
		req.Path = text(doc, "endpoint")
	}
	_, e := s.registry.Identity(j.ctx, req)
	return e
}
