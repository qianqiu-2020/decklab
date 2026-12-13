//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"decklab/mcp-gateway/internal/stationlog"
	"decklab/mcp-gateway/internal/stationtask"
	"encoding/json"
	"strings"
	"time"
)

type slotAttempt struct {
	batch                  *identificationBatch
	plan                   *slotPlan
	pair                   bool
	receipt, evidence      object
	echo                   view
	target                 flashRow
	issued, ack, completed bool
	reader                 string
	serial, probed         string
	boot                   []slotBoot
	observe                func(flashRow)
	discard                func(flashRow) error
	onEcho                 func(view) error
	stage                  func(string) error
}

func slotPort(v view) object {
	return object{"connection_id": v.connection(), "by_path": v.a.port.Key, "dev": v.a.port.Device, "serial": v.serial()}
}
func (a *slotAttempt) begin() {
	h := a.plan.route
	mode := "identity"
	if a.plan.admission.Verify {
		mode = "verify"
	} else if a.pair {
		mode = "pair-only"
	}
	a.receipt = h.receipt()
	a.evidence = object{"version": 1, "mode": mode, "any_uart": a.plan.admission.AnyUART,
		"controller": object{"identity": text(a.receipt, "controller"), "provider": h.provider, "present": true},
		"executor":   object{"available": true, "eeprom_identity": !a.pair}}
	if a.plan.port != nil {
		obj := child(a.evidence, "controller")
		obj["key"], obj["connection_id"] = h.key, a.plan.port.id
	}
	if v := a.plan.selected; v.a != nil {
		u := slotPort(v)
		u["collecting"] = true
		a.evidence["uart"] = u
	}
}
func (a *slotAttempt) diagnosis() (json.RawMessage, error) {
	raw, e := flashDocument(a.evidence, 16<<10)
	if e != nil {
		return nil, e
	}
	return stationtask.SlotDiagnosis(raw)
}
func (a *slotAttempt) noteControl() {
	result := "not-sent"
	if a.ack {
		result = "acknowledged"
	} else if a.issued {
		result = "not-acknowledged"
	}
	if t := text(a.receipt, "transport"); t != "" {
		child(a.evidence, "controller")["transport"] = t
	}
	a.evidence["control"] = object{"result": result, "serial_written": a.receipt["serial_written"] == true}
}

type slotBoot struct {
	v             view
	cursor        int64
	start         time.Time
	marker, carry string
	elapsed       int64
}

func (a *slotAttempt) watch(s *Station) {
	rows, _ := s.views()
	now := time.Now()
	for _, v := range rows {
		if v.live() && !v.a.controllerReady() {
			a.boot = append(a.boot, slotBoot{v: v, cursor: v.a.stream.cursor(), start: now})
		}
	}
}
func (b *slotBoot) sample(ctx context.Context) bool {
	if b.marker != "" {
		return true
	}
	p := b.v.a.stream.read(ctx, b.cursor, "page", 8192, 0)
	if len(p.Data) > 0 {
		b.cursor = p.End
		if p.Gap {
			b.carry = ""
		}
		data := b.carry + string(p.Data)
		for _, line := range strings.Split(data, "\n") {
			if b.marker = stationlog.BootStage(strings.TrimSuffix(line, "\r")); b.marker != "" {
				break
			}
		}
		b.carry = data[strings.LastIndexByte(data, '\n')+1:]
		if len(b.carry) > 256 {
			b.carry = b.carry[len(b.carry)-256:]
		}
		if b.elapsed == 0 || b.marker != "" {
			b.elapsed = max(1, time.Since(b.start).Milliseconds())
		}
	}
	return b.elapsed > 0
}
func (a *slotAttempt) sample(ctx context.Context) {
	var marked, other []object
	for i := range a.boot {
		b := &a.boot[i]
		if !b.sample(ctx) {
			continue
		}
		m := slotPort(b.v)
		m["elapsed_ms"], m["marker"] = b.elapsed, b.marker
		if b.marker != "" {
			marked = append(marked, m)
		} else {
			other = append(other, m)
		}
	}
	rows := append([]object{}, marked...)
	rows = append(rows, other...)
	a.evidence["boot_output"] = rows[:min(len(rows), 8)]
}

type usbIdentity struct{ id, gen string }

func slotUSBKey(x flashRow) usbIdentity { return usbIdentity{x.ID, x.Generation} }
func baseline(rows []flashRow) map[usbIdentity]bool {
	m := make(map[usbIdentity]bool, len(rows))
	for _, r := range rows {
		m[slotUSBKey(r)] = true
	}
	return m
}
func slotUSB(row flashRow, early bool, rejected string) object {
	doc, _ := usbDoc(row)
	mode := text(doc, "mode")
	if mode != "bootrom" && mode != "loader" {
		mode = "unknown"
	}
	return object{"target_id": row.ID, "target_generation": row.Generation, "endpoint": text(doc, "endpoint"), "mode": mode, "serial": serialOf(row), "appeared_before_ack": early, "rejected": rejected}
}

// A loader already visible at acknowledgement may be transient firmware.
// Wait for that precise generation to settle. Never pick between two targets.
func (a *slotAttempt) waitTarget(j *job, before map[usbIdentity]bool) error {
	now := time.Now()
	end := now.Add(30 * time.Second)
	first := true
	var early *flashRow
	var rejected []object
	for {
		if e := a.plan.console(j.s, j.r); e != nil {
			return e
		}
		list, e := j.s.scanFlash(j.ctx, true)
		if e != nil {
			return e
		}
		a.sample(j.ctx)
		var rows []flashRow
		for _, v := range list {
			if !v.Present || before[slotUSBKey(v)] {
				continue
			}
			rows = append(rows, v)
			if a.observe != nil {
				a.observe(v)
			}
		}
		if first && len(rows) == 1 {
			early = &rows[0]
			now = time.Now()
		}
		first = false
		if early != nil && (len(rows) == 0 || len(rows) == 1 && slotUSBKey(rows[0]) != slotUSBKey(*early)) {
			if a.discard != nil {
				if e = a.discard(*early); e != nil {
					return e
				}
			}
			rejected = append(rejected, slotUSB(*early, true, "disappeared"))
			before[slotUSBKey(*early)] = true
			early = nil
		}
		trace := append([]object{}, rejected...)
		for _, r := range rows {
			if len(trace) < 4 {
				trace = append(trace, slotUSB(r, early != nil && slotUSBKey(*early) == slotUSBKey(r), ""))
			}
		}
		a.evidence["new_usb"] = trace
		if len(rows) > 1 {
			return problem(409, "同时出现多个下载设备，无法确认哪个属于该槽位")
		}
		if len(rows) == 1 && (early == nil || time.Since(now) >= 1500*time.Millisecond) {
			a.target = rows[0]
			return nil
		}
		if time.Now().After(end) {
			return problem(409, "控制器已确认请求，但未发现新的 USB 下载设备，请核对接线")
		}
		if e = waitUSB(j.ctx); e != nil {
			return e
		}
	}
}
