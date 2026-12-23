//go:build decklab_registry_slice

package stationcore

import (
	"crypto/sha256"
	"encoding/hex"
	"reflect"

	"decklab/mcp-gateway/internal/homeassistant"
	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationuart"
)

type slotPlan struct {
	slotSave
	route     hardwareRoute
	port      *attachment
	admission stationtask.SlotAdmission
	selected  view
}

func (p *slotPlan) console(s *Station, r request) error {
	v := p.selected
	if v.a == nil {
		return nil
	}
	if !v.live() || !s.current(v) || v.a.controllerReady() || !stationuart.Attached(s.config.Directory, v.a.port) {
		return problem(409, "待识别串口已变化，无法核对接线")
	}
	if owner := v.a.input.owner(); v.a.transfer.Load() != nil || owner != nil && !r.owns(owner) {
		return problem(423, "待识别串口正在使用，请结束后重试")
	}
	return nil
}

func (p *slotPlan) check(s *Station, r request) error {
	if e := r.ctx.Err(); e != nil {
		return e
	}
	if s.degrading() {
		return stationtask.ErrRegistryLost
	}
	if e := p.console(s, r); e != nil {
		return e
	}
	if s.wiring.Load() != p.route.wiring {
		return staleWiring()
	}
	cfg, e := stationconfig.Load(s.settingsPath())
	if e != nil || cfg.Revision != p.revision {
		return staleWiring()
	}
	if p.port != nil {
		found, e := s.matchingController(p.route.identity, p.route.key)
		if e != nil || found != p.port {
			return staleWiring()
		}
	}
	if sn := p.admission.PriorSerial; sn != "" && !p.admission.Verify {
		if v, e := s.selectView("", sn, ""); e == nil && v.live() {
			return problem(423, "该槽位的原板卡已上线或被占用")
		}
	}
	return nil
}
func (s *Station) slotConflict(r request, id string, e error) (object, error) {
	if id != "" {
		if _, access := s.readJob(r, id); access == nil {
			return object{"blocking_task_id": id}, e
		}
	}
	return nil, e
}

func networkSlot(w *wiring, scan *controlScan, key string, doc *object) (*slotPlan, error) {
	item := child(scan.inventory, key)
	if !haKey.MatchString(key) || text(child(item, "entities"), "enter-download") == "" {
		return nil, problem(409, "请选择支持下载模式的槽位")
	}
	existing := child(w.network, scan.origin, "slots", key)
	if existing == nil {
		existing = child(scan.legacy, key)
	}
	if stationtask.IsPortControlKey(text(existing, "serial")) {
		return nil, problem(409, "该槽位已绑定固定接口，请先解除接线")
	}
	target := homeassistant.Target{Origin: scan.origin, Key: key, Token: scan.token, Action: "enter-download", Entity: text(child(item, "entities"), "enter-download")}
	n := int(key[len(key)-1] - '0')
	p := &slotPlan{slotSave: slotSave{slotRef: slotRef{scan.origin, key}, revision: w.revision, inventory: item},
		route: hardwareRoute{action: target.Action, provider: haProvider, slot: n, name: text(item, "name"), network: target, wiring: doc}}
	p.admission = stationtask.SlotAdmission{Controller: p.route.name, PriorSerial: text(existing, "serial"), SlotNumber: n, SlotDigest: p.digest()}
	return p, nil
}

func (s *Station) startSlot(r request, cfg *stationconfig.Snapshot) (object, error) {
	m := r.data
	action, id := text(m, "action"), text(m, "request_id")
	anyUART := m["connection_id"] == nil && m["key"] == nil
	direct := action == "control-serial-slot"
	serial, verify := action == "identify-serial-slot" || direct, action == "verify-slot"
	connection := text(m, "connection_id")
	if !requestPattern.MatchString(id) || verify && !anyUART || !anyUART && (connection == "" || text(m, "key") == "") {
		return nil, problem(400, "请选择槽位和当前串口连接")
	}
	var input object
	var number int
	if serial {
		n, ok := boundedInt(m["slot"], 0, 3)
		fields := []string{"action", "actor", "client_id", "request_id", "revision", "controller_key", "controller_connection_id", "slot", "expected_serial"}
		if direct {
			fields = append(fields, "command", "port_connections")
			if !anyUART || m["command"] != "reset" && m["command"] != "enter-download" {
				return nil, problem(400, "请选择按槽位复位或进入下载模式")
			}
		} else {
			fields = append(fields, "key", "connection_id")
		}
		if !ok || !direct && anyUART || text(m, "controller_key") == "" || text(m, "controller_connection_id") == "" || !fieldsOnly(m, fields...) {
			return nil, problem(400, "请选择当前待识别串口和控制器槽位")
		}
		number = n
		input = r.operationInput()
		if !direct {
			input["kind"], input["serial"] = "identify", ""
		}
	} else {
		if !fieldsOnly(m, "action", "actor", "key", "scan", "slot", "revision", "request_id", "connection_id", "client_id") || text(m, "scan") == "" || text(m, "slot") == "" {
			return nil, problem(400, "槽位识别请求无效")
		}
		input = object{"action": action, "slot": m["slot"], "scan": m["scan"], "connection_id": m["connection_id"]}
	}
	digest, e := s.registry.Digest(r.ctx, input)
	if e != nil {
		return nil, e
	}
	prior := stationtask.Prior{Actor: r.actor, RequestID: id, InputDigest: digest}
	if old, e := s.registry.Match(r.ctx, prior); e != nil {
		return nil, e
	} else if old != nil {
		return s.readJob(r, *old)
	}
	if cfg.Revision != text(m, "revision") {
		return nil, staleWiring()
	}
	w, e := s.wiringSnapshot(cfg)
	if e != nil {
		return nil, e
	}
	live := s.wiring.Load()
	if live == nil || !reflect.DeepEqual(*live, w.hardware) {
		return nil, staleWiring()
	}
	var plan *slotPlan
	if serial {
		k := text(m, "controller_key")
		controller := w.controllers[k]
		if controller == nil || controller.id != m["controller_connection_id"] {
			return nil, staleWiring()
		}
		identity := controller.controller.identity
		prior, err := w.serialSlotOwner(k, identity, number)
		if err != nil {
			return nil, err
		}
		if (direct || prior != "" || m["expected_serial"] != nil) && m["expected_serial"] != prior {
			return nil, staleWiring()
		}
		plan = &slotPlan{slotSave: slotSave{revision: w.revision},
			route: hardwareRoute{provider: espProvider, action: "enter-download", identity: identity, key: k, slot: number, wiring: live},
			port:  controller, admission: stationtask.SlotAdmission{Provider: espProvider, Controller: identity, SlotNumber: number, SlotDigest: espDigest(identity, number)}}
		if direct {
			return s.startSerialSlotControl(r, plan, w, prior, digest)
		}
		if stationtask.IsPortControlKey(prior) {
			return nil, problem(409, "该槽位已绑定固定接口，不能按板卡识别")
		}
		plan.admission.PriorSerial = prior
	} else {
		scan, e := s.scans.get(text(m, "scan"), cfg.Revision)
		if e != nil {
			return nil, e
		}
		plan, e = networkSlot(w, scan, text(m, "slot"), live)
		if e != nil {
			return nil, e
		}
		p := &plan.admission
		p.Verify, p.AnyUART = verify, anyUART
		if verify && p.PriorSerial == "" {
			return nil, problem(409, "该槽位尚未绑定板卡，无法复位核对")
		}
	}
	if sn := plan.admission.PriorSerial; !verify && sn != "" && w.online(sn) {
		return s.slotConflict(r, s.registry.Occupant(r.ctx, sn), problem(423, "该槽位的原板卡在线或仍被任务占用"))
	}
	if anyUART {
		d := sha256.Sum256([]byte("slot-any-uart\x00" + id + "\x00" + digest))
		connection = hex.EncodeToString(d[:12])
	} else {
		v, e := r.target(s)
		if e != nil || v.b != nil || v.byPort() || !v.live() || v.connection() != connection || v.a == plan.port {
			return nil, staleWiring()
		}
		plan.selected = v
	}
	if e = plan.check(s, r); e != nil {
		return nil, e
	}
	capabilities := s.flashFeatures(r.ctx)
	if capabilities == nil {
		return nil, problem(409, "请安装支持板载身份读取的刷机执行器")
	}
	pair := !capabilities["eeprom_identity"]
	if (verify || serial && plan.admission.PriorSerial != "") && pair {
		return nil, problem(409, "复位核对需要能读取板载序列号的刷机执行器")
	}
	j := &job{r: r, s: s, kind: "hardware-enter-download", boardControl: &plan.route, target: plan.selected}
	a := &j.admission
	a.ConnectionID, a.Actor, a.ClientID, a.RequestID, a.Kind, a.InputDigest = connection, r.actor, r.client, id, j.kind, digest
	a.SlotControl = &plan.admission
	j.run = func(j *job) error { return (&slotAttempt{plan: plan, pair: pair}).run(j) }
	tid, e := j.launch()
	if e != nil {
		return s.slotConflict(r, stationtask.BlockingTask(e), e)
	}
	return s.readJob(r, tid)
}
