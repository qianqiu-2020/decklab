//go:build decklab_registry_slice

package stationfleet

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

const (
	inventoryActor  = "fleet/inventory"
	maintainer      = "board-maintainer"
	leaseMaintainer = "board-lease-maintainer"
)

func (n *Node) request(ctx context.Context, route, actor string, query, body object) (object, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	data, status, err := n.collector(ctx, route, actor, query, body)
	if err != nil || data == nil {
		return nil, issue(502, "工位操作回执未确认")
	}
	if status < 200 || status >= 300 || data["ok"] == false {
		code := str(data, "code")
		if !shortCode.MatchString(code) {
			code = ""
		}
		if status < 400 || status > 599 {
			status = 502
		}
		return nil, issue(status, fmt.Sprintf("工位拒绝操作（HTTP %d）", status), code)
	}
	return data, nil
}

func truth(v any) bool {
	switch val := v.(type) {
	case nil:
		return false
	case bool:
		return val
	case string:
		return val != ""
	case []any:
		return len(val) > 0
	case object:
		return len(val) > 0
	}
	return true
}
func one(v string, choices ...string) bool { return slices.Contains(choices, v) }
func truncate(v string, length int) string { r := []rune(v); return string(r[:min(len(r), length)]) }
func pick(m object, keys ...string) object {
	result := object{}
	for _, k := range keys {
		if value, ok := m[k]; ok {
			result[k] = value
		}
	}
	return result
}
func extend(m object, extra object) object { v := maps.Clone(m); maps.Copy(v, extra); return v }

func resourceID(row object) string {
	mgmt := obj(row["management"])
	if mgmt["provider"] == "redfish" {
		if id := str(mgmt, "resource_id"); id != "" {
			return id
		}
		if uuid := str(mgmt, "system_uuid"); uuid != "" {
			return "redfish:" + strings.ToLower(uuid)
		}
	}
	return str(row, "serial")
}
func features(row object) (map[string]bool, bool) {
	caps := map[string]bool{}
	mgmt := obj(row["management"])
	online := mgmt["reachable"] == true
	if links, has := row["links"]; has {
		if obj(links) == nil {
			return caps, false
		}
		for _, raw := range obj(links) {
			link := obj(raw)
			state := str(link, "state")
			names, ok := link["capabilities"].([]any)
			if !ok || !one(state, "connected", "observed", "configured", "last_seen") {
				continue
			}
			supported := false
			for _, value := range names {
				name, _ := value.(string)
				if _, ok := taskFields[name]; ok || one(name, "serial", "ssh", "adb") {
					caps[name] = true
					supported = true
				}
			}
			if state == "connected" && (supported || len(names) == 0) {
				online = true
			}
		}
	} else {
		wiring := obj(row["usb_wiring"])
		if truth(row["alive"]) {
			caps["serial"] = true
			if truth(obj(row["ssh_settings"])["saved"]) || one(strings.ToLower(str(obj(row["info"]), "sshd")), "active", "running") {
				caps["ssh"] = true
			}
		}
		if obj(wiring["adb"])["state"] == "verified" {
			caps["adb"] = true
		}
		if truth(row["flash_connected"]) || obj(wiring["flash"])["state"] == "verified" {
			caps["flash"] = true
		}
		online = online || caps["serial"] || caps["adb"] || caps["flash"]
	}
	if caps["serial"] {
		caps["board-test"], caps["identify"], caps["task-serial-log"] = true, true, true
	}
	for _, channel := range []string{"serial", "ssh", "adb"} {
		if caps[channel] {
			caps[channel+"-command"] = true
		}
	}
	return caps, online
}

// Never select a duplicate serial, even when only one of the two reports
// appears usable. A center credential is not an identity override.
func (n *Node) devices(ctx context.Context) (map[string]object, error) {
	response, err := n.request(ctx, "devices", inventoryActor, nil, nil)
	if err != nil {
		return nil, err
	}
	rows, ok := response["devices"].([]any)
	if !ok {
		return nil, issue(502, "工位清单暂时不可用")
	}
	result := map[string]object{}
	for _, raw := range rows {
		row := obj(raw)
		sn := str(row, "serial")
		if sn == "" {
			continue
		}
		if _, seen := result[sn]; seen || truth(row["identity_error"]) || obj(row["info"])["identity_status"] != "confirmed" || str(row, "connection_id") == "" || str(row, "key") == "" {
			result[sn] = nil
		} else {
			result[sn] = row
		}
	}
	maps.DeleteFunc(result, func(_ string, row object) bool { return row == nil })
	return result, nil
}
func (n *Node) owner(ctx context.Context, actor string, target object) (object, error) {
	data, err := n.request(ctx, "input-owner", actor, target, nil)
	if err != nil {
		return nil, err
	}
	value, has := data["input_owner"]
	if !has || value != nil && str(obj(value), "id") == "" {
		return nil, issue(502, "无法确认工位占用状态")
	}
	return obj(value), nil
}

func (n *Node) legacy(ctx context.Context, row, target object, caps map[string]bool) bool {
	mgmt := obj(row["management"])
	hardware, err := n.request(ctx, "hardware", inventoryActor, target, nil)
	actions, ok := hardware["actions"].([]any)
	if err == nil && ok {
		allowed, _ := mgmt["actions"].([]any)
		for _, raw := range actions {
			action, valid := raw.(string)
			if !valid || mgmt["provider"] == "redfish" && !slices.Contains(allowed, any(action)) {
				continue
			}
			name := "hardware-" + action
			if _, yes := taskFields[name]; yes {
				caps[name] = true
			}
		}
	}
	if mgmt["provider"] != "redfish" {
		flash, e := n.request(ctx, "flash-capabilities", inventoryActor, target, nil)
		if flash["supported"] == true {
			caps["flash"] = true
		} else if e != nil || truth(flash["configured"]) {
			delete(caps, "flash")
		}
	}
	return err == nil && ok
}

func (n *Node) inventory(ctx context.Context, c settings) ([]object, error) {
	rows, err := n.devices(ctx)
	if err != nil {
		return nil, err
	}
	resources := []object{}
	for _, sn := range slices.Sorted(maps.Keys(rows)) {
		if !c.shares(sn) {
			continue
		}
		row := rows[sn]
		caps, online := features(row)
		if !online {
			continue
		}
		target := pick(row, "serial", "key", "connection_id")
		available := !truth(row["busy"]) && !truth(row["operation"]) && !truth(row["input_owner"]) && !truth(row["registry_degraded"])
		if _, ok := row["links"]; !ok && !n.legacy(ctx, row, target, caps) {
			available = false
		}
		if _, ok := row["input_owner"]; !ok {
			owner, e := n.owner(ctx, inventoryActor, target)
			if e != nil || owner != nil {
				available = false
			}
		}
		model := str(obj(row["info"]), "model")
		if model == "" {
			model = str(row, "label")
		}
		if model == "" {
			model = sn
		}
		resources = append(resources, object{"id": resourceID(row), "serial": sn, "model": truncate(model, 120), "capabilities": slices.Sorted(maps.Keys(caps)), "available": available, "present": true, "connection_id": row["connection_id"]})
	}
	return resources, nil
}
