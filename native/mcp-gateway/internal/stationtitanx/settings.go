package stationtitanx

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationcases"
	"decklab/mcp-gateway/internal/stationrelease"
)

const configLimit = 65536

func (s Station) initialize(ctx context.Context, cfg, previous object) error {
	if cfg == nil {
		return bad("工位配置字段无效")
	}
	if personal(cfg) {
		for k := range cfg {
			switch k {
			case "mode", "api_url", "broker", "username", "password", "agent_key", "mcp_token", "allow_plain_mqtt", "slots":
			default:
				return bad("个人工位配置字段无效")
			}
		}
		// The TitanX account page copies the complete MCP endpoint.
		cfg["api_url"] = personalSite(str(cfg["api_url"]))
		site, err := stationcases.NewPersonal(str(cfg["api_url"]), str(cfg["mcp_token"]))
		if err != nil {
			return bad("请检查 TitanX HTTPS 地址与 MCP 个人密钥")
		}
		cfg["node_id"] = personalID(machineIdentity(), site.Fingerprint())
	} else {
		for k := range cfg {
			switch k {
			case "node_id", "broker", "username", "password", "api_url", "api_token", "lab_id", "project", "projects", "web_origin", "accept_dispatch", "slots", "first_com":
			default:
				return bad("工位配置字段无效")
			}
		}
	}
	if _, e := connection(cfg); e != nil {
		return e
	}
	slots, _, e := current(cfg, nil)
	if e != nil {
		return e
	}
	if len(slots) == 0 {
		return bad("请选择板卡，并为每块板分配唯一槽位")
	}
	if v, ok := cfg["projects"]; ok {
		if obj(v) == nil {
			return bad("请填写板卡项目类型")
		}
		for k, p := range obj(v) {
			if slots[k] == nil || !text(p, 80) {
				return bad("请填写板卡项目类型")
			}
		}
	}
	if !personal(cfg) {
		if e = enrollmentValid(cfg); e != nil {
			return e
		}
	}
	boards, e := s.inventory(ctx)
	if e != nil {
		return e
	}
	for _, sn := range slots {
		if !slices.ContainsFunc(boards, func(b object) bool { return b["serial"] == sn }) {
			return conflict("板卡身份已变化，请关闭并重新打开初始化窗口")
		}
	}
	if personal(cfg) {
		if previous != nil {
			if e = s.profileIdle(boards, affected(cfg, slots, nil), previous); e != nil {
				return e
			}
		}
		if _, e = s.personalDevices(ctx, cfg); e != nil {
			return e
		}
	} else {
		if e = s.validateLab(ctx, cfg); e != nil {
			return e
		}
		p, e := s.platform(cfg)
		if e != nil {
			return e
		}
		a, e := readArchive(ctx, p, cfg, false)
		if e != nil {
			return e
		}
		if e = a.available(cfg, slots); e != nil {
			return e
		}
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
	if doc, _, e := s.Read(); e != nil || revision(doc) != revision(previous) {
		return changed
	}
	path := s.ConfigPath()
	if personal(cfg) {
		path = s.PersonalPath()
	}
	if e = os.Link(f.Name(), path); errors.Is(e, os.ErrExist) {
		return changed
	}
	return e
}
func (s Station) changeConnection(ctx context.Context, cfg, extra, changes object) error {
	invalid := bad("工位连接字段无效")
	if len(changes) == 0 {
		return invalid
	}
	for k, v := range changes {
		if personal(cfg) {
			switch k {
			case "mcp_token", "agent_key", "username", "password", "broker", "allow_plain_mqtt":
			default:
				return invalid
			}
		} else if k == "agent_key" || k == "mcp_token" || k == "allow_plain_mqtt" {
			return invalid
		}
		switch k {
		case "agent_key", "mcp_token", "broker", "username", "password", "api_token", "api_url", "project":
			if value, ok := v.(string); !ok || utf8.RuneCountInString(value) > 4096 {
				return invalid
			}
		case "allow_plain_mqtt":
			if _, ok := v.(bool); !ok {
				return invalid
			}
		case "lab_id", "accept_dispatch":
		default:
			return invalid
		}
	}
	if url, ok := changes["api_url"]; ok && url != cfg["api_url"] && str(changes["api_token"]) == "" {
		return bad("更换平台地址时请填写该平台的令牌")
	}
	if broker, ok := changes["broker"]; ok && broker != cfg["broker"] && str(cfg["password"]) != "" && changes["password"] == nil {
		return bad("更换 MQTT 地址时请重新填写该地址的密码")
	}
	if personal(cfg) && changes["broker"] != nil && changes["broker"] != cfg["broker"] && str(changes["agent_key"]) == "" {
		return bad("更换 MQTT 地址时请重新填写节点令牌")
	}
	candidate := maps.Clone(cfg)
	maps.Copy(candidate, changes)
	if _, e := connection(candidate); e != nil {
		return e
	}
	if num(cfg["lab_id"]) > 0 && str(cfg["api_url"]) != "" && (cfg["lab_id"] != candidate["lab_id"] || cfg["api_url"] != candidate["api_url"]) {
		return conflict("已绑定实验室的工位不能直接更换实验室或平台")
	}
	if personal(candidate) {
		if _, e := s.personalDevices(ctx, candidate); e != nil {
			return e
		}
	} else if e := s.validateLab(ctx, candidate); e != nil {
		return e
	}
	if extra["connection"] == nil {
		extra["connection"] = object{}
	}
	if obj(extra["connection"]) == nil {
		return invalidState
	}
	maps.Copy(obj(extra["connection"]), changes)
	maps.Copy(cfg, changes)
	return nil
}
func (s Station) update(ctx context.Context, payload, cfg, extra object) error {
	if cfg == nil || payload["revision"] != revision(cfg) {
		return changed
	}
	state, e := load(s.stateFor(cfg))
	if e != nil {
		return e
	}
	slots, applied, e := current(cfg, state)
	if e != nil {
		return e
	}
	if extra == nil {
		extra = object{"station": stationcases.StationKey(cfg), "original_slots": slots, "boards": object{}}
	}
	set := affected(cfg, slots, applied)
	op := str(payload["operation"])
	if payload["action"] == "titanx-add-board" {
		op = "add"
	} else if op == "add" {
		return bad("未知的工位操作")
	}
	boards, e := s.inventory(ctx)
	if e != nil {
		return e
	}
	sn := str(payload["serial"])
	k := number(num(payload["slot"])).String()
	switch op {
	case "add":
		if str(payload["node_id"]) != cfg["node_id"] || !personal(cfg) && (num(cfg["lab_id"]) < 1 || num(payload["lab_id"]) != num(cfg["lab_id"])) {
			return changed
		}
		if !personal(cfg) && !text(payload["project"], 80) {
			return bad("请填写板卡项目类型")
		}
		if len(slots) == 0 {
			return conflict("请等待原工位完成首次板号绑定后再添加板卡")
		}
		if !slices.ContainsFunc(boards, func(b object) bool { return b["serial"] == sn }) {
			return conflict("板卡身份已变化，请刷新后重新选择")
		}
		if contains(slots, sn) {
			return conflict("此板已分配，请刷新查看登记状态")
		}
		if intKey(k) < 1 || !personal(cfg) && num(payload["com"]) < 1 || !text(sn, 128) {
			return bad("请填写有效的板号与 COM")
		}
		set[sn] = true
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
		if op == "pause" && !personal(cfg) {
			j, e := s.pending()
			if e != nil {
				return e
			}
			if num(obj(j["record"])["remoteCom"]) == com(cfg, k) {
				return conflict("此板的档案提交正在回查，确认后可暂停")
			}
		}
		if op == "pause" {
			paused[k] = true
		} else {
			delete(paused, k)
		}
		extra["paused_slots"] = append([]string{}, ordered(paused)...)
	case "disconnect":
		if !personal(cfg) || s.RevokePersonal == nil {
			return bad("仅可清空个人接入")
		}
		if e = localIdle(boards, set); e != nil {
			return e
		}
		if e = s.RevokePersonal(ctx, str(cfg["node_id"])); e != nil {
			return e
		}
		return os.Remove(s.PersonalPath())
	case "connection":
		if e = s.changeConnection(ctx, cfg, extra, obj(payload["connection"])); e != nil {
			return e
		}
	case "retry":
		if personal(cfg) {
			return bad("个人工位无需实验室登记")
		}
	default:
		return bad("未知的工位操作")
	}
	a, e := s.idle(ctx, cfg, slots, boards, set)
	if e != nil {
		return e
	}
	if op == "add" && personal(cfg) {
		if nextPersonalSlot(slots) != payload["slot"] {
			return changed
		}
		obj(cfg["slots"])[k] = sn
	} else if op == "add" {
		if a.own == nil {
			return conflict("请等待原工位完成节点登记")
		}
		for _, rows := range [][]object{a.boards, a.other, a.reports} {
			if slices.ContainsFunc(rows, func(r object) bool { return r["decklabSerial"] == sn }) {
				return conflict("TitanX 中已有此板号，请核对原登记")
			}
		}
		if a.next(cfg, slots, intKey(k)) != payload["slot"] || num(payload["com"]) != com(cfg, k) {
			return conflict("可用槽位或 COM 已变化，请刷新后重新确认")
		}
		obj(extra["boards"])[k] = object{"serial": sn, "project": strings.TrimSpace(str(payload["project"]))}
	} else if op == "retry" {
		if e = s.retry(cfg, slots, a); e != nil {
			return e
		}
	}
	if personal(cfg) {
		if paused, changed := extra["paused_slots"]; changed {
			cfg["paused_slots"] = paused
		}
		return save(s.PersonalPath(), cfg, configLimit)
	}
	return save(s.Additions(), extra, configLimit)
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
		name, _ := os.Hostname()
		result := object{"configured": false, "node_id": name, "boards": boards, "personal_supported": true}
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
			if _, err := stationcases.NewPlatform(site, "validate"); err == nil {
				result["api_url"] = site
			}
		}
		if broker := address("DECKLAB_TITANX_BROKER"); broker != "" {
			if _, err := connection(object{"node_id": "validate", "broker": broker}); err == nil {
				result["broker"] = broker
			}
		}
		previewPersonalNode(result)
		return result, nil
	}
	state, e := load(s.stateFor(cfg))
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
	result := object{"configured": true, "node_id": cfg["node_id"], "lab_id": cfg["lab_id"], "slots": slots, "first_com": first(cfg), "applied_slots": applied, "revision": revision(cfg), "paused_slots": pausedSlots(cfg), "connection": filter(cfg, "api_url", "broker", "username", "lab_id", "project", "accept_dispatch"), "worker_state": s.State(ctx)}
	if personal(cfg) {
		result["personal"] = true
		if previous, _, err := s.ReadLab(); err == nil && previous != nil {
			result["has_lab"] = true
		}
		result["connection"] = filter(cfg, "mode", "api_url", "broker", "username", "allow_plain_mqtt")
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
	if check {
		if initial, err := s.status(ctx, nil, false); err == nil {
			initial["replace_revision"] = revision(cfg)
			if initial["api_url"] == nil {
				initial["api_url"] = cfg["api_url"]
				previewPersonalNode(initial)
			}
			if initial["broker"] == nil {
				initial["broker"] = cfg["broker"]
			}
			result["personal_setup"] = initial
			result["boards"] = initial["boards"]
		}
	}
	if str(cfg["api_url"]) != "" {
		if _, e := s.platform(cfg); e != nil {
			return nil, invalidState
		}
		result["enrollment"] = s.pendingStatus(cfg, slots)
	}
	if check && num(cfg["lab_id"]) >= 1 {
		if e = s.inspect(ctx, cfg, slots, result); e != nil {
			result["platform_error"] = "暂时无法读取 TitanX 档案，请检查平台连接与账号权限"
		}
	}
	return result, nil
}
func (s Station) inspect(ctx context.Context, cfg, slots, result object) error {
	if labs, e := s.labs(ctx, cfg); e == nil {
		result["lab_name"] = ""
		for _, lab := range labs {
			if lab["id"] == cfg["lab_id"] {
				result["lab_name"] = lab["name"]
				break
			}
		}
	}
	p, e := s.platform(cfg)
	if e != nil {
		return e
	}
	a, e := readArchive(ctx, p, cfg, len(slots) > 0)
	if e != nil {
		return e
	}
	registered, reported, states := []string{}, []string{}, object{}
	result["registered"], result["board_states"] = registered, states
	if a.own == nil {
		return nil
	}
	result["platform_state"] = str(a.own["state"])
	if len(slots) > 0 {
		result["next_slot"] = a.next(cfg, slots, 1)
		result["default_project"] = cfg["project"]
		boards, ok := result["boards"].([]object)
		if !ok {
			return unavailable
		}
		result["available_boards"] = slices.DeleteFunc(slices.Clone(boards), func(b object) bool { return contains(slots, str(b["serial"])) })
	}
	pending := obj(result["enrollment"])
	if pending["node"] == true {
		result["enrollment"] = nil
	}
	for _, k := range ordered(slots) {
		sn := str(slots[k])
		if live, e := a.live(cfg, k, sn); e == nil && live != nil {
			reported = append(reported, k)
		}
		if b, e := a.registered(cfg, k, sn); e == nil && b != nil {
			registered = append(registered, sn)
			states[sn] = str(b["state"])
			if pending["slot"] == k {
				result["enrollment"] = nil
			}
		}
	}
	result["registered"], result["reported_slots"] = registered, reported
	return nil
}
func (s Station) Request(ctx context.Context, payload object) (object, error) {
	action := str(payload["action"])
	if action == "titanx-labs" {
		cfg := payload
		if v, ok := payload["use_saved"]; ok {
			saved, ok := v.(bool)
			_, url := payload["api_url"]
			_, token := payload["api_token"]
			if !ok || saved && (url || token) {
				return nil, bad("读取实验室时请选择使用已保存配置或填写平台凭据")
			}
			if saved {
				var e error
				cfg, _, e = s.Read()
				if e != nil {
					return nil, e
				}
				if cfg == nil {
					return nil, conflict("请先在网页完成 TitanX 工位配置")
				}
			}
		}
		labs, e := s.labs(ctx, cfg)
		if e != nil {
			return nil, e
		}
		return object{"labs": labs}, nil
	}
	if action == "titanx-status" {
		cfg, _, e := s.Read()
		if e != nil {
			return nil, e
		}
		return s.status(ctx, cfg, true)
	}
	if e := s.write(ctx, payload); e != nil {
		return nil, e
	}
	cfg, _, e := s.Read()
	if e != nil || cfg == nil && payload["operation"] != "disconnect" {
		return nil, &Error{Status: 503, Message: "请刷新页面核对工位配置是否生效"}
	}
	result, e := s.status(ctx, cfg, false)
	if e != nil {
		return nil, &Error{Status: 503, Message: "请刷新页面核对工位配置是否生效"}
	}
	return result, nil
}

func (s Station) write(ctx context.Context, payload object) error {
	lock, e := s.lock(ctx)
	if e != nil {
		return e
	}
	defer lock.Close()
	cfg, extra, e := s.Read()
	if e != nil {
		return e
	}
	switch payload["action"] {
	case "titanx-initialize":
		next := obj(payload["configuration"])
		if cfg != nil && (!personal(next) || personal(cfg) || payload["revision"] != revision(cfg)) {
			return conflict("此工位已有接入配置，请刷新查看状态")
		}
		if cfg == nil && payload["revision"] != nil {
			return changed
		}
		return s.initialize(ctx, next, cfg)
	case "titanx-maintain", "titanx-add-board":
		return s.update(ctx, payload, cfg, extra)
	default:
		return bad("未知的工位操作")
	}
}
