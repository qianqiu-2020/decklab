//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"errors"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/esphomeboard"
	"decklab/mcp-gateway/internal/homeassistant"
	"decklab/mcp-gateway/internal/stationuart"
)

type checkControl func() error
type controlEvent func(string) error

// A fallback is legal only before a control command can have been issued.
// A changed identity, a busy transport, or silence after a write are not
// proof that a second transport may safely repeat the action.
func (h *hardwareRoute) dispatch(ctx context.Context, s *Station, check checkControl, event controlEvent) (object, error) {
	if e := check(); e != nil {
		return nil, e
	}
	if h.managed != nil {
		return h.dispatchManaged(ctx, s, check, event)
	}
	if h.provider == espProvider {
		fallback, e := h.sendConsole(ctx, s, check, event)
		if !fallback || h.network.Origin == "" {
			return nil, e
		}
		if e = check(); e != nil {
			return nil, e
		}
		if e = event("home-assistant"); e != nil {
			return nil, e
		}
	}
	if h.network.Origin == "" {
		return nil, problem(404, "板控动作未配置")
	}
	t := h.network
	if t.Entity == "" {
		registry, e := readHA(ctx, t.Origin, t.Token)
		if e != nil {
			return nil, e
		}
		t.Entity = text(child(registry, t.Key), "power_key")
		if t.Entity == "" {
			t.Entity = text(child(registry, t.Key, "entities"), h.action)
		}
	}
	if !t.Valid() {
		return nil, problem(409, "该控制器不支持此动作，请重新检测接线")
	}
	if e := check(); e != nil {
		return nil, e
	}
	session, e := homeassistant.Prepare(ctx, t)
	if errors.Is(e, homeassistant.ErrState) {
		return nil, problem(409, "Home Assistant 控制实体不可用，请重新检测接线")
	}
	if e != nil {
		return nil, problem(502, "无法核实 Home Assistant 控制器，未发送命令")
	}
	if e = check(); e != nil {
		return nil, e
	}
	if e = event("issue"); e != nil {
		return nil, e
	}
	if e = session.Execute(ctx); e != nil {
		if err := event("unknown"); err != nil {
			return nil, err
		}
		return nil, problem(502, "Home Assistant 操作未获确认，请先核对原任务和设备")
	}
	if e = event("acknowledged"); e != nil {
		return nil, e
	}
	return nil, nil
}

// The capability view and dispatch must agree even when a controller is
// replaced without disconnecting any of the attached boards' consoles.
func (s *Station) controllerStatus(identity, key string) (*attachment, string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var found, atKey *attachment
	for _, a := range s.ports {
		if a.stopping.Load() {
			continue
		}
		if a.key() == key {
			atKey = a
		}
		if a.board == nil && a.controllerReady() && a.controller.identity == identity {
			if found != nil {
				return nil, "duplicate"
			}
			found = a
		}
	}
	switch {
	case found != nil:
		return found, "connected"
	case atKey == nil:
		return nil, "offline"
	case atKey.board == nil && atKey.controllerReady() && atKey.controller.identity != "":
		return nil, "replaced"
	default:
		return nil, "unverified"
	}
}
func (s *Station) matchingController(identity, key string) (*attachment, error) {
	a, state := s.controllerStatus(identity, key)
	switch state {
	case "duplicate":
		return nil, problem(409, "检测到重复的串口控制器身份，请核对 USB 接线")
	case "replaced":
		return nil, problem(409, "原 USB 口接入了另一块控制器，请核对槽位并重新绑定")
	case "unverified":
		return nil, problem(409, "原 USB 接线仍有设备，但控制器身份未核实")
	default:
		return a, nil
	}
}
func (h *hardwareRoute) sendConsole(ctx context.Context, s *Station, check checkControl, event controlEvent) (bool, error) {
	line, budget := esphomeboard.SerialCommand(h.action, h.slot)
	if line == "" {
		return false, problem(409, "串口控制器不支持该槽位或动作")
	}
	a, e := s.matchingController(h.identity, h.key)
	if e != nil {
		return false, e
	}
	if a == nil {
		return true, problem(503, "串口控制器未连接")
	}
	if !a.write.TryLock() {
		return false, problem(423, "控制器端口正在使用")
	}
	defer a.write.Unlock()
	verify := func(c context.Context) error {
		if e := c.Err(); e != nil {
			return e
		}
		if a.input.owner() != nil || a.operation.Load() != nil || a.transfer.Load() != nil {
			return problem(423, "控制器端口正在使用")
		}
		current, e := s.matchingController(h.identity, h.key)
		if e != nil {
			return e
		}
		if current != a || !stationuart.Attached(s.config.Directory, a.port) {
			return problem(409, "串口控制器身份已变化")
		}
		return check()
	}
	send := func(line string) (int64, error) {
		a.preventProbe()
		c, stop := context.WithTimeout(ctx, time.Second)
		defer stop()
		off := a.stream.cursor()
		n, err := a.device.Write(c, []byte(line+"\n"), stationuart.WriteGuards{BeforeOpen: verify, BeforeWrite: func(ctx context.Context, _ int) error { return verify(ctx) }})
		if err != nil || n != len(line)+1 {
			return off, problem(502, "串口写入结果未知，请核对原任务和设备")
		}
		return off, nil
	}
	if e = verify(ctx); e != nil {
		return false, e
	}
	off, e := send("status")
	if e != nil {
		return false, e
	}
	ok, e := a.awaitController(ctx, off, 1500*time.Millisecond, "", verify)
	if e != nil {
		return false, e
	}
	if !ok {
		return true, problem(503, "串口控制器未回复状态，未发送板卡控制命令")
	}
	if e = verify(ctx); e != nil {
		return false, e
	}
	if e = event("serial"); e != nil {
		return false, e
	}
	if e = event("issue"); e != nil {
		return false, e
	}
	off, e = send(line)
	if e != nil {
		return false, e
	}
	if e = event("written"); e != nil {
		return false, e
	}
	ok, e = a.awaitController(ctx, off, budget, line, verify)
	if e == nil && ok {
		e = event("acknowledged")
	}
	return false, e
}
func (a *attachment) awaitController(ctx context.Context, off int64, timeout time.Duration, command string, verify func(context.Context) error) (bool, error) {
	deadline := time.Now().Add(timeout)
	var tail string
	for {
		if e := verify(ctx); e != nil {
			return false, e
		}
		left := time.Until(deadline)
		if left <= 0 {
			return false, nil
		}
		page := a.stream.read(ctx, off, "page", 4096, min(left, 100*time.Millisecond))
		if page.Gap {
			return false, problem(409, "控制器输出不完整，请核对原任务")
		}
		off = page.End
		tail += string(page.Data)
		for {
			line, rest, ok := strings.Cut(tail, "\n")
			if !ok {
				break
			}
			tail = rest
			line = strings.TrimSuffix(line, "\r")
			if command == "" {
				if esphomeboard.StatusLine(line) {
					return true, nil
				}
				continue
			}
			if esphomeboard.Acknowledges(line, command) {
				return true, nil
			}
			if line == "err: power key busy" && strings.HasPrefix(command, "power ") {
				return false, problem(423, "esphome-power-key-busy")
			}
			if strings.HasPrefix(line, "err:") {
				return false, problem(502, "串口控制器未确认请求，请核对原任务")
			}
		}
		if len(tail) > 1024 {
			tail = "!"
		}
	}
}
