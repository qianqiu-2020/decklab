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
		if stationtask.IsPortControlKey(serial) && len(b) == 0 {
			delete(boards, serial)
		}
		changed = true
	}
	return changed, nil
}

// Only fixed controller slots follow a deliberate change to port mode.
// Credentials, board-specific drivers and permission to operate as an
// agent stay with the original board. No route follows an implicit hint.
func switchWiring(hardware object, v view, q stationtask.SwitchRequest) (bool, error) {
	if q.Mode == "next" {
		return false, nil
	}
	if q.Mode != "port" {
		return removeBindings(hardware, v.controlKey())
	}
	from, to := v.serial(), portControlKey(q.PortID)
	changed := false
	if control := serialBinding(hardware, from); from != "" && control != nil {
		if child(hardware, "boards", to) != nil {
			return false, staleWiring()
		}
		delete(child(hardware, "boards", from), "control")
		control["allow_agent"] = false
		ensure(child(hardware, "boards"), to)["control"] = control
		changed = true
	}
	for origin := range child(hardware, "home_assistant") {
		slots := child(hardware, "home_assistant", origin, "slots")
		for key := range slots {
			entry := child(slots, key)
			if entry["suspended_on"] == v.a.port.Key {
				return false, problem(409, "接口仍有待核对的控制接线，请先在工位接线中解除")
			}
			if from != "" && entry["serial"] == from {
				if entry["suspended_on"] != nil {
					return false, staleWiring()
				}
				entry["serial"], entry["allow_agent"] = to, false
				changed = true
			}
		}
	}
	return changed, validateWiring(hardware)
}

func (s *Station) prepareSwitch(r request) (object, error) {
	maintainer := r.maintainerScope == "all" && caseAgent.MatchString(r.actor)
	if actor, has := r.data["actor"]; !(maintainer || r.actor == "web" && r.generation == 0) || has && actor != r.actor || r.connection != "" {
		return nil, problem(403, "准备换板需要主用户或全设备维护权限")
	}
	s.scan.Lock()
	defer s.scan.Unlock()
	v, err := r.target(s)
	stale := problem(409, "板卡身份或连接已变化，请重新打开")
	if err != nil || !v.live() || text(r.data, "serial") != v.serial() || text(r.data, "connection_id") != v.connection() {
		return nil, stale
	}
	a := v.a
	mode, change := r.data["management_mode"]
	q := stationtask.SwitchRequest{Action: "check", Actor: r.actor, Serial: v.serial(), Path: a.port.Key, Connection: a.id, Pending: randomID()}
	if change || v.byPort() {
		if !r.owner && !maintainer {
			return nil, problem(403, "更改接口管理模式需要主用户或全设备维护权限")
		}
		if text(r.data, "by_path") != a.port.Key || text(r.data, "key") != v.key() || a.controllerReady() || a.inspecting.Load() {
			return nil, stale
		}
		switch {
		case mode == "port" && !v.byPort():
			q.Mode, q.PortID = "port", randomID()
		case mode == "board" && v.byPort():
			q.Mode, q.PortID = "board", a.portID
		case !change && v.byPort():
			q.Mode, q.PortID = "next", a.portID
		default:
			return nil, problem(409, "管理模式已变化，请刷新后重试")
		}
	} else if v.b == nil {
		return nil, stale
	}
	busy := problem(423, "板卡还有操作进行中，请结束后再换板")
	if !a.write.TryLock() {
		return nil, busy
	}
	defer a.write.Unlock()
	if !a.remoteInput.TryLock() {
		return nil, busy
	}
	defer a.remoteInput.Unlock()
	if err := r.checkDesktopInput(a); err != nil {
		return nil, err
	}
	current := func() error {
		if s.degrading() {
			return stationtask.ErrRegistryLost
		}
		if r.ctx.Err() != nil || !s.current(v) || !stationuart.Attached(s.config.Directory, a.port) {
			return stale
		}
		if a.operation.Load() != nil || a.transfer.Load() != nil {
			return busy
		}
		if q.Mode != "" {
			if a.controllerReady() || a.inspecting.Load() {
				return stale
			}
			for _, h := range a.shells.all() {
				if h.alive() {
					return busy
				}
			}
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
	changed, e := switchWiring(hardware, v, q)
	if e != nil {
		return nil, e
	}
	if _, e = s.registry.Switch(r.ctx, q); e != nil {
		return nil, e
	}
	var b *board
	if v.b != nil {
		b, e = newBoard(v.b.lastRecord(), "")
		if e != nil {
			return nil, stale
		}
		b.record.Label = v.key()
	}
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
	if changed {
		s.wiring.Store(&hardware)
	}
	s.mu.Lock()
	if b != nil {
		b.record.LastSeen = result.Switched
		s.boards[v.serial()] = b
	}
	delete(s.prior.byPath, q.Path)
	s.mu.Unlock()
	portID, switched := "", result.Switched
	if q.Mode != "" {
		switched = 0 // mode changes never arm a timed login or probe
		if q.Mode != "board" {
			portID = q.PortID
		}
	}
	next, e := s.replaceAttachment(a, q.Pending, nil, switched, portID)
	if e != nil {
		return object{"code": "board-switch-disconnected", "old_serial": v.serial()}, e
	}
	reply := object{"device_key": next.key(), "serial": "", "old_serial": v.serial(), "connection_id": next.id}
	if q.Mode != "" {
		reply["management_mode"] = "board"
		if portID != "" {
			reply["management_mode"] = "port"
		}
		reply["by_path"] = next.port.Key
	}
	return reply, nil
}

// Caller holds the scan and UART write locks. readGeneration retains the
// descriptor, forwarding a read already in progress to the new attachment.
func (s *Station) replaceAttachment(a *attachment, id string, assigned *board, switched float64, portID string) (*attachment, error) {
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
	if portID != "" {
		local.probe, local.command, local.automatic = "manual", "", false
	}
	next := &attachment{echo: &s.echo, port: a.port, id: id, temporary: a.temporary, label: a.attachmentName(), settings: a.settings, device: a.device, stream: newWindow(s.config.Scrollback), started: epoch(), stop: make(chan struct{}), done: make(chan struct{}), newline: local.ending, board: assigned}
	next.portID, next.callout, next.written = portID, a.callout, a.written
	next.management = &s.management
	next.usbPath, next.usbInterface = a.usbPath, a.usbInterface
	next.conflict.Store(a.conflict.Load())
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
