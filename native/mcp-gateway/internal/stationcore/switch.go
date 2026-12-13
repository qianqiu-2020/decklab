//go:build decklab_registry_slice

package stationcore

import (
	"errors"
	"path/filepath"
	"reflect"
	"time"

	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationuart"
)

func autoDeadline(since float64, now time.Time) time.Time {
	elapsed := float64(now.UnixNano())/1e9 - since
	if elapsed < 0 || elapsed >= 900 {
		return time.Time{}
	}
	return now.Add(15*time.Minute - time.Duration(elapsed*1e9))
}

func wiringDocument(config *stationconfig.Snapshot) object {
	if _, ok := config.Documents["hardware"]; !ok {
		return object{}
	}
	return stationconfig.ObjectAt(config.Documents, "hardware")
}
func (s *Station) initializeWiring() {
	if cfg, e := stationconfig.Load(s.settingsPath()); e == nil {
		if doc := wiringDocument(cfg); doc != nil {
			s.wiring.Store(&doc)
		}
	}
}

// Unbind only the physical controller routes. The historical board and
// independent management credentials belong to the board, not this socket.
func removeBindings(doc object, serial string) (bool, error) {
	changed := false
	invalid := problem(409, "控制器接线配置无效")
	controllers, has := doc["home_assistant"]
	ha, ok := controllers.(object)
	if has && !ok {
		return false, invalid
	}
	for key := range ha {
		slots := stationconfig.ObjectAt(ha, key, "slots")
		if slots == nil {
			return false, invalid
		}
		for slot, entry := range slots {
			fields, ok := entry.(object)
			if !ok {
				return false, invalid
			}
			if fields["serial"] == serial {
				delete(slots, slot)
				changed = true
			}
		}
	}
	boards := stationconfig.ObjectAt(doc, "boards")
	if _, present := doc["boards"]; present && boards == nil {
		return false, invalid
	}
	if b := stationconfig.ObjectAt(boards, serial); stationconfig.ObjectAt(b, "control")["provider"] == "esphome-board" {
		delete(b, "control")
		changed = true
	}
	return changed, nil
}

func (s *Station) prepareSwitch(r request) (object, error) {
	if actor, has := r.data["actor"]; r.actor != "web" || has && actor != "web" || r.connection != "" || r.generation != 0 {
		return nil, problem(403, "只有主访问身份可以准备换板")
	}
	s.scan.Lock()
	defer s.scan.Unlock()
	v, err := r.target(s)
	stale := problem(409, "板卡身份或连接已变化，请重新打开")
	if err != nil || v.b == nil || !v.live() || text(r.data, "serial") != v.serial() || text(r.data, "connection_id") != v.connection() {
		return nil, stale
	}
	a := v.a
	busy := problem(423, "板卡还有操作进行中，请结束后再换板")
	if !a.write.TryLock() {
		return nil, busy
	}
	defer a.write.Unlock()
	current := func() error {
		if s.degrading() {
			return stationtask.ErrRegistryLost
		}
		if r.ctx.Err() != nil || !s.current(v) || !stationuart.Attached(s.config.Directory, a.port) {
			return stale
		}
		if a.operation.Load() != nil {
			return busy
		}
		if owner := a.input.owner(); owner != nil && !r.owns(owner) {
			return busy
		}
		return nil
	}
	if err = current(); err != nil {
		return nil, err
	}
	tx, err := stationconfig.Begin(s.settingsPath(), "")
	if errors.Is(err, stationowner.ErrBusy) {
		return nil, busy
	}
	if err != nil {
		return nil, problem(503, "控制器配置读取失败")
	}
	defer tx.Close()
	original := wiringDocument(tx.Snapshot)
	live := s.wiring.Load()
	if live == nil || original == nil || !reflect.DeepEqual(original, *live) {
		return nil, problem(409, "硬件配置另有待应用的更改，请先应用")
	}
	hardware := stationconfig.Clone(original)
	changed, e := removeBindings(hardware, v.serial())
	if e != nil {
		return nil, e
	}
	q := stationtask.SwitchRequest{Action: "check", Serial: v.serial(), Path: a.port.Key, Connection: a.id, Pending: randomID()}
	if _, e = s.registry.Switch(r.ctx, q); e != nil {
		return nil, e
	}
	b, e := newBoard(v.b.record, "")
	if e != nil {
		return nil, stale
	}
	b.record.Label = v.key()
	if changed {
		record := stationconfig.Clone(tx.Saved)
		stationconfig.ObjectAt(record, "documents")["hardware"] = hardware
		if e = tx.Commit(record, current); e != nil {
			if errors.Is(e, stationconfig.ErrRevision) {
				return nil, stale
			}
			return nil, e
		}
	}
	undo := func(cause error) error {
		if e := tx.Restore(); e != nil {
			s.wiring.Store(nil)
			return problem(503, "控制器接线恢复失败，请检查当前配置")
		}
		return cause
	}
	if e = current(); e != nil {
		return nil, undo(e)
	}
	q.Action = "apply"
	result, e := s.registry.Switch(r.ctx, q)
	if e != nil && !errors.Is(e, stationtask.ErrRegistryLost) {
		return nil, undo(e)
	}
	// No compensating write on an indeterminate commit. Retire the old
	// attachment so a delayed success can never direct input at its successor.
	if e != nil || result.Pending != q.Pending || result.Switched <= 0 {
		s.registry.Fence()
		a.halt()
		return object{"code": "board-switch-outcome-unknown"}, problem(503, "换板结果未确认，请刷新设备列表核对原板卡和接线")
	}
	b.record.LastSeen = result.Switched
	if changed {
		s.wiring.Store(&hardware)
	}
	s.mu.Lock()
	s.boards[v.serial()] = b
	delete(s.prior.byPath, q.Path)
	s.mu.Unlock()
	next, e := s.replaceAttachment(a, q.Pending, nil, result.Switched)
	if e != nil {
		return object{"code": "board-switch-disconnected", "old_serial": v.serial()}, e
	}
	return object{"device_key": next.key(), "serial": "", "old_serial": v.serial(), "connection_id": next.id}, nil
}

// Caller holds the scan and UART write locks. readGeneration retains the
// descriptor, forwarding a read already in progress to the new attachment.
func (s *Station) replaceAttachment(a *attachment, id string, assigned *board, switched float64) (*attachment, error) {
	a.dispatch.Lock()
	defer a.dispatch.Unlock()
	if a.stopping.Load() || !stationuart.Attached(s.config.Directory, a.port) {
		a.halt()
		return nil, problem(409, "换板已登记，串口已断开")
	}
	serial := ""
	if assigned != nil {
		serial = assigned.record.Serial
	}
	local := s.localProfile(serial, a.port.Key)
	next := &attachment{echo: &s.echo, port: a.port, id: id, temporary: a.temporary, label: a.attachmentName(), settings: a.settings, device: a.device, stream: newWindow(s.config.Scrollback), started: epoch(), stop: make(chan struct{}), done: make(chan struct{}), newline: local.ending, board: assigned}
	next.log.root = s.logs
	if assigned != nil {
		next.log.directory = assigned.archive
		next.probeEdited.Store(true)
	} else {
		next.armedUntil = autoDeadline(switched, time.Now())
		next.log.directory = filepath.Join("_unprovisioned", next.temporary, next.id)
	}
	next.screen = s.terminal.Screen("serial", 80, 24, s.config.Scrollback)
	next.profile.Store(&local)
	if assigned == nil {
		s.armProbe(next)
	}
	s.startCapture(next)
	a.successor = next
	a.halt()
	s.mu.Lock()
	if assigned != nil {
		s.boards[serial] = assigned
	}
	s.ports[a.port.Key] = next
	s.mu.Unlock()
	return next, nil
}
