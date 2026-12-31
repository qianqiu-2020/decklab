//go:build decklab_registry_slice

package stationcore

import (
	"maps"
	"runtime"
	"slices"
	"strings"

	"decklab/mcp-gateway/internal/esphomeboard"
	"decklab/mcp-gateway/internal/homeassistant"
	"decklab/mcp-gateway/internal/serialdriver"
	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationtask"
)

const haProvider = "home-assistant"

var hardwareActions = []string{"reset", "enter-download", "wake", "power-on", "power-off", "flash"}

func hardwareKind(kind string) bool {
	return kind == "hardware-driver" || strings.HasPrefix(kind, "hardware-") && slices.Contains(hardwareActions, kind[9:])
}

type hardwareRoute struct {
	managed                                       *managedControl
	provider, action, serial, identity, key, name string
	slot                                          int
	network                                       homeassistant.Target
	wiring                                        *object
}

func (h hardwareRoute) providers() []string {
	if h.provider == espProvider && h.network.Origin != "" {
		return []string{espProvider, haProvider}
	}
	return []string{h.provider}
}
func (s *Station) boardControls(serial, actor string) []hardwareRoute {
	doc := s.wiring.Load()
	if doc == nil || serial == "" {
		return nil
	}
	esp := serialBinding(*doc, serial)
	slot, serialOK := boundedInt(esp["slot"], 0, 3)
	network := child(*doc, "home_assistant")
	origin, key, binding := activeSlot(network, serial)
	var routes []hardwareRoute
	for _, action := range hardwareActions {
		h := hardwareRoute{action: action, serial: serial, wiring: doc}
		if m := s.managedRoute(doc, serial, action); m != nil {
			if actor == "web" || m.allowAgent {
				h.provider, h.managed = m.provider, m
				routes = append(routes, h)
			}
			continue
		}
		if serialOK && esphomeboard.Supports(action, slot) {
			if actor != "web" && esp["allow_agent"] != true {
				continue
			}
			h.provider, h.slot, h.identity, h.key = espProvider, slot, text(esp, "controller_identity"), text(esp, "controller_key")
		}
		if binding != nil && (actor == "web" || binding["allow_agent"] == true) {
			entity := text(child(binding, "entities"), action)
			if entity != "" || h.provider == espProvider && slot == 0 && strings.HasSuffix(key, "/0") && action != "reset" && action != "enter-download" {
				h.network = homeassistant.Target{Origin: origin, Token: haToken(child(network, origin), controllerPart(key)), Key: key, Action: action, Entity: entity}
				if h.provider == "" {
					h.provider, h.name, h.slot = haProvider, text(binding, "name"), int(key[len(key)-1]-'0')
				}
			}
		}
		if h.provider != "" {
			routes = append(routes, h)
		}
	}
	return routes
}
func (s *Station) boardWiring(doc *object, serial string) object {
	if doc == nil || serial == "" {
		return nil
	}
	provider := serialBinding(*doc, serial)
	network := child(*doc, "home_assistant")
	url, key, b := activeSlot(network, serial)
	if provider != nil {
		var spec any = provider
		if b != nil {
			spec = []any{provider, []any{url, key, b}}
		}
		name := s.controllerName(text(provider, "controller_identity"), "USB 串口控制器")
		return object{"name": name, "number": provider["slot"], "revision": fingerprint(stationconfig.ASCIIJSON(spec))}
	}
	if b == nil {
		if src, ok := savedRefs(network)[serial]; ok {
			url, key = src.origin, src.key
			b = child(network, url, "slots", key)
		}
	}
	if b == nil {
		return nil
	}
	return object{"name": b["name"], "number": int(key[len(key)-1] - '0'), "revision": fingerprint(stationconfig.ASCIIJSON([]any{url, key, b}))}
}
func (s *Station) hardware(r request, v view) (object, error) {
	actions, providers, routes := []string{}, object{}, object{}
	doc := s.wiring.Load()
	for _, h := range s.boardControls(v.controlKey(), r.actor) {
		if h.provider == serialProvider && !r.canUseSerialDriver(h.managed.config) {
			continue
		}
		actions = append(actions, h.action)
		providers[h.action] = h.provider
		routes[h.action] = h.providers()
	}
	if s.wiring.Load() != doc {
		return nil, staleWiring()
	}
	wiring := s.boardWiring(doc, v.controlKey())
	if doc != nil && wiring != nil {
		if binding := serialBinding(*doc, v.controlKey()); binding != nil {
			_, wiring["controller_state"] = s.controllerStatus(text(binding, "controller_identity"), text(binding, "controller_key"))
		}
	}
	out := object{"actions": actions, "supported": true, "adapter": hardwareAdapter(runtime.GOOS), "providers": providers, "routes": routes, "wiring": wiring}
	if profiles := s.serialProfiles(doc, v.serial(), r, v.live()); len(profiles) > 0 {
		out["serial_drivers"] = profiles
	}
	// Advertising the option does not enumerate USB or claim the console.
	out["controlled_download_supported"] = s.canResolveDownload(r, v, text(providers, "enter-download"), text(wiring, "controller_state"))
	s.managementCapabilities(v.serial(), out)
	if doc != nil && r.actor == "web" && v.live() {
		network := child(*doc, "home_assistant")
		handoff := false
		for u := range network {
			slots := child(network, u, "slots")
			for k := range slots {
				if child(slots, k)["suspended_on"] == v.a.port.Key {
					handoff = true
				}
			}
		}
		out["slot_handoff"] = handoff
	}
	if !s.current(v) || s.wiring.Load() != doc {
		return nil, staleWiring()
	}
	return s.caseHardware(r, v, out)
}

// The caller checks for an authorized enter-download route in the same
// wiring snapshot. A control-only request also works without a flash executor.
func (s *Station) canResolveDownload(r request, v view, provider, controllerState string) bool {
	// A conflicting controller also blocks the network fallback. Keep
	// unrelated providers and manual USB flashing independent of it.
	if provider == "" || provider == espProvider && controllerState != "connected" && controllerState != "offline" {
		return false
	}
	return v.live() && v.b != nil && s.config.Flash != nil && r.connection == "" && r.share == "" &&
		(r.actor == "web" || r.flashMaintainer)
}

func (s *Station) route(serial, actor, action string) (*hardwareRoute, error) {
	for _, h := range s.boardControls(serial, actor) {
		if h.action == action {
			return &h, nil
		}
	}
	if actor != "web" {
		for _, h := range s.boardControls(serial, "web") {
			if h.action == action {
				return nil, problem(403, "this hardware action is not enabled for agents")
			}
		}
	}
	return nil, problem(404, "hardware action is not configured for this board")
}

func (r request) checkControlInput(v view) error {
	if v.a == nil {
		return nil
	}
	if err := r.checkDesktopInput(v.a); err != nil {
		return err
	}
	if v.a.transfer.Load() != nil {
		return problem(423, "file transfer in progress")
	}
	if o := v.a.input.owner(); o != nil && !r.owns(o) {
		// Older flashing pages use this response to offer an explicit handoff.
		return problem(423, "board input is owned by another client")
	}
	return nil
}

func (s *Station) submitHardware(r request) (object, error) {
	m := r.data
	kind, id := text(m, "kind"), text(m, "request_id")
	if kind == "hardware-driver" {
		if !r.only("wiring_revision", "driver_action") || !serialdriver.ValidCustomActionID(text(m, "driver_action")) || id == "" ||
			text(m, "serial") == "" || text(m, "connection_id") == "" || text(m, "wiring_revision") == "" {
			return nil, problem(400, "驱动动作需要原设备、连接、接线版本、动作标识及请求编号")
		}
	} else if !r.only("wiring_revision", "resolve_flash_target") {
		return nil, problem(400, "hardware task accepts only a configured action and target")
	}
	if value, ok := m["resolve_flash_target"]; ok && value != false {
		if value != true || kind != "hardware-enter-download" {
			return nil, problem(400, "刷机目标检测仅适用于进入下载模式")
		}
		if r.connection != "" {
			return nil, problem(403, "刷机目标查询需要已登记板卡范围的授权")
		}
	}
	if _, ok := m["request_id"]; !ok {
		id = randomID()
		m["request_id"] = id
	}
	if !requestPattern.MatchString(id) {
		return nil, problem(400, "invalid request ID")
	}
	digest, e := s.registry.Digest(r.ctx, r.operationInput())
	if e != nil {
		return nil, e
	}
	match := stationtask.Prior{Actor: r.actor, RequestID: id, InputDigest: digest}
	if kind == "hardware-enter-download" {
		match.Kind = kind
	}
	prior, e := s.registry.Match(r.ctx, match)
	if e != nil {
		return nil, e
	}
	if prior != nil {
		return s.readJob(r, *prior)
	}
	v, e := r.target(s)
	if e != nil {
		return nil, e
	}
	if v.b == nil && !v.byPort() || m["connection_id"] != v.connection() || m["serial"] != nil && m["serial"] != v.serial() || !s.current(v) {
		return nil, staleWiring()
	}
	h, e := s.taskControlRoute(r, v.controlKey(), strings.TrimPrefix(kind, "hardware-"))
	if e != nil {
		return nil, e
	}
	if h.provider == serialProvider && (v.b == nil || v.byPort() || kind == "hardware-driver" && !v.live()) {
		return nil, staleWiring()
	}
	if e := r.checkControlInput(v); e != nil {
		return nil, e
	}
	j := &job{r: r, s: s, kind: kind, boardControl: h, target: v, run: (*job).runHardware}
	a := &j.admission
	a.Serial, a.ConnectionID, a.Actor, a.ClientID, a.RequestID, a.Kind, a.InputDigest = v.serial(), v.connection(), r.actor, r.client, id, kind, digest
	a.Offline = !v.live()
	a.Port = v.portTarget()
	if m["resolve_flash_target"] == true {
		if !v.live() || v.byPort() || s.config.Flash == nil {
			return nil, problem(409, "进入下载模式需要当前已识别的物理串口和 USB 探测器")
		}
		a.ResolveDownload, a.DownloadMaintainer = true, r.actor != "web" && r.flashMaintainer
		j.download = &controlledDownload{}
	}
	a.Proof, e = r.proof()
	if e != nil {
		return nil, e
	}
	if v.a != nil {
		if !v.a.remoteInput.TryLock() {
			return nil, problem(423, "terminal input busy")
		}
		defer v.a.remoteInput.Unlock()
		if err := r.checkDesktopInput(v.a); err != nil {
			return nil, err
		}
	}
	id, e = j.launch()
	if e != nil {
		if blocker := stationtask.BlockingTask(e); blocker != "" {
			if _, err := s.readJob(r, blocker); err == nil {
				return object{"blocking_task_id": blocker}, e
			}
		}
		return nil, e
	}
	return s.readJob(r, id)
}
func (h hardwareRoute) receipt() object {
	out := object{"provider": h.provider, "observation": "not-checked"}
	if h.provider == espProvider {
		out["controller"] = h.identity
		out["slot"] = h.slot
	}
	if h.provider == haProvider {
		out["controller"] = h.name
		out["slot"] = h.slot
	}
	h.managedReceipt(out)
	return out
}
func (j *job) runHardware() error {
	return j.runCheckedHardware(nil)
}

func (j *job) runCheckedHardware(slotCheck checkControl) error {
	h, v := j.boardControl, j.target
	check := func() error {
		if e := j.ctx.Err(); e != nil {
			return e
		}
		if j.s.wiring.Load() != h.wiring || !j.s.current(v) || !j.admission.DownloadUSBOnly && v.connection() != j.admission.ConnectionID {
			return staleWiring()
		}
		if e := j.r.checkControlInput(v); e != nil {
			return e
		}
		if slotCheck != nil {
			if err := slotCheck(); err != nil {
				return err
			}
		}
		return j.s.grants.CheckActor(j.ctx, j.r.actor, j.r.generation)
	}
	state := object{"control": h.receipt()}
	h.bindManagedJob(j, child(state, "control"))
	if e := j.change("update", state, ""); e != nil {
		return e
	}
	if e := j.stage("checking-board-control-target"); e != nil {
		return e
	}
	if e := check(); e != nil {
		return e
	}
	if j.download != nil {
		if e := j.download.prepare(j, check); e != nil {
			if !confirmedCleanup(e) {
				if err := j.change("retain", nil, ""); err != nil {
					return err
				}
			}
			return e
		}
	}
	if e := j.stage("preparing-board-controller"); e != nil {
		return e
	}
	if h.action == "flash" {
		defer j.endStorageWrite()
	}
	var before int64
	event := func(name string) error {
		receipt := child(state, "control")
		switch name {
		case "serial", "home-assistant":
			receipt["transport"] = name
		case "issue":
			if e := check(); e != nil {
				return e
			}
			if j.download != nil {
				if e := j.download.recheck(j); e != nil {
					return e
				}
				if e := check(); e != nil {
					return e
				}
			}
			// A legacy hardware-flash helper has no separate readback or
			// safe-stop signal after dispatch.
			if h.action == "flash" {
				if e := j.beginStorageWrite(); e != nil {
					return e
				}
			}
			if e := j.change("issue", nil, ""); e != nil {
				return e
			}
			if v.live() {
				before = v.a.bytes.Load()
			}
			return j.stage("sending-board-control")
		case "written":
			receipt["serial_written"] = true
			state["control_result"] = name
		case "acknowledged":
			receipt["acknowledged"] = true
			state["control_result"] = name
			if e := j.change("update", state, name); e != nil {
				return e
			}
			return j.stage("board-controller-acknowledged")
		case "unknown":
			return j.change("update", nil, name)
		}
		return j.change("update", state, "")
	}
	result, e := h.dispatch(j.ctx, j.s, check, event)
	if e != nil {
		return e
	}
	if slotCheck != nil && child(state, "control")["acknowledged"] != true {
		return problem(502, "槽位控制命令已写入，但控制器未确认，请核对原任务和板卡状态")
	}
	if j.download != nil {
		if e = j.download.verify(j, check); e != nil {
			return e
		}
	}
	if e = check(); e != nil {
		return e
	}
	if e = j.stage("board-control-finished"); e != nil {
		return e
	}
	maps.Copy(state, result)
	state["ok"], state["action"] = true, h.action
	if err := j.change("complete", state, ""); err != nil {
		return err
	}
	if v.live() && v.controlKey() != "" && state["control_result"] == "acknowledged" {
		v.a.uart.action.Store(&uartAction{kind: h.action, at: epoch(), rx: before})
	}
	return nil
}
