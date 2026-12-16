package stationcases

import (
	"context"
	"slices"
	"strings"

	"decklab/mcp-gateway/internal/stationconfig"
)

func checkMode(cfg object) error {
	if _, ok := cfg["mode"]; !ok {
		for _, k := range []string{"mcp_token", "agent_key", "allow_plain_mqtt"} {
			if _, has := cfg[k]; has {
				return configError
			}
		}
		return nil
	}
	if cfg["mode"] != "personal" || !strings.HasPrefix(str(cfg["node_id"]), "pc-") || len(str(cfg["node_id"])) <= 3 || len(stationconfig.ObjectAt(cfg, "slots")) == 0 {
		return configError
	}
	for k := range cfg {
		switch k {
		case "mode", "node_id", "mcp_token", "agent_key", "api_url", "broker", "username", "password", "allow_plain_mqtt", "slots", "paused_slots":
		default:
			return configError
		}
	}
	if v, has := cfg["paused_slots"]; has {
		paused, ok := v.([]any)
		if !ok {
			return configError
		}
		for _, k := range paused {
			if stationconfig.ObjectAt(cfg, "slots")[str(k)] == nil {
				return configError
			}
		}
	}
	agent := str(cfg["agent_key"])
	if agent == "" || agent == cfg["mcp_token"] || len(agent) > 4096 || strings.ContainsFunc(agent, func(r rune) bool { return r < 33 || r > 126 }) {
		return configError
	}
	if v, ok := cfg["allow_plain_mqtt"]; ok && v != true && v != false {
		return configError
	}
	if strings.HasPrefix(strings.ToLower(str(cfg["broker"])), "tcp://") && cfg["allow_plain_mqtt"] != true {
		return configError
	}
	_, e := NewPersonal(str(cfg["api_url"]), str(cfg["mcp_token"]))
	return e
}

// LocalPersonalMapping checks the current private profile without contacting
// TitanX. An Edge can claim a local script only for its matching active slot.
func (p *Platform) LocalPersonalMapping(paths Workbench, serial string) (*Mapping, error) {
	w, e := paths.readPersonal()
	if e != nil {
		return nil, e
	}
	return p.localPersonalMapping(w, serial)
}

func (p *Platform) localPersonalMapping(w object, serial string) (*Mapping, error) {
	if serial == "" {
		return nil, configError
	}
	slots, err := p.personalSlots(w)
	if err != nil {
		return nil, err
	}
	m, found := slots[serial]
	if found && m == nil {
		return nil, &Error{409, "此板的 TitanX 接入已暂停"}
	}
	return m, nil
}

// Index by physical serial. A paused slot remains in the index with a nil
// mapping, so duplicate assignments cannot reactivate it.
func (p *Platform) personalSlots(w object) (map[string]*Mapping, error) {
	if p == nil || !p.personal || w["mode"] != "personal" {
		return nil, configError
	}
	site, e := NewPersonal(str(w["api_url"]), str(w["mcp_token"]))
	if e != nil || site.origin != p.origin || site.token != p.token {
		return nil, configError
	}
	paused, _ := w["paused_slots"].([]any)
	slots := map[string]*Mapping{}
	for k, v := range stationconfig.ObjectAt(w, "slots") {
		serial, n := str(v), positive(k, 5)
		if _, duplicate := slots[serial]; duplicate || serial == "" || n < 1 || n > 65535 || k[0] == '0' {
			return nil, configError
		}
		if slices.Contains(paused, any(k)) {
			slots[serial] = nil
			continue
		}
		code := str(w["node_id"]) + ":" + k
		selected := mapping(code, code)
		if selected == nil {
			return nil, configError
		}
		selected.serial = serial
		slots[serial] = selected
	}
	return slots, nil
}

func (p *Platform) personalMapping(ctx context.Context, w object, serial string) (*Mapping, error) {
	selected, e := p.localPersonalMapping(w, serial)
	if e != nil || selected == nil {
		return nil, e
	}
	row, e := p.personalBoard(ctx, selected)
	if e != nil {
		return nil, e
	}
	selected.model = strings.TrimSpace(str(row["model"]))
	_, selected.pcFromList = row["capabilities"]
	selected.pcShell = p.personalPCShell(ctx, row)
	selected.DeviceState = personalDeviceState(row)
	return selected, nil
}

func personalDeviceState(row object) string {
	if row["online"] != true {
		return "offline"
	}
	// Older services omit present. A current explicit negative is binding.
	if row["present"] == false {
		return "unbound"
	}
	switch state := str(row["state"]); state {
	case "idle", "offline", "unbound", "reserved", "busy", "running", "flashing", "error":
		return state
	}
	return "unknown"
}

func (p *Platform) personalPCShell(ctx context.Context, row object) bool {
	// An explicit capability list (even empty) is authoritative. Older
	// services omit both capabilities and presence on the personal list.
	if raw, supplied := row["capabilities"]; supplied {
		caps, _ := raw.([]any)
		return row["present"] == true && slices.Contains(caps, any("decklab-pc-shell-v1"))
	}
	if present, supplied := row["present"]; supplied && present != true {
		return false
	}
	return p.LocalPCShell != nil && personalDeviceState(row) == "idle" &&
		p.LocalPCShell(ctx, str(row["boardSn"]), str(row["deviceCode"]))
}

func (p *Platform) personalBoard(ctx context.Context, m *Mapping) (object, error) {
	rows, e := p.PersonalDevices(ctx)
	if e != nil {
		return nil, e
	}
	for _, row := range rows {
		if row["deviceCode"] == m.Device && row["boardSn"] == m.serial {
			return row, nil
		}
	}
	return nil, &Error{409, "TitanX 个人设备的节点、槽位和板号尚未匹配，请检查节点令牌与上报状态"}
}
