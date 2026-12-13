//go:build decklab_registry_slice

package stationcore

import (
	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationtask"
	"errors"
	"strings"
)

// A failed wiring update must not undo the already committed identity.
// Only the binding, never the control action, is retried here.
type slotSave struct {
	slotRef
	serial, revision, taskID string
	inventory                object
	allow                    *bool
}

func unsaved(reason string) object {
	return object{"state": "identity-bound-slot-unsaved", "reason": reason, "message": "身份已绑定、槽位未保存"}
}
func (s *Station) retrySlotSave(r request, cfg *stationconfig.Snapshot) (object, error) {
	m := r.data
	expected, hasExpected := m["expected_serial"]
	_, isExpected := expected.(string)
	value, hasAllow := m["allow_agent"].(bool)
	if !fieldsOnly(m, "action", "origin", "key", "serial", "allow_agent", "expected_serial") || hasExpected && (!isExpected || !hasAllow) {
		return nil, problem(400, "补存槽位的请求无效")
	}
	key, serial := text(m, "key"), text(m, "serial")
	id, number, _ := strings.Cut(key, "/")
	if !haController.MatchString(id) || len(number) != 1 || number < "0" || number > "3" || serial == "" || len(serial) > 100 || m["allow_agent"] != nil && !hasAllow {
		return nil, problem(400, "请选择要补存的槽位和板卡")
	}
	origin, e := normalizeHA(text(m, "origin"))
	if e != nil {
		return nil, e
	}
	saved := child(wiringDocument(cfg), "home_assistant", origin)
	current := child(saved, "slots", key)
	bound := text(current, "serial")
	if hasExpected && (expected != bound || current["suspended_on"] != nil) {
		return unsaved("wiring-changed"), nil
	}
	plan := slotSave{slotRef: slotRef{origin, key}, serial: serial, revision: cfg.Revision}
	if hasAllow && bound != serial {
		plan.allow = &value
	}
	if token := haToken(saved, id); current == nil && token != "" {
		inventory, e := readHA(r.ctx, origin, token)
		if e != nil {
			return nil, e
		}
		plan.inventory = child(inventory, key)
		if len(child(plan.inventory, "entities")) == 0 {
			return nil, problem(409, "没有读到这个槽位的控制实体，请重新检测槽位")
		}
	}
	return s.saveIdentified(r, plan), nil
}

func (s *Station) saveIdentified(r request, p slotSave) object {
	for attempt := 0; attempt < 2; attempt++ {
		result, e := s.editSlots(r, p.revision, func(tx *stationconfig.Transaction, w *wiring) (object, error) {
			id, _, _ := strings.Cut(p.key, "/")
			cfg := child(w.network, p.origin)
			if haToken(cfg, id) == "" {
				return unsaved("token-not-saved"), nil
			}
			inv := object{}
			if p.inventory != nil {
				inv[p.key] = p.inventory
			}
			old, e := oldSlots(w.hardware, p.origin, inv)
			if e != nil {
				return nil, e
			}
			if old[p.key] != nil {
				return unsaved("legacy-slot"), nil
			}
			if prev, ok := savedRefs(w.network)[p.serial]; ok && prev != p.slotRef {
				return unsaved("bound-elsewhere"), nil
			}
			current := child(cfg, "slots", p.key)
			bound := text(current, "serial")
			same := bound == p.serial
			allow := !same || current["allow_agent"] == true
			if p.allow != nil {
				allow = *p.allow
			}
			if same && allow == (current["allow_agent"] == true) && current["suspended_on"] == nil {
				return object{"state": "saved", "revision": w.revision}, nil
			}
			affected := map[string]bool{p.serial: true}
			if !same && bound != "" {
				if w.online(bound) {
					return unsaved("board-busy"), nil
				}
				affected[bound] = false
			}
			source := p.inventory
			if source == nil {
				source = current
			}
			row, e := buildSlot(source, p.serial, allow)
			if e != nil {
				return unsaved("wiring-changed"), nil
			}
			for _, k := range []string{"name", "area"} {
				if row[k] == nil {
					row[k] = ""
					if same {
						row[k] = text(current, k)
					}
				}
			}
			edited := stationconfig.Clone(w.hardware)
			ensure(child(edited, "home_assistant", p.origin), "slots")[p.key] = row
			saved, e := s.commitWiring(r, tx, edited, affected, []string{p.digest()}, p.taskID, nil)
			if e != nil {
				return nil, e
			}
			return object{"state": "saved", "revision": saved["revision"]}, nil
		})
		if e == nil {
			return result
		}
		if errors.Is(e, stationconfig.ErrRevision) {
			continue
		}
		var failure *stationtask.QueueFailure
		if errors.As(e, &failure) {
			switch failure.Status {
			case 423:
				return unsaved("board-busy")
			case 409:
				return unsaved("wiring-changed")
			}
			if failure.Status < 500 {
				return unsaved("rejected")
			}
		}
		return unsaved("unavailable")
	}
	return unsaved("revision-conflict")
}

func (s *Station) savePairing(r request, p object, serial, task string) object {
	ref := slotRef{text(p, "origin"), text(p, "key")}
	if ref.origin == "" || !haKey.MatchString(ref.key) || p["slot_digest"] != ref.digest() {
		return unsaved("wiring-changed")
	}
	if _, e := buildSlot(p, serial, false); e != nil {
		return unsaved("wiring-changed")
	}
	return s.saveIdentified(r, slotSave{slotRef: ref, inventory: p, serial: serial, taskID: task})
}
