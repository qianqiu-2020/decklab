//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"encoding/json"

	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationuart"
)

func (a *slotAttempt) state() object {
	state := object{"control": a.receipt}
	if a.ack {
		state["control_result"] = "acknowledged"
	} else if a.receipt["serial_written"] == true {
		state["control_result"] = "written"
	}
	return state
}
func (a *slotAttempt) record(j *job) error {
	a.noteControl()
	d, e := a.diagnosis()
	if e != nil {
		return e
	}
	state := a.state()
	state["diagnosis"] = d
	return j.change("update", state, "")
}
func (a *slotAttempt) run(j *job) (err error) {
	s, p := j.s, a.plan
	a.begin()
	if e := j.change("update", a.state(), ""); e != nil {
		return e
	}
	defer func() {
		if err == nil || a.completed || s.registry.Lost() {
			return
		}
		if child(a.evidence, "binding")["status"] == "requested" {
			a.evidence["binding"] = object{"status": "failed"}
		}
		if e := a.record(j); e != nil && s.registry.Lost() {
			err = e
			return
		}
		if !confirmedCleanup(err) {
			if e := j.change("retain", nil, ""); e != nil {
				err = e
			}
		} else if a.ack && a.reader == "" {
			// Only a finished reader or this explicit end of observation proves
			// that the controller's USB reservation can be released.
			var q stationtask.Transition
			q.TaskID, q.Event, q.Control = j.id, "update", true
			q.Progress, _ = json.Marshal(object{"phase": "slot-usb-observation-stopped", "done": 0, "total": 1})
			if _, e := s.registry.Change(context.WithoutCancel(j.ctx), q); e != nil && s.registry.Lost() {
				err = e
			}
		}
	}()
	if e := j.stage("recording-existing-usb-targets"); e != nil {
		return e
	}
	if e := p.check(s, j.r); e != nil {
		return e
	}
	list, e := s.scanFlash(j.ctx, true)
	if e != nil {
		return e
	}
	before := baseline(list)
	a.watch(s)
	check := func() error { return p.check(s, j.r) }
	event := func(k string) error {
		switch k {
		case "serial", "home-assistant":
			a.receipt["transport"] = k
		case "issue":
			if e := j.stage("sending-board-control"); e != nil {
				return e
			}
			if e := check(); e != nil {
				return e
			}
			if e := j.change("issue", nil, ""); e != nil {
				return e
			}
			a.issued = true
			return nil
		case "written":
			a.receipt["serial_written"] = true
		case "acknowledged":
			a.receipt["acknowledged"], a.ack = true, true
			if e := j.change("update", a.state(), "acknowledged"); e != nil {
				return e
			}
			return j.stage("board-controller-acknowledged")
		case "unknown":
			return j.change("update", nil, k)
		}
		return j.change("update", a.state(), "")
	}
	if _, e = p.route.dispatch(j.ctx, s, check, event); e != nil {
		return e
	}
	if !a.ack {
		return problem(502, "未收到控制器的下载模式确认，请核对原任务和板卡状态")
	}
	a.noteControl()
	if e = j.stage("checking-usb-identity"); e != nil {
		return e
	}
	if e = a.waitTarget(j, before); e != nil {
		return e
	}
	if a.pair {
		return a.pairConsole(j)
	}
	a.onEcho = func(v view) error {
		if !p.admission.AnyUART {
			return nil
		}
		_, e := j.downloadEvent(stationtask.ControlDownload{Action: "bind-uart", Connection: v.connection()})
		return e
	}
	a.stage = j.stage
	if e = a.read(j, "identify-usb-"+j.id, object{"parent": j.id, "generation": a.target.Generation}); e != nil {
		return e
	}
	if p.admission.Verify {
		return a.verify(j)
	}
	a.evidence["binding"] = object{"status": "requested"}
	if e = a.record(j); e != nil {
		return e
	}
	if e = a.bind(j); e != nil {
		return e
	}
	a.completed = true
	if p.origin != "" {
		save := p.slotSave
		save.serial = a.serial
		// A finished single slot no longer owns any holds. Do not bypass
		// reservations taken between the identity and settings commits.
		receipt := s.saveIdentified(j.r, save)
		raw, _ := json.Marshal(receipt)
		_, e = s.registry.Download(context.WithoutCancel(j.ctx), stationtask.ControlDownload{Action: "slot-binding", TaskID: j.id, Actor: "web", Serial: a.serial, Observation: raw})
		if e != nil && s.registry.Lost() {
			return e
		}
	}
	return nil
}

func (a *slotAttempt) bind(j *job) error {
	s, v, sn := j.s, a.echo, a.serial
	s.scan.Lock()
	defer s.scan.Unlock()
	if e := a.plan.check(s, j.r); e != nil {
		return e
	}
	if !v.live() || !s.current(v) || v.b != nil || v.byPort() || v.a.operation.Load() != nil || !v.a.write.TryLock() {
		return problem(409, "回显串口已变化，无法核对接线")
	}
	defer v.a.write.Unlock()
	if j.otherOnline(sn, true) {
		return problem(409, "该板已有另一个在线串口，未自动绑定")
	}
	q, e := s.registry.Directory(j.ctx, stationtask.DirectoryRequest{Action: "lookup", Serial: &sn})
	if e != nil {
		return e
	}
	info := object{}
	if rec := q.Record; rec != nil && rec.Board != nil {
		if json.Unmarshal(rec.Board.Info, &info) != nil || info == nil {
			return problem(409, "板卡档案无效")
		}
	}
	info["serial"] = sn
	if info["identity_status"] != "confirmed" || info["serial_source"] == nil {
		info["serial_source"], info["identity_status"] = "usb-link", "confirmed"
	}
	raw, e := json.Marshal(info)
	if e != nil {
		return e
	}
	s.mu.RLock()
	old := s.boards[sn]
	s.mu.RUnlock()
	ok := func() bool {
		return j.ctx.Err() == nil && !s.degrading() && s.current(v) && stationuart.Attached(s.config.Directory, v.a.port)
	}
	req := stationtask.IdentityRequest{Action: "bind-slot-control", Path: v.a.port.Key, Device: v.a.port.Device, Serial: sn, SlotTaskID: j.id, ConnectionID: &v.a.id, Info: raw, PortAlias: s.historyAlias(v.a.port.Key)}
	return s.installBoard(j.ctx, v, old, sn, text(info, "serial_source"), ok, func() (*stationtask.BoardRecord, error) {
		reply, e := s.registry.Bind(j.ctx, req, ok)
		return reply.Board, e
	})
}
