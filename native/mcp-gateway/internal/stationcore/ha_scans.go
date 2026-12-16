//go:build decklab_registry_slice

package stationcore

import (
	"crypto/rand"
	"encoding/hex"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"decklab/mcp-gateway/internal/homeassistant"
	"decklab/mcp-gateway/internal/stationconfig"
)

// A scan is a short-lived, single-station review of the exact inventory.
// Secrets stay here. The public result carries a random reference and the
// revision against which a later edit will be admitted.
type controlScan struct {
	id, revision, origin, controller, token string
	supplied                                bool
	expires                                 time.Time
	inventory, legacy                       object
}
type controlScans struct {
	mu   sync.Mutex
	live []*controlScan
}

func (c *controlScans) put(v *controlScan) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	c.live = slices.DeleteFunc(c.live, func(p *controlScan) bool { return !p.expires.After(now) })
	if len(c.live) >= 32 {
		c.live = slices.Delete(c.live, 0, 1)
	}
	raw := [16]byte{}
	rand.Read(raw[:])
	v.id = hex.EncodeToString(raw[:])
	v.expires = now.Add(10 * time.Minute)
	c.live = append(c.live, v)
}
func (c *controlScans) get(id, rev string) (*controlScan, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, p := range c.live {
		if p.id == id && p.revision == rev && p.expires.After(time.Now()) {
			return p, nil
		}
	}
	return nil, problem(409, "槽位清单已过期，请重新检测")
}
func (c *controlScans) remove(p *controlScan) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.live = slices.DeleteFunc(c.live, func(v *controlScan) bool { return p == v })
}
func inController(set object, controller string) object {
	if controller == "" {
		return set
	}
	out := object{}
	for k, v := range set {
		if controllerPart(k) == controller {
			out[k] = v
		}
	}
	return out
}
func oldSlots(doc object, origin string, inventory object) (object, error) {
	type pair struct{ key, action string }
	byEntity := map[string]pair{}
	for k := range inventory {
		entities := child(inventory, k, "entities")
		for act := range entities {
			byEntity[text(entities, act)] = pair{k, act}
		}
	}
	boards := child(doc, "boards")
	out := object{}
	for id := range boards {
		for _, action := range []string{"reset", "enter-download"} {
			cmd := child(boards, id, action)
			argv, _ := cmd["argv"].([]any)
			if len(argv) != 6 || argv[1] != "-I" {
				continue
			}
			path, _ := argv[2].(string)
			raw, _ := argv[3].(string)
			entity, _ := argv[5].(string)
			p, ok := byEntity[entity]
			if !ok || filepath.Base(path) != "home_assistant_control.py" || raw != origin && raw != origin+"/" {
				continue
			}
			row := child(out, p.key)
			if p.action != action || row != nil && row["serial"] != id {
				return nil, problem(409, "旧命令与控制器实体不符，请先核对硬件配置")
			}
			if row == nil {
				row = object{"serial": id, "allow_agent": true}
				out[p.key] = row
			}
			row[action] = true
			row["allow_agent"] = row["allow_agent"] == true && cmd["allow_agent"] == true
		}
	}
	return out, nil
}
func (s *Station) scanSlots(r request, w *wiring) (object, error) {
	origin, e := normalizeHA(text(r.data, "origin"))
	if e != nil {
		return nil, e
	}
	cfg := child(w.network, origin)
	id, token := text(r.data, "controller"), text(r.data, "token")
	for _, k := range []string{"controller", "token"} {
		if v, ok := r.data[k]; ok {
			if _, ok := v.(string); !ok {
				return nil, problem(400, "请选择 Home Assistant 控制器")
			}
		}
	}
	if id != "" && !haController.MatchString(id) {
		return nil, problem(400, "请选择 Home Assistant 控制器")
	}
	discover, supplied := r.data["action"] == "discover", token != ""
	if !discover && (supplied || cfg == nil) {
		return nil, problem(400, "仅可查看已保存接线")
	}
	if !supplied {
		if id == "" {
			token = text(cfg, "secret_token")
		} else {
			token = haToken(cfg, id)
		}
	}
	if (discover || id != "") && !(homeassistant.Target{Origin: origin, Token: token}).ValidInventory() {
		return nil, problem(400, "请填写 Home Assistant 访问令牌")
	}
	inventory := object{}
	if discover {
		inventory, e = readHA(r.ctx, origin, token)
		if e != nil {
			return nil, e
		}
	}
	out := w.summary()
	out["origin"], out["controller"], out["controllers"] = origin, id, controllerRows(origin, cfg, inventory)
	saved := inController(child(cfg, "slots"), id)
	if id != "" {
		inventory = inController(inventory, id)
		if supplied && len(inventory) == 0 {
			return nil, problem(409, "该控制器未出现在此令牌可读取的清单中，请核对设备和令牌")
		}
	} else if !supplied && text(cfg, "secret_token") != "" && len(child(cfg, "controller_tokens")) == 0 {
		for k := range inventory {
			if saved[k] == nil {
				delete(inventory, k)
			}
		}
	} else {
		out["scan"], out["slots"] = "", []object{}
		return out, nil
	}
	legacy, e := oldSlots(w.hardware, origin, inventory)
	if e != nil {
		return nil, e
	}
	rows := []object{}
	for _, k := range mergeKeys(inventory, saved) {
		v, b := child(inventory, k), child(saved, k)
		present := v != nil
		if !present {
			v = b
		}
		if b == nil {
			b = child(legacy, k)
		}
		serial := text(b, "serial")
		rows = append(rows, object{"key": k, "slot_digest": slotDigest(origin, k), "name": v["name"], "area": v["area"], "entities": v["entities"], "timed_power": v["power_key"] != nil, "present": present, "serial": serial, "occupied_online": w.online(serial), "suspended": b["suspended_on"] != nil, "legacy": legacy[k] != nil, "allow_agent": b["allow_agent"] == true})
	}
	v := &controlScan{revision: w.revision, origin: origin, controller: id, token: token, supplied: supplied, inventory: inventory, legacy: legacy}
	s.scans.put(v)
	out["slots"], out["scan"] = rows, v.id
	return out, nil
}

type slotRef struct{ origin, key string }

func (s slotRef) digest() string { return slotDigest(s.origin, s.key) }
func savedRefs(network object) map[string]slotRef {
	refs := map[string]slotRef{}
	for origin := range network {
		slots := child(network, origin, "slots")
		for key := range slots {
			refs[text(child(slots, key), "serial")] = slotRef{origin, key}
		}
	}
	return refs
}
func buildSlot(item object, serial string, allow bool) (object, error) {
	entities := object{}
	for _, action := range []string{"reset", "enter-download"} {
		if name := text(child(item, "entities"), action); name != "" {
			entities[action] = name
		}
	}
	if len(entities) == 0 {
		return nil, problem(409, "绑定 Home Assistant 槽位需要可识别的复位或下载模式实体")
	}
	return object{"serial": serial, "name": item["name"], "area": item["area"], "entities": entities, "allow_agent": allow}, nil
}
func (s *Station) saveSlots(r request, tx *stationconfig.Transaction, w *wiring) (object, error) {
	scan, e := s.scans.get(text(r.data, "scan"), w.revision)
	if e != nil {
		return nil, e
	}
	changes := child(r.data, "changes")
	if changes == nil || len(changes) > 512 {
		return nil, problem(400, "槽位变更无效")
	}
	origin, id := scan.origin, scan.controller
	edited := stationconfig.Clone(w.hardware)
	network := ensure(edited, "home_assistant")
	cfg := ensure(network, origin)
	slots := ensure(cfg, "slots")
	existing := inController(slots, id)
	saved := savedRefs(network)
	assigned, affected := map[string]bool{}, map[string]bool{}
	var digests []string
	if scan.supplied && child(cfg, "controller_tokens")[id] != scan.token {
		for k := range existing {
			affected[text(child(existing, k), "serial")] = false
		}
		for _, k := range mergeKeys(existing, scan.inventory) {
			digests = append(digests, slotDigest(origin, k))
		}
		ensure(cfg, "controller_tokens")[id] = scan.token
	}
	for _, k := range keys(changes) {
		change := child(changes, k)
		serial, has := change["serial"].(string)
		allow, ok := change["allow_agent"].(bool)
		item := child(scan.inventory, k)
		if !ok || !has || item == nil && existing[k] == nil || !fieldsOnly(change, "serial", "allow_agent", "move_from") {
			return nil, problem(400, "请选择清单中的槽位和板卡")
		}
		dest := slotRef{origin, k}
		digests = append(digests, dest.digest())
		prev, found := saved[serial]
		if change["move_from"] != nil {
			src := child(change, "move_from")
			if serial == "" || len(src) != 2 || !found || dest == prev || src["origin"] != prev.origin || src["key"] != prev.key || prev.origin == origin && changes[prev.key] != nil {
				return nil, problem(409, "原 Home Assistant 接线已变化，请重新打开并确认移交")
			}
			delete(child(network, prev.origin, "slots"), prev.key)
			digests = append(digests, prev.digest())
		} else if found && prev != dest {
			if prev.origin != origin || child(changes, prev.key) == nil || child(changes, prev.key)["serial"] == serial {
				return nil, problem(409, "该板仍绑定在旧的 Home Assistant 槽位，请确认移交后保存")
			}
		}
		current := child(slots, k)
		old := child(scan.legacy, k)
		if current == nil {
			current = old
		}
		if current != nil {
			previous := text(current, "serial")
			if serial != "" && previous != serial && w.online(previous) {
				return nil, problem(423, "该槽位的原板卡仍在线，请先从原设备页换板")
			}
			affected[previous] = false
		}
		if old != nil {
			for _, act := range []string{"reset", "enter-download"} {
				if old[act] == true {
					delete(child(edited, "boards", text(old, "serial")), act)
				}
			}
		}
		if serial == "" {
			delete(slots, k)
			continue
		}
		if assigned[serial] || w.boards[serial].b == nil && !w.ports[serial].live() {
			return nil, problem(409, "请先确认板卡身份或解决重复绑定")
		}
		if item == nil {
			if current == nil || current["serial"] != serial || current["suspended_on"] != nil {
				return nil, problem(409, "尚未检测到此槽位，只能修改 AI 权限或解除绑定")
			}
			current["allow_agent"] = allow
			slots[k] = current
		} else {
			v, e := buildSlot(item, serial, allow)
			if e != nil {
				return nil, e
			}
			slots[k] = v
		}
		assigned[serial] = true
	}
	for serial := range assigned {
		affected[serial] = true
	}
	result, e := s.commitWiring(r, tx, edited, affected, digests, "", nil)
	if e == nil {
		s.scans.remove(scan)
	}
	return result, e
}
