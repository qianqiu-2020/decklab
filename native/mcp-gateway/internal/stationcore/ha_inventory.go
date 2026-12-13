//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/esphomeboard"
	"decklab/mcp-gateway/internal/homeassistant"
)

var (
	haController = regexp.MustCompile("^[a-zA-Z0-9_-]{1,100}$")
	haKey        = regexp.MustCompile("^[a-zA-Z0-9_-]{1,100}/[0-4]$")
	haAction     = regexp.MustCompile(`^(switch|button)\.[a-z0-9_]*board_([0-4])_(reset|fastboot_mode|power_on|power_off)$`)
	haPower      = regexp.MustCompile(`^button\.([a-z0-9_]*board_0_power_key)$`)
)

func normalizeHA(raw string) (string, error) {
	bad := problem(400, "请输入 Home Assistant 根地址")
	u, e := url.Parse(raw)
	if e != nil || utf8.RuneCountInString(raw) > 500 || strings.IndexFunc(raw, unicode.IsSpace) >= 0 || u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.EscapedPath() != "" && u.EscapedPath() != "/" {
		return "", bad
	}
	host := strings.ToLower(u.Hostname())
	if strings.Contains(host, ":") {
		if net.ParseIP(host) == nil {
			return "", bad
		}
		host = "[" + host + "]"
	}
	if p := u.Port(); p != "" {
		port, e := strconv.Atoi(p)
		if e != nil || port < 1 || port > 65535 {
			return "", bad
		}
		if !(port == 80 && u.Scheme == "http" || port == 443 && u.Scheme == "https") {
			host += ":" + strconv.Itoa(port)
		}
	}
	return u.Scheme + "://" + host, nil
}
func controllerPart(key string) string { p, _, _ := strings.Cut(key, "/"); return p }
func haToken(cfg object, id string) string {
	if t, ok := child(cfg, "controller_tokens")[id]; ok {
		s, _ := t.(string)
		return s
	}
	for k := range child(cfg, "slots") {
		if controllerPart(k) == id {
			return text(cfg, "secret_token")
		}
	}
	return ""
}
func activeSlot(network object, serial string) (string, string, object) {
	for u := range network {
		slots := child(network, u, "slots")
		for k := range slots {
			v := child(slots, k)
			if v["serial"] == serial && v["suspended_on"] == nil {
				return u, k, v
			}
		}
	}
	return "", "", nil
}
func haEntity(entity string) (string, string) {
	m := haAction.FindStringSubmatch(entity)
	if m == nil {
		return "", ""
	}
	switch m[3] {
	case "reset":
		return m[2], "reset"
	case "fastboot_mode":
		return m[2], "enter-download"
	}
	if m[2] == "0" {
		return "0", strings.ReplaceAll(m[3], "_", "-")
	}
	return "", ""
}

func validateWiring(doc object) error {
	bad := problem(409, "板控配置或槽位实体无效，请核对接线")
	if doc == nil {
		return bad
	}
	for _, k := range []string{"home_assistant", "boards"} {
		if _, ok := doc[k]; ok && child(doc, k) == nil {
			return bad
		}
	}
	boards := child(doc, "boards")
	wired := map[string]bool{}
	for serial := range boards {
		board := child(boards, serial)
		if board == nil {
			return bad
		}
		b := serialBinding(doc, serial)
		if b == nil {
			continue
		}
		slot, ok := boundedInt(b["slot"], 0, 3)
		key := text(b, "controller_key")
		_, allowed := b["allow_agent"].(bool)
		if !ok || !allowed || key == "" || utf8.RuneCountInString(key) > 256 || strings.IndexFunc(key, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 || !controllerID.MatchString(text(b, "controller_identity")) || !fieldsOnly(b, "controller_key", "controller_identity", "slot", "allow_agent", "provider", "fallback") {
			return bad
		}
		if wired[serialDigest(b)] {
			return problem(409, "串口控制器槽位已绑定其他板卡，请先移除原接线")
		}
		wired[serialDigest(b)] = true
		for action := range board {
			if esphomeboard.Supports(action, slot) {
				return problem(409, "这块板有其他板控配置，请先核对原配置")
			}
		}
		if b["fallback"] != nil {
			f := child(b, "fallback")
			u, e := normalizeHA(text(f, "origin"))
			if e != nil || u != f["origin"] || !fieldsOnly(f, "origin", "key") || !haKey.MatchString(text(f, "key")) || !strings.HasSuffix(text(f, "key"), "/"+strconv.Itoa(slot)) {
				return bad
			}
		}
	}
	network := child(doc, "home_assistant")
	bound, physical, assigned := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for u := range network {
		origin, e := normalizeHA(u)
		cfg := child(network, u)
		slots := child(cfg, "slots")
		if e != nil || origin != u || slots == nil || !fieldsOnly(cfg, "slots", "controller_tokens", "secret_token") {
			return bad
		}
		valid := func(token string) bool { return (homeassistant.Target{Origin: u, Token: token}).ValidInventory() }
		if _, ok := cfg["secret_token"]; ok && !valid(text(cfg, "secret_token")) {
			return bad
		}
		tokens := child(cfg, "controller_tokens")
		if _, ok := cfg["controller_tokens"]; ok && tokens == nil {
			return bad
		}
		for id := range tokens {
			if !haController.MatchString(id) || !valid(text(tokens, id)) {
				return bad
			}
		}
		for k := range slots {
			row := child(slots, k)
			serial := text(row, "serial")
			entities := child(row, "entities")
			if !haKey.MatchString(k) || haToken(cfg, controllerPart(k)) == "" || serial == "" || len(serial) > 100 || bound[serial] || physical[k] || len(entities) == 0 {
				return bad
			}
			if _, ok := row["allow_agent"].(bool); !ok {
				return bad
			}
			for _, field := range []string{"area", "name"} {
				if _, ok := row[field].(string); !ok {
					return bad
				}
			}
			if _, ok := row["suspended_on"]; ok && text(row, "suspended_on") == "" {
				return bad
			}
			for action := range entities {
				entity := text(entities, action)
				slot, expected := haEntity(entity)
				board := child(boards, serial)
				if _, ok := board[action]; ok || expected != action || slot != k[len(k)-1:] || assigned[u+"\x00"+entity] {
					return bad
				}
				assigned[u+"\x00"+entity] = true
			}
			bound[serial] = true
			physical[k] = true
		}
	}
	return validateManagedWiring(doc)
}

func readHA(ctx context.Context, origin, token string) (object, error) {
	var records [][]object
	malformed := problem(502, "Home Assistant 控制器清单格式无效，请重新检测接线")
	e := homeassistant.ReadRegistries(ctx, homeassistant.Target{Origin: origin, Token: token}, func(raw json.RawMessage) error {
		var rows []object
		if json.Unmarshal(raw, &rows) != nil || rows == nil {
			return malformed
		}
		records = append(records, rows)
		return nil
	})
	if errors.Is(e, homeassistant.ErrRegistryDenied) {
		return nil, problem(403, "Home Assistant 拒绝读取控制器清单，请检查令牌和权限")
	}
	if e != nil || len(records) != 3 {
		return nil, problem(502, "无法读取 Home Assistant 控制器清单，请检查服务和接线")
	}
	return haInventory(records[0], records[1], records[2])
}
func haInventory(areas, devices, entities []object) (object, error) {
	names := map[string]string{}
	inventory, devs := object{}, object{}
	malformed := problem(502, "Home Assistant 控制器清单格式无效，请重新检测接线")
	for _, row := range areas {
		if text(row, "area_id") == "" || row["name"] == nil {
			return nil, malformed
		}
		names[text(row, "area_id")] = text(row, "name")
	}
	for _, row := range devices {
		id := text(row, "id")
		if id == "" {
			return nil, malformed
		}
		devs[id] = row
	}
	enabled := map[string]bool{}
	for _, row := range entities {
		if row == nil {
			return nil, malformed
		}
		if row["platform"] == "esphome" && text(row, "disabled_by") == "" {
			enabled[text(row, "device_id")+"\x00"+text(row, "entity_id")] = true
		}
	}
	for _, row := range entities {
		id, entity := text(row, "device_id"), text(row, "entity_id")
		d := child(devs, id)
		if row["platform"] != "esphome" || text(row, "disabled_by") != "" || d == nil || !haController.MatchString(id) {
			continue
		}
		if entity == "" {
			return nil, malformed
		}
		slot, action := haEntity(entity)
		if action == "" {
			m := haPower.FindStringSubmatch(entity)
			if m == nil || !enabled[id+"\x00number."+m[1]+"_duration"] {
				continue
			}
			slot = "0"
		}
		k := id + "/" + slot
		item := child(inventory, k)
		if item == nil {
			area := text(row, "area_id")
			if area == "" {
				area = text(d, "area_id")
			}
			name := text(d, "name_by_user")
			if name == "" {
				name = text(d, "name")
			}
			if name == "" {
				name = id
			}
			item = object{"name": name, "area": names[area], "entities": object{}}
			inventory[k] = item
		}
		target := child(item, "entities")
		if action == "" {
			target = item
			action = "power_key"
		}
		if target[action] != nil {
			return nil, problem(409, "同一控制器槽位存在重复控制实体，请核对 Home Assistant")
		}
		target[action] = entity
	}
	return inventory, nil
}
func controllerRows(origin string, cfg, inventory object) []object {
	ids := object{}
	for id := range child(cfg, "controller_tokens") {
		ids[id] = object{}
	}
	for _, source := range []object{child(cfg, "slots"), inventory} {
		for _, k := range keys(source) {
			ids[controllerPart(k)] = source[k]
		}
	}
	rows := []object{}
	for _, id := range keys(ids) {
		v := child(ids, id)
		name := text(v, "name")
		if name == "" {
			name = id
		}
		rows = append(rows, object{"origin": origin, "id": id, "name": name, "area": text(v, "area"), "credential_saved": haToken(cfg, id) != ""})
	}
	return rows
}
