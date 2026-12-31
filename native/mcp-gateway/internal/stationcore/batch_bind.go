//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"encoding/json"
	"errors"

	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationuart"
)

func (b *identificationBatch) bind(row *batchRow) error {
	if e := b.attach(row); e != nil {
		return e
	}
	r := row.receipt
	if (r.Status != "bound" && r.Status != "rotated") || r.Identity == nil {
		return nil
	}
	a := &row.attempt
	if r.SlotBinding != nil && r.SlotBinding.State == "pending-save" {
		if e := b.progress(row, "saving-batch-slot"); e != nil {
			return e
		}
		p := a.plan.slotSave
		p.taskID, p.serial = b.id, r.Identity.Serial
		if a.plan.admission.PriorSerial != p.serial {
			p.allow = &b.allow
		}
		saved := b.s.saveIdentified(b.r, p)
		delete(saved, "message")
		raw, _ := json.Marshal(saved)
		reply, e := b.step(stationtask.BatchRequest{Action: "slot-binding", Slot: row.slot, SlotSave: raw})
		if e != nil {
			return e
		}
		if reply.Receipt != nil {
			row.receipt = reply.Receipt
		}
		if saved["state"] == "saved" {
			cfg, e := stationconfig.Load(b.s.settingsPath())
			if e != nil || cfg.Revision != saved["revision"] {
				return staleWiring()
			}
			live := b.s.wiring.Load()
			for _, next := range b.rows {
				next.attempt.plan.revision = cfg.Revision
				next.attempt.plan.route.wiring = live
			}
		} else if saved["reason"] == "wiring-changed" {
			return staleWiring()
		}
	}
	a.evidence["binding"] = object{"status": "bound"}
	if raw, e := a.diagnosis(); e == nil {
		_, e = b.step(stationtask.BatchRequest{Action: "slot-diagnosis", Slot: row.slot, Diagnosis: raw})
		if e != nil && b.s.registry.Lost() {
			return e
		}
	}
	return nil
}

// A bind transaction can refuse one slot without invalidating the others.
// In that case discard staged logs and keep the original reader untouched.
var slotNotBound = errors.New("slot not bound")

func (b *identificationBatch) attach(row *batchRow) error {
	s, a := b.s, &row.attempt
	v := a.echo
	if v.a == nil || a.serial == "" {
		return problem(409, "未收到用于绑定串口的板卡身份")
	}
	s.scan.Lock()
	defer s.scan.Unlock()
	if e := b.check(); e != nil {
		return e
	}
	q := stationtask.BatchRequest{Action: "bind-slot", Actor: "web", TaskID: b.id, Slot: row.slot, Path: v.a.port.Key, Device: v.a.port.Device, PortAlias: s.historyAlias(v.a.port.Key), Pending: randomID(), LiveConsoles: []string{}}
	rows, _ := s.views()
	for _, other := range rows {
		if other.live() && stationuart.Attached(s.config.Directory, other.a.port) {
			q.LiveConsoles = append(q.LiveConsoles, other.connection())
		}
	}
	ready := func() bool {
		return s.current(v) && v.live() && !v.a.controllerReady() && stationuart.Attached(s.config.Directory, v.a.port)
	}
	if !ready() {
		out, e := b.step(q)
		if e != nil {
			return e
		}
		if out.Receipt == nil || out.Receipt.Identity != nil {
			return staleWiring()
		}
		row.receipt = out.Receipt
		return nil
	}
	if !v.a.write.TryLock() {
		return problem(423, "回显串口正在被使用")
	}
	defer v.a.write.Unlock()
	valid := func() bool {
		if !ready() || b.ctx.Err() != nil || s.degrading() || v.a.operation.Load() != nil || v.a.transfer.Load() != nil || s.wiring.Load() != a.plan.route.wiring {
			return false
		}
		owner := v.a.input.owner()
		return (owner == nil || b.r.owns(owner)) && b.r.checkDesktopInput(v.a) == nil
	}
	s.mu.RLock()
	old := s.boards[a.serial]
	s.mu.RUnlock()
	info := object{}
	if old != nil {
		if json.Unmarshal(old.record.Info, &info) != nil || info == nil {
			return problem(409, "板卡档案无效")
		}
	}
	info["serial"] = a.serial
	if info["identity_status"] != "confirmed" || text(info, "serial_source") == "" {
		info["identity_status"], info["serial_source"] = "confirmed", "eeprom"
	}
	q.Info, _ = json.Marshal(info)
	commit := func() (*stationtask.BoardRecord, error) {
		result, e := s.registry.Batch(b.ctx, q, valid)
		if e != nil {
			return nil, e
		}
		if result.Receipt == nil {
			return nil, stationtask.ErrRegistryLost
		}
		row.receipt = result.Receipt
		if row.receipt.Identity == nil {
			return nil, slotNotBound
		}
		if row.receipt.Identity.Serial != a.serial {
			return nil, stationtask.ErrRegistryLost
		}
		got, e := s.registry.Directory(context.WithoutCancel(b.ctx), stationtask.DirectoryRequest{Action: "lookup", Serial: &a.serial})
		if e != nil || got.Record == nil || got.Record.Board == nil {
			s.registry.Fence()
			return nil, stationtask.ErrRegistryLost
		}
		return got.Record.Board, nil
	}
	if v.b == nil {
		e := s.installBoard(b.ctx, v, old, a.serial, text(info, "serial_source"), valid, commit)
		if errors.Is(e, slotNotBound) {
			return nil
		}
		if e == nil {
			s.mu.RLock()
			a.echo = view{v.a, v.a.board}
			s.mu.RUnlock()
		}
		return e
	}
	record, e := commit()
	if errors.Is(e, slotNotBound) {
		return nil
	}
	if e != nil {
		return e
	}
	if row.receipt.Status == "bound" && v.serial() == a.serial {
		return nil
	}
	if row.receipt.Status != "rotated" || row.receipt.Identity.ConnectionID != q.Pending {
		s.registry.Fence()
		return stationtask.ErrRegistryLost
	}
	// Leave previous bytes with the old board. The existing reader hands its
	// descriptor to one new generation without reopening or changing termios.
	previous, e := newBoard(v.b.lastRecord(), "")
	if e != nil {
		return e
	}
	previous.record.LastSeen, previous.record.Label = epoch(), v.key()
	path := ""
	if old != nil {
		path = old.rememberedADB()
	}
	board, e := newBoard(*record, path)
	if e != nil {
		return e
	}
	s.mu.Lock()
	s.boards[v.serial()] = previous
	delete(s.prior.byPath, q.Path)
	s.mu.Unlock()
	next, e := s.replaceAttachment(v.a, q.Pending, board, 0, "")
	if e != nil {
		return e
	}
	a.echo = view{next, board}
	return nil
}
