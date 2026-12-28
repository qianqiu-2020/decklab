//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"

	"decklab/mcp-gateway/internal/serialdriver"
	"decklab/mcp-gateway/internal/stationboard"
	"decklab/mcp-gateway/internal/stationuart"
	"decklab/mcp-gateway/internal/strictjson"
)

const serialProvider = "serial-driver"

// The editor and the collector use the very same frame compiler. No board,
// port or executable can be supplied to this endpoint.
func previewSerialDriver(r request) (int, object, error) {
	if !r.owner {
		return 403, nil, problem(403, "请先登录工位管理账号")
	}
	m := r.data
	raw := text(m, "profile_json")
	slot, sOK := boundedInt(m["slot"], 0, 255)
	unit, uOK := boundedInt(m["unit"], 0, 255)
	_, hasSlot := m["slot"]
	_, hasUnit := m["unit"]
	action, hasAction := m["action_id"]
	reply, hasReply := m["reply_hex"]
	profileOnly := !hasSlot && !hasUnit && !hasAction && !hasReply
	if len(r.q) != 0 || !fieldsOnly(m, "profile_json", "slot", "unit", "action_id", "reply_hex", "actor", "client_id") ||
		len(raw) == 0 || len(raw) > 64<<10 || (!profileOnly && (!sOK || !uOK)) {
		return 400, nil, problem(400, "请提供不超过 64 KiB 的驱动文件，槽位和地址应在 0 至 255 之间")
	}
	decoded, err := strictjson.Decode([]byte(raw))
	profile, ok := decoded.(object)
	if err != nil || !ok {
		return 400, nil, problem(400, "无法读取驱动 JSON，请检查格式和重复字段")
	}
	p, err := serialdriver.Parse(profile)
	if err != nil {
		return 400, nil, problem(400, err.Error())
	}
	out := object{"profile": profile}
	// Import has no wiring. A valid template can have conflicting on/off
	// frames at slot zero. The editor verifies the actual binding separately.
	if profileOnly {
		return 200, out, nil
	}
	frames := make([]object, 0, len(p.Actions))
	if hasAction != hasReply {
		return 400, nil, problem(400, "请一起提供模拟动作和应答")
	}
	for _, a := range p.Actions {
		x, e := p.Prepare(a.ID, slot, unit)
		if e != nil {
			return 400, nil, problem(400, e.Error())
		}
		frames = append(frames, object{"id": a.ID, "send_hex": hex.EncodeToString(x.Send), "example_hex": hex.EncodeToString(x.Example())})
		if a.ID == action {
			raw, ok := reply.(string)
			data, e := hex.DecodeString(raw)
			if !ok || e != nil || len(data) > 256 {
				return 400, nil, problem(400, "模拟应答应为最多 256 字节的十六进制数据")
			}
			value, e := x.Match(data)
			out["matched"] = e == nil
			if e == nil && value != "" {
				out["reading"] = object{"value": value, "unit": a.Unit}
			}
		}
	}
	if hasAction && out["matched"] == nil {
		return 400, nil, problem(400, "请选择驱动中的动作")
	}
	out["frames"] = frames
	return 200, out, nil
}

func (r request) canUseSerialDriver(c *stationboard.Control) bool {
	return c != nil && c.Profile != nil && r.share == "" && r.connection == "" && r.temporary == nil &&
		!strings.HasPrefix(r.actor, "fleet/") && (r.owner || c.AllowAgent)
}

// The public revision binds the selected profile, slot and the identity of
// the current controller. Do not expose its path or transmit templates.
func serialRevision(c *stationboard.Control) string {
	id, ok := stationboard.DriverPortIdentity(c.Port)
	return fingerprint(fmt.Sprintf("%s/%t/%v", c.ProfileRevision, ok, id))
}

func (s *Station) serialProfiles(doc *object, serial string, r request, live bool) []object {
	b := s.managementBook(doc)
	if b == nil || serial == "" {
		return nil
	}
	var rows []object
	seen := map[*stationboard.Control]bool{}
	for _, c := range b.Routes[serial] {
		if seen[c] || !r.canUseSerialDriver(c) || s.controlPortExcluded(c.Port) {
			continue
		}
		seen[c] = true
		p := c.Profile
		actions := make([]object, 0, len(p.Actions))
		for _, item := range p.Actions {
			if !live && serialdriver.ValidCustomActionID(item.ID) {
				continue
			}
			actions = append(actions, object{"id": item.ID, "label": item.Label, "unit": item.Unit})
		}
		if len(actions) == 0 {
			continue
		}
		rows = append(rows, object{"id": p.ID, "name": p.Name, "version": p.Version, "actions": actions, "revision": serialRevision(c)})
	}
	slices.SortFunc(rows, func(a, b object) int { return strings.Compare(text(a, "id"), text(b, "id")) })
	return rows
}

func (s *Station) taskControlRoute(r request, serial, action string) (*hardwareRoute, error) {
	if action != "driver" {
		h, err := s.route(serial, r.actor, action)
		if err != nil {
			return nil, err
		}
		if h.provider != serialProvider {
			if rev, ok := r.data["wiring_revision"]; ok && rev != text(s.boardWiring(h.wiring, serial), "revision") {
				return nil, staleWiring()
			}
			return h, nil
		}
		return h.selectSerialDriver(r, action)
	}
	op := text(r.data, "driver_action")
	doc := s.wiring.Load()
	c := s.managedRoute(doc, serial, op)
	if !serialdriver.ValidCustomActionID(op) || c == nil || c.provider != serialProvider {
		return nil, problem(404, "本板未配置此驱动动作")
	}
	h := &hardwareRoute{action: action, serial: serial, wiring: doc, managed: c, provider: c.provider}
	return h.selectSerialDriver(r, op)
}

func (h *hardwareRoute) selectSerialDriver(r request, op string) (*hardwareRoute, error) {
	c := h.managed.config
	if !r.canUseSerialDriver(c) {
		return nil, problem(403, "本板未为当前调用方启用此串口驱动")
	}
	rev := serialRevision(c)
	if value, ok := r.data["wiring_revision"]; (ok || h.action == "driver") && value != rev {
		return nil, staleWiring()
	}
	h.managed.action, h.managed.revision = op, rev
	return h, nil
}

// runBus holds the same controller lock used for the built-in relays. The
// operation is journalled before the only write, even for a meter query.
func (h *hardwareRoute) runSerialDriver(ctx context.Context, issue checkControl, result object) error {
	m := h.managed
	c := m.config
	x, err := c.Profile.Prepare(m.action, c.Slot, c.Unit)
	if err != nil || m.revision != serialRevision(c) {
		return staleWiring()
	}
	req := c.Framing
	var ok bool
	req.Identity, ok = stationboard.DriverPortIdentity(c.Port)
	if !ok {
		return problem(409, "未找到驱动控制口，请检查接线")
	}
	port, err := stationuart.OpenDriverPort(req, c.Timeout)
	if err != nil {
		return problem(502, "无法独占驱动控制口，请检查端口、波特率和占用")
	}
	defer port.Close()
	if m.revision != serialRevision(c) {
		return staleWiring()
	}
	if err = issue(); err != nil {
		return err
	}
	value, err := x.Run(ctx, port)
	if err != nil || m.revision != serialRevision(c) {
		return stationboard.ErrUnknown
	}
	result["driver"], result["unit"] = c.Profile.ID, c.Unit
	if value != "" {
		for _, a := range c.Profile.Actions {
			if a.ID == m.action {
				result["reading"] = object{"value": value, "unit": a.Unit}
				break
			}
		}
	}
	return nil
}
