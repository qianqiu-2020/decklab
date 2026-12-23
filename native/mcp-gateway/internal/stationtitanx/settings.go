package stationtitanx

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationcases"
	"decklab/mcp-gateway/internal/stationrelease"
)

const configLimit = 65536

func (s Station) initialize(ctx context.Context, cfg object) error {
	if !personal(cfg) {
		return bad("请使用 TitanX 个人设备接入")
	}
	for k := range cfg {
		switch k {
		case "mode", "api_url", "broker", "username", "password", "agent_key", "mcp_token", "allow_plain_mqtt", "slots":
		default:
			return bad("个人工位配置字段无效")
		}
	}
	// The TitanX account page copies the complete MCP endpoint.
	cfg = maps.Clone(cfg)
	cfg["api_url"] = personalSite(str(cfg["api_url"]))
	site, err := stationcases.NewPersonal(str(cfg["api_url"]), str(cfg["mcp_token"]))
	if err != nil {
		return bad("请检查 TitanX HTTPS 地址与 MCP 个人密钥")
	}
	cfg["node_id"] = personalID(machineIdentity(), site.Fingerprint())
	if _, e := connection(cfg); e != nil {
		return e
	}
	slots, _, e := current(cfg, nil)
	if e != nil {
		return e
	}
	checkSelection := func() error {
		boards, err := s.inventory(ctx)
		if err != nil {
			return err
		}
		for _, sn := range slots {
			if !slices.ContainsFunc(boards, func(b object) bool { return b["serial"] == sn }) {
				return conflict("板卡身份已变化，请关闭并重新打开初始化窗口")
			}
		}
		return localIdle(boards, affected(cfg, slots, nil))
	}
	if e = checkSelection(); e != nil {
		return e
	}
	if e = s.checkPersonalSlots(ctx, cfg, slots); e != nil {
		return e
	}
	// A platform round trip can outlast a reconnect or a new task admission.
	if e = checkSelection(); e != nil {
		return e
	}
	// Publish a complete private file only if the station is still unconfigured.
	b, e := json.Marshal(cfg)
	if e != nil || len(b) > configLimit {
		return bad("工位配置过大")
	}
	f, e := os.CreateTemp(s.GUI, ".titanx-*")
	if e != nil {
		return invalidState
	}
	defer os.Remove(f.Name())
	_, e = f.Write(b)
	if e == nil {
		e = f.Sync()
	}
	if closeErr := f.Close(); e != nil || closeErr != nil {
		return invalidState
	}
	if e = os.Link(f.Name(), s.PersonalPath()); errors.Is(e, os.ErrExist) {
		return changed
	}
	return e
}

func (s Station) changeConnection(ctx context.Context, cfg, changes object) error {
	invalid := bad("工位连接字段无效")
	if len(changes) == 0 {
		return invalid
	}
	for k, v := range changes {
		switch k {
		case "agent_key", "mcp_token", "broker", "username", "password":
			if value, ok := v.(string); !ok || utf8.RuneCountInString(value) > 4096 {
				return invalid
			}
		case "allow_plain_mqtt":
			if _, ok := v.(bool); !ok {
				return invalid
			}
		default:
			return invalid
		}
	}
	if broker, ok := changes["broker"]; ok && broker != cfg["broker"] {
		if str(cfg["password"]) != "" && changes["password"] == nil {
			return bad("更换 MQTT 地址时请重新填写该地址的密码")
		}
		if str(changes["agent_key"]) == "" {
			return bad("更换 MQTT 地址时请重新填写节点令牌")
		}
	}
	maps.Copy(cfg, changes)
	if _, err := connection(cfg); err != nil {
		return err
	}
	_, err := s.personalDevices(ctx, cfg)
	return err
}

func (s Station) update(ctx context.Context, payload, cfg object) error {
	if cfg == nil || payload["revision"] != revision(cfg) {
		return changed
	}
	state, e := load(s.personalState())
	if e != nil {
		return e
	}
	slots, applied, e := current(cfg, state)
	if e != nil {
		return e
	}
	set := affected(cfg, slots, applied)
	op := str(payload["operation"])
	if payload["action"] == "titanx-add-board" {
		for k := range payload {
			switch k {
			case "action", "actor", "revision", "node_id", "slot", "serial":
			case "custom_slot":
				if !s.OwnerSetup || payload[k] != true {
					return bad("请由工位主用户选择空闲槽位")
				}
			default:
				return bad("添加板卡字段无效，请刷新工位配置")
			}
		}
		op = "add"
	} else if op == "add" {
		return bad("未知的工位操作")
	}
	sn := str(payload["serial"])
	k := number(num(payload["slot"])).String()
	if op == "add" {
		if str(payload["node_id"]) != cfg["node_id"] || intKey(k) < 1 || slots[k] != nil || applied[k] != nil ||
			payload["custom_slot"] != true && nextPersonalSlot(slots) != payload["slot"] {
			return changed
		}
		if !text(sn, 128) || contains(slots, sn) || contains(applied, sn) {
			return conflict("板卡无效或已分配，请刷新查看登记状态")
		}
		if payload["custom_slot"] == true {
			if e := s.checkPersonalSlots(ctx, cfg, object{k: sn}); e != nil {
				return e
			}
		}
	}
	boards, e := s.inventory(ctx)
	if e != nil {
		return e
	}
	switch op {
	case "add":
		if !slices.ContainsFunc(boards, func(b object) bool { return b["serial"] == sn }) {
			return conflict("板卡身份已变化，请刷新后重新选择")
		}
		set[sn] = true
		slots[k] = sn
	case "pause", "resume":
		// The browser sends a slot key from Object.entries. CLI clients may use an integer.
		if key := str(payload["slot"]); intKey(key) > 0 {
			k = key
		}
		if slots[k] != sn || sn == "" {
			return conflict("板卡分配已变化，请刷新后重新选择")
		}
		if op == "resume" && !slices.ContainsFunc(boards, func(b object) bool { return b["serial"] == sn }) {
			return conflict("尚未核实该板卡的身份，请确认板号后再恢复接入")
		}
		set[sn] = true
		paused := object{}
		for _, v := range pausedSlots(cfg) {
			paused[str(v)] = true
		}
		if op == "pause" {
			paused[k] = true
		} else {
			delete(paused, k)
		}
		cfg["paused_slots"] = append([]string{}, ordered(paused)...)
	case "disconnect":
		if s.RevokePersonal == nil {
			return bad("当前工位无法撤销组件授权")
		}
		if e = localIdle(boards, set); e != nil {
			return e
		}
		if e = s.RevokePersonal(ctx, str(cfg["node_id"])); e != nil {
			return e
		}
		return os.Remove(s.PersonalPath())
	case "connection":
		if e = s.changeConnection(ctx, cfg, obj(payload["connection"])); e != nil {
			return e
		}
	default:
		return bad("未知的工位操作")
	}
	if e = localIdle(boards, set); e != nil {
		return e
	}
	return save(s.PersonalPath(), cfg, configLimit)
}

func pausedSlots(cfg object) []any {
	v, _ := cfg["paused_slots"].([]any)
	if v == nil {
		return []any{}
	}
	return v
}
func (s Station) status(ctx context.Context, cfg object, check bool) (object, error) {
	if cfg == nil {
		boards, e := s.inventory(ctx)
		if e != nil {
			return nil, e
		}
		result := object{"configured": false, "boards": boards, "personal_supported": true}
		// Only prefill validated, non-secret site addresses.
		var defaults map[string]string
		if exe, err := os.Executable(); err == nil {
			defaults = stationrelease.StationDefaults(filepath.Dir(exe))
		}
		address := func(key string) string {
			if value, ok := os.LookupEnv(key); ok {
				return value
			}
			return defaults[key]
		}
		if site := address("DECKLAB_TITANX_API_URL"); site != "" {
			if _, err := stationcases.NewPersonal(personalSite(site), "validate"); err == nil {
				result["api_url"] = personalSite(site)
			}
		}
		if broker := address("DECKLAB_TITANX_BROKER"); broker != "" {
			if _, err := mqttConfig(object{"node_id": "validate", "broker": broker}); err == nil {
				result["broker"] = broker
			}
		}
		previewPersonalNode(result)
		return result, nil
	}
	state, e := load(s.personalState())
	if e != nil {
		return nil, e
	}
	slots, applied, e := current(cfg, state)
	if e != nil {
		return nil, e
	}
	if _, e = connection(cfg); e != nil {
		return nil, invalidState
	}
	result := object{
		"configured": true, "personal": true, "node_id": cfg["node_id"], "revision": revision(cfg),
		"slots": slots, "applied_slots": applied, "paused_slots": pausedSlots(cfg), "worker_state": s.State(ctx),
		"connection": filter(cfg, "mode", "api_url", "broker", "username", "allow_plain_mqtt"),
	}
	if s.OwnerSetup {
		result["custom_slot_supported"] = true
	}
	if check {
		if e := s.inspectPersonal(ctx, cfg, slots, result); e != nil {
			result["platform_error"] = "无法核对 TitanX 个人设备，请检查 MCP 密钥和上报状态"
			if v, ok := e.(*Error); ok {
				result["platform_error"] = v.Message
			}
		}
	}
	return result, nil
}

func (s Station) Request(ctx context.Context, payload object) (object, error) {
	if payload["action"] == "titanx-status" {
		cfg, e := s.Read()
		if e != nil {
			return nil, e
		}
		return s.status(ctx, cfg, true)
	}
	cfg, e := s.write(ctx, payload)
	if e != nil {
		return nil, e
	}
	result, e := s.status(ctx, cfg, false)
	if e != nil {
		return nil, &Error{Status: 503, Message: "请刷新页面核对工位配置是否生效"}
	}
	return result, nil
}

// Read back the applied revision while holding the lock. Release it before
// querying the worker so preparation can run as soon as the file is linked.
func (s Station) write(ctx context.Context, payload object) (object, error) {
	lock, e := s.lock(ctx)
	if e != nil {
		return nil, e
	}
	defer lock.Close()
	cfg, e := s.Read()
	if e != nil {
		return nil, e
	}
	switch payload["action"] {
	case "titanx-initialize":
		if cfg != nil || payload["revision"] != nil {
			return nil, changed
		}
		e = s.initialize(ctx, obj(payload["configuration"]))
	case "titanx-maintain", "titanx-add-board":
		e = s.update(ctx, payload, cfg)
	default:
		return nil, bad("未知的工位操作")
	}
	if e != nil {
		return nil, e
	}
	cfg, e = s.Read()
	if e != nil || cfg == nil && payload["operation"] != "disconnect" {
		return nil, &Error{Status: 503, Message: "请刷新页面核对工位配置是否生效"}
	}
	return cfg, nil
}
