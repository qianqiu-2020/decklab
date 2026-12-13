//go:build decklab_registry_slice

package stationcore

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"decklab/mcp-gateway/internal/stationtask"
)

// Keep the two passes separate. No serial identity is installed until all
// readers have finished and duplicate serials in this batch are known.
func (b *identificationBatch) identify() error {
	for _, row := range b.rows {
		if e := b.check(); e != nil {
			return e
		}
		if e := b.progress(row, "preparing-batch-slot"); e != nil {
			return e
		}
		out, e := b.step(stationtask.BatchRequest{Action: "prepare-slot", Slot: row.slot})
		if e != nil {
			return e
		}
		if out.Proceed == nil {
			return problem(409, "批次未确认该槽位的准备状态")
		}
		if *out.Proceed {
			out, e = b.probe(row)
			if e != nil {
				return e
			}
		}
		if out.Receipt == nil {
			return problem(409, "未读取到槽位结果")
		}
		row.receipt = out.Receipt
		b.done++
	}
	if e := b.progress(nil, "committing-batch"); e != nil {
		return e
	}
	committed, e := b.step(stationtask.BatchRequest{Action: "commit"})
	if e != nil {
		return e
	}
	for _, row := range b.rows {
		r := row.receipt
		if r.Status != "probed" {
			continue
		}
		if slices.Contains(committed.Conflicts, r.Serial) {
			r.Status = "conflict"
			continue
		}
		if e := b.check(); e != nil {
			return e
		}
		if e := b.progress(row, "binding-batch-slot"); e != nil {
			return e
		}
		if e := b.bind(row); e != nil {
			return e
		}
	}
	if b.restoreOS {
		return b.restore()
	}
	return nil
}

func (b *identificationBatch) probe(row *batchRow) (stationtask.BatchReply, error) {
	a := &row.attempt
	a.begin()
	a.stage = func(phase string) error { return b.progress(row, phase) }
	a.observe = func(v flashRow) { b.seen[slotUSBKey(v)] = true }
	a.discard = func(v flashRow) error {
		_, e := b.step(stationtask.BatchRequest{Action: "discard-candidate", Slot: row.slot, TargetID: v.ID, Generation: v.Generation})
		return e
	}
	empty := stationtask.BatchReply{}
	e := b.readSlot(row)
	a.noteControl()
	if b.ctx.Err() != nil {
		return empty, b.ctx.Err()
	}
	if b.s.registry.Lost() || errors.Is(e, stationtask.ErrRegistryLost) {
		return empty, stationtask.ErrRegistryLost
	}
	if a.issued && !a.ack || !b.clean {
		if e == nil {
			e = problem(502, "控制结果未知，批量识别已停止")
		}
		return empty, e
	}
	// A late USB enumeration from an earlier reset is not evidence for a
	// different slot. Keep the boot and echo console generations as well.
	for _, port := range a.boot {
		if port.marker != "" {
			b.consoles[port.v.connection()] = true
		}
	}
	if a.echo.a != nil && child(a.evidence, "echo")["status"] == "unique" {
		b.consoles[a.echo.connection()] = true
	}
	q := stationtask.BatchRequest{Action: "finish-slot", Slot: row.slot, Status: "probed"}
	if e != nil {
		q.Status = "failed"
		q.Error = batchMessage(e, a.plan.route.network.Token)
		a.evidence["error"] = q.Error
		switch {
		case !a.issued:
			q.Code = "control-not-sent"
		case a.target.ID == "":
			q.Code = "no-new-usb"
		case child(a.evidence, "loader")["prepared"] != true:
			q.Code = "loader-unavailable"
		case child(a.evidence, "echo")["status"] != "unique":
			q.Code = "uart-not-wired"
		default:
			q.Code = "eeprom-i2c-failure"
		}
	}
	if diagnosis, err := a.diagnosis(); err == nil {
		q.Diagnosis = diagnosis
		if e != nil {
			var v object
			if json.Unmarshal(diagnosis, &v) == nil {
				switch code := text(v, "code"); code {
				case "", "unknown", "ok", "ready", "ready-pair-only":
				default:
					q.Code = code
				}
			}
		}
	}
	if e := b.progress(row, "finishing-batch-slot"); e != nil {
		return empty, e
	}
	return b.step(q)
}

func (b *identificationBatch) readSlot(row *batchRow) error {
	a := &row.attempt
	p := a.plan
	list, e := b.s.scanFlash(b.ctx, true)
	if e != nil {
		return e
	}
	before := baseline(list)
	maps.Copy(before, b.seen)
	a.watch(b.s)
	a.receipt["transport"] = "home-assistant"
	event := func(kind string) error {
		q := stationtask.BatchRequest{Action: "controller", Slot: row.slot}
		switch kind {
		case "issue":
			if e := b.check(); e != nil {
				return e
			}
			q.Result = "issued"
			if _, e := b.step(q); e != nil {
				return e
			}
			a.issued, b.clean = true, false
			return b.progress(row, "sending-board-control")
		case "acknowledged":
			q.Result = kind
			if _, e := b.step(q); e != nil {
				return e
			}
			a.ack, b.clean = true, true
			return b.progress(row, "board-controller-acknowledged")
		}
		return nil
	}
	if _, e := p.route.dispatch(b.ctx, b.s, b.check, event); e != nil {
		return e
	}
	if !a.ack {
		return problem(502, "未收到控制器的下载模式确认，批量识别已停止")
	}
	if e := b.progress(row, "checking-usb-identity"); e != nil {
		return e
	}
	// Devices already present when the controller acknowledged the command
	// might have been triggered by another slot. Ignore them for this probe.
	listed, e := b.s.scanFlash(b.ctx, true)
	if e != nil {
		return e
	}
	for _, v := range listed {
		key := slotUSBKey(v)
		if v.Present && !before[key] {
			if e := a.discard(v); e != nil {
				return e
			}
			before[key], b.seen[key] = true, true
		}
	}
	if e := a.waitTarget(b.job, before); e != nil {
		return e
	}
	if e := b.check(); e != nil {
		return e
	}
	id := fmt.Sprintf("identify-usb-%s-slot%d", b.id, row.slot)
	e = a.read(b.job, id, object{"parent": b.id, "slot": row.slot, "generation": a.target.Generation})
	b.clean = confirmedCleanup(e)
	return e
}
