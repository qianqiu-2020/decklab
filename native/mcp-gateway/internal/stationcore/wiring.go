//go:build decklab_registry_slice

package stationcore

import (
	"errors"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationuart"
)

func fieldsOnly(m object, allowed ...string) bool {
	for k := range m {
		if !slices.Contains(allowed, k) {
			return false
		}
	}
	return true
}
func child(m object, keys ...string) object { return stationconfig.ObjectAt(m, keys...) }
func ensure(m object, key string) object {
	if v := child(m, key); v != nil {
		return v
	}
	v := object{}
	m[key] = v
	return v
}
func keys(m object) []string         { return slices.Sorted(maps.Keys(m)) }
func mergeKeys(a, b object) []string { m := object{}; maps.Copy(m, a); maps.Copy(m, b); return keys(m) }
func submitted(r request) bool {
	actor, ok := r.data["actor"]
	return r.owner && r.actor == "web" && (!ok || actor == "web") && clientSyntax.MatchString(r.client)
}

type wiring struct {
	revision          string
	hardware, network object
	boards            map[string]view
	ports             map[string]view
	aliases           map[string]string
	controllers       map[string]*attachment
	attachedIDs       map[string]int
	pending           []object
}

func (s *Station) wiringSnapshot(cfg *stationconfig.Snapshot) (*wiring, error) {
	doc := wiringDocument(cfg)
	if e := validateWiring(doc); e != nil {
		return nil, e
	}
	w := &wiring{revision: cfg.Revision, hardware: doc, network: child(doc, "home_assistant"), boards: map[string]view{}, controllers: map[string]*attachment{}, pending: []object{}}
	w.ports, w.aliases = map[string]view{}, s.portAliases()
	w.attachedIDs = map[string]int{}
	byID := map[string]int{}
	rows, _ := s.views()
	for _, v := range rows {
		a := v.a
		if v.b != nil {
			w.boards[v.serial()] = v
			continue
		}
		if !v.live() {
			continue
		}
		if a.controller != nil && a.controller.identity != "" {
			w.attachedIDs[a.controller.identity]++
		}
		if a.controllerReady() {
			id := a.controller.identity
			if controllerID.MatchString(id) {
				w.controllers[v.key()] = a
				byID[id]++
			}
		} else if v.byPort() {
			w.ports[v.controlKey()] = v
		} else {
			w.pending = append(w.pending, object{"key": v.key(), "connection_id": v.connection(), "port": a.port.Device})
		}
	}
	for k, a := range w.controllers {
		if byID[a.controller.identity] != 1 {
			delete(w.controllers, k)
		}
	}
	slices.SortFunc(w.pending, func(a, b object) int { return strings.Compare(text(a, "port"), text(b, "port")) })
	return w, nil
}
func (w *wiring) online(serial string) bool { return w.boards[serial].live() || w.ports[serial].live() }
func (w *wiring) summary() object {
	boards := []object{}
	for serial, v := range w.boards {
		port := ""
		if v.live() {
			port = v.a.port.Device
		}
		boards = append(boards, object{"serial": serial, "label": v.key(), "uart": port, "flash_usb": ""})
	}
	slices.SortFunc(boards, func(a, b object) int {
		if (a["uart"] == "") != (b["uart"] == "") {
			if a["uart"] == "" {
				return 1
			}
			return -1
		}
		if c := strings.Compare(strings.ToLower(text(a, "label")), strings.ToLower(text(b, "label"))); c != 0 {
			return c
		}
		return strings.Compare(text(a, "serial"), text(b, "serial"))
	})
	out := object{"revision": w.revision, "connections": append([]string{}, keys(w.network)...), "boards": boards}
	if len(w.ports) > 0 {
		ports := []object{}
		for _, ref := range slices.Sorted(maps.Keys(w.ports)) {
			v := w.ports[ref]
			label := w.aliases[v.a.port.Key]
			if label == "" {
				label = v.a.port.Device
			}
			ports = append(ports, object{"port_ref": ref, "key": v.key(), "connection_id": v.connection(),
				"label": label, "uart": v.a.port.Device, "by_path": v.a.port.Key})
		}
		out["managed_ports"] = ports
	}
	return out
}
func (s *Station) listSlots(w *wiring, serial string) object {
	out := w.summary()
	if layout, err := s.rackLayout(); err != nil {
		// A damaged drawing must not block access to the real bindings.
		out["rack_unavailable"] = true
	} else {
		out["rack_revision"] = stationconfig.Digest(layout)
		if layout != nil {
			out["rack_layout"] = layout
		}
	}
	var handoffs []object
	uart := w.boards[serial]
	network, bindings := []object{}, []object{}
	for _, origin := range keys(w.network) {
		cfg := child(w.network, origin)
		network = append(network, controllerRows(origin, cfg, nil)...)
		slots := child(cfg, "slots")
		for _, k := range keys(slots) {
			v := child(slots, k)
			b := object{"origin": origin, "key": k}
			if uart.live() && v["suspended_on"] == uart.a.port.Key {
				handoffs = append(handoffs, maps.Clone(b))
			}
			for _, field := range []string{"name", "area", "entities", "serial", "allow_agent", "suspended_on"} {
				if value, ok := v[field]; ok {
					b[field] = value
				}
			}
			bindings = append(bindings, b)
		}
	}
	if len(handoffs) == 1 {
		out["handoff"] = handoffs[0]
	}
	serialControllers, serialBindings := []object{}, []object{}
	current := map[string]string{}
	for _, k := range slices.Sorted(maps.Keys(w.controllers)) {
		a := w.controllers[k]
		id := a.controller.identity
		row := object{"key": k, "connection_id": a.id, "label": s.controllerLabel(a), "port": a.port.Device, "slots": []int{0, 1, 2, 3}, "power_slots": []int{0}}
		if n := s.controllerNumber(id); n != 0 {
			row["number"] = n
		}
		if slots := w.replacementSlots(k); slots != nil {
			row["replacement_slots"] = slots
		}
		current[id] = k
		serialControllers = append(serialControllers, row)
	}
	for _, id := range keys(child(w.hardware, "boards")) {
		binding := serialBinding(w.hardware, id)
		if binding == nil {
			continue
		}
		// A saved key points to a USB location. A different controller can
		// later occupy that key, so report the identity match separately.
		k, matched := current[text(binding, "controller_identity")]
		if !matched {
			k = text(binding, "controller_key")
		}
		_, _, net := activeSlot(w.network, id)
		serialBindings = append(serialBindings, object{
			"serial": id, "controller_key": k, "controller_current": matched,
			"slot": binding["slot"], "allow_agent": binding["allow_agent"], "fallback": net != nil,
		})
	}
	out["serial_bindings"], out["serial_controllers"], out["pending_uarts"], out["controllers"], out["bindings"] = serialBindings, serialControllers, w.pending, network, bindings
	out["serial_slot_control"] = true
	return out
}
func (s *Station) slots(r request) (object, error) {
	if !submitted(r) {
		return nil, problem(403, "只有管理员可以修改工位接线")
	}
	action := text(r.data, "action")
	if _, ok := r.data["action"]; !ok {
		action = "list"
	}
	if action == "save-rack-layout" {
		return s.saveRackLayout(r.data)
	}
	cfg, e := stationconfig.Load(s.settingsPath())
	if e != nil {
		return nil, problem(503, "无法读取工位接线")
	}
	switch action {
	case "verify-slot", "identify-slot", "identify-serial-slot", "control-serial-slot":
		return s.startSlot(r, cfg)
	}
	if action == "retry-slot-save" {
		return s.retrySlotSave(r, cfg)
	}
	scan := action == "discover" || action == "saved"
	rev := text(r.data, "revision")
	if action != "list" {
		if rev == "" && (!scan || r.data["revision"] != nil && r.data["revision"] != "") {
			return nil, problem(400, "缺少接线版本，请先读取工位接线后再修改")
		}
		if rev != "" && cfg.Revision != rev {
			return nil, staleWiring()
		}
	}
	if action == "list" || scan {
		w, e := s.wiringSnapshot(cfg)
		if e != nil {
			return nil, e
		}
		if scan {
			return s.scanSlots(r, w)
		}
		return s.listSlots(w, text(r.data, "serial")), nil
	}
	if action != "number-serial" && action != "save-serial" && action != "remove-serial" && action != "replace-serial" && action != "save" {
		return nil, problem(400, "未知接线操作")
	}
	return s.editSlots(r, rev, func(tx *stationconfig.Transaction, w *wiring) (object, error) {
		if action == "save" {
			return s.saveSlots(r, tx, w)
		}
		return s.editController(r, tx, w)
	})
}
func staleWiring() error { return problem(409, "接线或配置已更新，请重新打开") }

func (s *Station) editSlots(r request, rev string, fn func(*stationconfig.Transaction, *wiring) (object, error)) (object, error) {
	s.scan.Lock()
	defer s.scan.Unlock()
	if s.degrading() {
		return nil, stationtask.ErrRegistryLost
	}
	tx, e := stationconfig.Begin(s.settingsPath(), rev)
	if errors.Is(e, stationconfig.ErrRevision) {
		return nil, staleWiring()
	}
	if e != nil {
		return nil, problem(503, "无法锁定工位接线，请重新打开核对")
	}
	defer tx.Close()
	w, e := s.wiringSnapshot(tx.Snapshot)
	if e != nil {
		return nil, e
	}
	live := s.wiring.Load()
	if live == nil || !reflect.DeepEqual(*live, w.hardware) {
		return nil, problem(409, "硬件配置另有待应用的更改，请先应用")
	}
	return fn(tx, w)
}
func (s *Station) commitWiring(r request, tx *stationconfig.Transaction, edited object, targets map[string]bool, slots []string, ignore string, guard func() error) (object, error) {
	if e := validateWiring(edited); e != nil {
		return nil, e
	}
	// The hardware revision alone does not change on unplug or board swap.
	// Tie each affected physical connection to the operator's original list.
	var ports []view
	for ref := range targets {
		if !stationtask.IsPortControlKey(ref) {
			continue
		}
		id := text(child(r.data, "port_connections"), ref)
		v, err := s.selectView("", "", id)
		if err != nil || !v.byPort() || v.controlKey() != ref {
			return nil, staleWiring()
		}
		ports = append(ports, v)
	}
	saved := stationconfig.Clone(tx.Saved)
	ensure(saved, "documents")["hardware"] = edited
	check := func() error {
		if s.degrading() {
			return stationtask.ErrRegistryLost
		}
		if e := r.ctx.Err(); e != nil {
			return e
		}
		for _, v := range ports {
			if !v.live() || !s.current(v) || !stationuart.Attached(s.config.Directory, v.a.port) {
				return staleWiring()
			}
			if v.a.operation.Load() != nil || v.a.transfer.Load() != nil || v.a.input.owner() != nil {
				return problem(423, "所选接口仍在使用，请释放后再改接线")
			}
		}
		if guard != nil {
			return guard()
		}
		return nil
	}
	e := s.registry.CommitWiring(r.ctx, targets, slots, ignore, func() error {
		if e := check(); e != nil {
			return e
		}
		if e := tx.Commit(saved, check); e != nil {
			return e
		}
		s.wiring.Store(&edited)
		return nil
	})
	if e != nil {
		return nil, e
	}
	now, e := stationconfig.Load(s.settingsPath())
	if e != nil {
		return nil, problem(503, "接线已写入，请重新读取配置")
	}
	return object{"ok": true, "revision": now.Revision}, nil
}
func serialBinding(doc object, serial string) object {
	b := child(doc, "boards", serial, "control")
	if b["provider"] == espProvider {
		return b
	}
	return nil
}
func serialDigest(binding object) string {
	n, _ := boundedInt(binding["slot"], 0, 3)
	return espDigest(text(binding, "controller_identity"), n)
}

// A group can be transferred only from one absent controller at this
// location. A controller that moved retains all its own bindings. Single
// boards and fixed ports still use the individual wiring editor.
func (w *wiring) replacementSlots(key string) object {
	c := w.controllers[key]
	if c == nil || w.attachedIDs[c.controller.identity] != 1 {
		return nil
	}
	old := ""
	slots, occupied := object{}, map[string]bool{}
	for serial := range child(w.hardware, "boards") {
		b := serialBinding(w.hardware, serial)
		if b == nil {
			continue
		}
		n, _ := boundedInt(b["slot"], 0, 3)
		slot, id := strconv.Itoa(n), text(b, "controller_identity")
		if id == c.controller.identity {
			occupied[slot] = true
		} else if b["controller_key"] == key {
			if old != "" && old != id || w.attachedIDs[id] != 0 || !w.boards[serial].live() {
				return nil
			}
			old, slots[slot] = id, serial
		}
	}
	if len(slots) < 2 {
		return nil
	}
	for slot := range slots {
		if occupied[slot] {
			return nil
		}
	}
	return slots
}

func (s *Station) replaceController(r request, tx *stationconfig.Transaction, w *wiring, c *attachment, guard func() error) (object, error) {
	if !fieldsOnly(r.data, "action", "actor", "client_id", "revision", "controller_key", "connection_id", "replacement_slots") {
		return nil, problem(400, "更换控制器时只能沿用原接线")
	}
	slots := w.replacementSlots(text(r.data, "controller_key"))
	if slots == nil || !maps.Equal(slots, child(r.data, "replacement_slots")) {
		return nil, staleWiring()
	}
	edited := stationconfig.Clone(w.hardware)
	targets := map[string]bool{}
	var digests []string
	for _, slot := range keys(slots) {
		serial := text(slots, slot)
		targets[serial] = true
		b := serialBinding(edited, serial)
		digests = append(digests, serialDigest(b))
		b["controller_identity"] = c.controller.identity
		digests = append(digests, serialDigest(b))
		if origin, k, active := activeSlot(w.network, serial); active != nil {
			digests = append(digests, slotDigest(origin, k))
		}
	}
	return s.commitWiring(r, tx, edited, targets, digests, "", func() error {
		if err := guard(); err != nil {
			return err
		}
		if c.input.owner() != nil || c.operation.Load() != nil || c.transfer.Load() != nil {
			return problem(423, "控制器端口正在使用")
		}
		for serial := range targets {
			v := w.boards[serial]
			if !v.live() || !s.current(v) || !stationuart.Attached(s.config.Directory, v.a.port) {
				return staleWiring()
			}
		}
		return nil
	})
}

func (s *Station) editController(r request, tx *stationconfig.Transaction, w *wiring) (object, error) {
	m := r.data
	action, key, serial := text(m, "action"), text(m, "controller_key"), text(m, "serial")
	c := w.controllers[key]
	var guard func() error
	if action != "remove-serial" {
		guard = func() error {
			if c == nil || c.stopping.Load() || c.id != m["connection_id"] || !stationuart.Attached(s.config.Directory, c.port) {
				return problem(409, "串口控制器已断开、身份重复或连接已变化，请重新打开")
			}
			return nil
		}
		if e := guard(); e != nil {
			return nil, e
		}
	}
	if action == "replace-serial" {
		return s.replaceController(r, tx, w, c, guard)
	}
	if action == "number-serial" {
		n, ok := boundedInt(m["number"], 1, 9999)
		if !ok || !fieldsOnly(m, "action", "actor", "revision", "client_id", "number", "controller_key", "connection_id") {
			return nil, problem(400, "请输入 1 到 9999 之间的控制器编号")
		}
		file := s.numbersFile()
		lock, e := stationowner.AcquireFile(file + ".lock")
		if e != nil {
			return nil, e
		}
		defer lock.Close()
		values, e := s.loadNumbers()
		if e != nil {
			return nil, e
		}
		for id, v := range values {
			if v == n && id != c.controller.identity {
				return nil, problem(409, "此编号已用于另一块控制器")
			}
		}
		values[c.controller.identity] = n
		if e = stationowner.ReplacePrivate(file, stationconfig.Canonical(values), func() error {
			if s.degrading() {
				return stationtask.ErrRegistryLost
			}
			return guard()
		}); e != nil {
			return nil, e
		}
		s.numbers.Store(&values)
		return object{"ok": true, "revision": w.revision}, nil
	}
	assigning := action == "save-serial"
	edited := stationconfig.Clone(w.hardware)
	boards := ensure(edited, "boards")
	old := serialBinding(edited, serial)
	fields := []string{"action", "actor", "client_id", "revision", "serial", "port_connections"}
	if assigning {
		fields = append(fields, "controller_key", "connection_id", "slot", "allow_agent", "fallback")
	}
	if serial == "" || len(serial) > 100 || !fieldsOnly(m, fields...) {
		return nil, problem(400, "请选择要修改串口接线的板卡")
	}
	var digests []string
	if old != nil {
		digests = append(digests, serialDigest(old))
	}
	if origin, k, slot := activeSlot(w.network, serial); slot != nil {
		digests = append(digests, slotDigest(origin, k))
	}
	if !assigning {
		if old == nil {
			return nil, problem(404, "这块板没有已保存的串口接线")
		}
		delete(child(boards, serial), "control")
		if stationtask.IsPortControlKey(serial) && len(child(boards, serial)) == 0 {
			delete(boards, serial)
		}
	} else {
		if !w.online(serial) {
			return nil, problem(409, "请先连接要绑定的开发板")
		}
		slot, valid := boundedInt(m["slot"], 0, 3)
		allow, ok := m["allow_agent"].(bool)
		_, fallback := m["fallback"].(bool)
		if !valid || !ok || m["fallback"] != nil && !fallback {
			return nil, problem(400, "请选择已核实的串口控制器、槽位和授权")
		}
		board := ensure(boards, serial)
		if _, exists := board["control"]; old == nil && exists {
			return nil, problem(409, "这块板有其他板控配置，请先核对原配置")
		}
		b := object{"provider": espProvider, "controller_key": key, "controller_identity": c.controller.identity, "slot": m["slot"], "allow_agent": allow}
		board["control"] = b
		digests = append(digests, espDigest(c.controller.identity, slot))
		validate := guard
		guard = func() error {
			if !w.online(serial) {
				return staleWiring()
			}
			return validate()
		}
	}
	return s.commitWiring(r, tx, edited, map[string]bool{serial: assigning}, digests, "", guard)
}
