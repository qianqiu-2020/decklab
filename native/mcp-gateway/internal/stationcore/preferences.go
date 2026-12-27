//go:build decklab_registry_slice

package stationcore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationshell"
	"decklab/mcp-gateway/internal/stationtask"
)

// Label changes do not replace a connection or invalidate a log stream.
// Board reports from the original registration remain immutable.
func (b *board) name() string {
	if p := b.renamed.Load(); p != nil {
		return *p
	}
	return b.record.Label
}
func (a *attachment) attachmentName() string {
	if p := a.updatedLabel.Load(); p != nil {
		return *p
	}
	return a.label
}

type preferences struct {
	config      stationtask.PreferenceConfig
	connections map[string]stationtask.PreferenceConnection
	conflicts   []string
	guard       string
}

func (p preferences) revision() string {
	return stationconfig.Digest([]any{p.config, p.connections, p.conflicts})
}
func (s *Station) loadPreferences(r request) (preferences, error) {
	reply, err := s.registry.Preferences(r.ctx, stationtask.PreferenceRequest{Action: "read"})
	if err != nil {
		return preferences{}, err
	}
	saved := reply.Snapshot
	ports := map[string]stationtask.PreferenceConnection{}
	rows, _ := s.views()
	for _, v := range rows {
		if v.live() {
			ports[v.a.port.Key] = stationtask.PreferenceConnection{ConnectionID: v.a.id, Serial: v.serial()}
		}
	}
	return preferences{saved.Configuration, ports, saved.Conflicts, saved.Guard}, nil
}

func probeSetting(v any) (json.RawMessage, error) {
	o, ok := v.(object)
	if !ok {
		return nil, problem(400, "探测设置仅支持 mode 和 command")
	}
	for k := range o {
		if k != "mode" && k != "command" {
			return nil, problem(400, "探测设置仅支持 mode 和 command")
		}
	}
	mode, cmd := "linux", ""
	if _, set := o["mode"]; set {
		mode = text(o, "mode")
	}
	if x, set := o["command"]; set {
		cmd, ok = x.(string)
		if !ok {
			return nil, problem(400, "探测命令须为文本")
		}
	}
	if !validProbe(mode, cmd) {
		return nil, problem(400, "探测模式或命令无效")
	}
	return json.Marshal(object{"mode": mode, "command": cmd})
}

func (p *preferences) merge(raw any) (stationtask.PreferenceRequest, []string, error) {
	req := stationtask.PreferenceRequest{Action: "check", Guard: p.guard, Boards: map[string]stationtask.PreferenceBoard{}, Ports: map[string]stationtask.PreferencePort{}}
	changes := []string{}
	patch, ok := raw.(object)
	invalid := problem(400, "设备偏好字段无效")
	if !ok || patch["version"] != json.Number("1") {
		return req, nil, problem(400, "设备偏好格式必须为 version 1")
	}
	for k := range patch {
		if k != "version" && k != "ports" && k != "boards" {
			return req, nil, invalid
		}
	}
	for _, group := range []string{"boards", "ports"} {
		raw, found := patch[group]
		if !found {
			continue
		}
		items, ok := raw.(object)
		if !ok || len(items) > 4096 {
			return req, nil, invalid
		}
		for _, key := range slices.Sorted(maps.Keys(items)) {
			fields, ok := items[key].(object)
			if !ok || key == "" || len(key) > 2048 || strings.ContainsFunc(key, func(c rune) bool { return c < 32 }) {
				return req, nil, invalid
			}
			for k := range fields {
				if k != "label" && (group != "ports" || k != "probe") {
					return req, nil, invalid
				}
			}
			label, assigned := fields["label"]
			name, _ := label.(string)
			if assigned && (group == "boards" || label != nil) && !stationtask.ValidLabel(name) {
				return req, nil, problem(400, "标签须为 1–64 位字母、数字、点、下划线或连字符，首位为字母或数字")
			}
			if group == "boards" {
				board, found := p.config.Boards[key]
				if !found || len(key) > 100 {
					return req, nil, problem(400, "配置包含尚未登记的板卡，请先识别，或移除该项")
				}
				if !assigned || name == board.Label {
					continue
				}
				board.Label = name
				p.config.Boards[key] = board
				req.Boards[key] = board
			} else {
				before := p.config.Ports[key]
				port := before
				if assigned {
					port.Label = optional(name)
				}
				if probe, set := fields["probe"]; set {
					port.Probe = nil
					if probe != nil {
						v, err := probeSetting(probe)
						if err != nil {
							return req, nil, err
						}
						port.Probe = v
					}
				}
				if reflect.DeepEqual(before, port) || bytes.Equal(stationconfig.Canonical(before), stationconfig.Canonical(port)) {
					continue
				}
				if port.Label == nil && port.Probe == nil {
					delete(p.config.Ports, key)
				} else {
					p.config.Ports[key] = port
				}
				req.Ports[key] = port
			}
			changes = append(changes, group+":"+key)
		}
	}
	labels := map[string]bool{}
	for _, b := range p.config.Boards {
		if labels[b.Label] {
			return req, nil, problem(400, "板卡标签冲突，请为每块板设置不同标签")
		}
		labels[b.Label] = true
	}
	if len(stationconfig.Canonical(p.config)) > 1<<20 {
		return req, nil, problem(400, "设备偏好超过 1 MiB")
	}
	return req, changes, nil
}

var clientSyntax = regexp.MustCompile(`^[A-Za-z0-9_-]{0,80}$`)

func (s *Station) preferences(r request) (object, error) {
	probe := r.path == "probe-settings" && caseAgent.MatchString(r.actor) && r.boardMaintainer()
	if probe {
		if r.connection != "" || r.data == nil && r.q.Get("connection_id") == "" || r.data != nil &&
			(r.maintainerScope != "all" || text(r.data, "connection_id") == "" || r.data["mode"] != "manual" && r.data["mode"] != "linux" || text(r.data, "command") != "" || r.data["read"] != nil) {
			return nil, problem(403, "修改探测方式需要全设备维护授权和当前连接，自定义命令仅限主用户")
		}
	} else if actor, ok := r.data["actor"]; r.actor != "web" || r.connection != "" || r.generation != 0 || ok && actor != "web" {
		return nil, problem(403, "设备偏好仅限主访问身份")
	}
	if !clientSyntax.MatchString(r.client) {
		return nil, problem(400, "invalid client_id")
	}
	if value, exists := r.data["client_id"]; exists && value != r.client {
		return nil, problem(400, "invalid client_id")
	}
	if r.path == "probe-settings" {
		// Read the snapshot without waiting for unrelated serial readers to
		// retire. Bound both registry lookups together, never a dispatched write.
		if r.data == nil || r.data["read"] == true {
			ctx, cancel := context.WithTimeout(r.ctx, 3*time.Second)
			defer cancel()
			r.ctx = ctx
			data, err := s.probeSettings(r)
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return nil, problem(503, "工位读取探测设置超时，请稍后重新读取。")
			}
			return data, err
		}
		// Allow a routine device poll to finish. Only the wait is bounded;
		// probeSettings will re-select the connection and save once.
		ctx, cancel := context.WithTimeout(r.ctx, 150*time.Millisecond)
		err := s.lockScan(ctx)
		cancel()
		if err != nil {
			return nil, problem(423, "工位正在更新设备，未保存探测设置。请稍后重试。")
		}
		defer s.scan.Unlock()
		return s.probeSettings(r)
	}
	s.scan.Lock()
	defer s.scan.Unlock()
	p, e := s.loadPreferences(r)
	if e != nil {
		return nil, e
	}
	revision := p.revision()
	if r.data == nil {
		return object{"configuration": p.config, "connections": p.connections, "revision": revision}, nil
	}
	action := text(r.data, "action")
	if action != "preview" && action != "save" {
		return nil, problem(400, "未知设备偏好操作")
	}
	if text(r.data, "revision") != revision {
		return nil, problem(409, "设备偏好或连接已变化，请重新加载")
	}
	q, changed, e := p.merge(r.data["configuration"])
	if e != nil {
		return nil, e
	}
	if action == "save" {
		if e = s.savePreferences(r, p, q); e != nil {
			return nil, e
		}
		revision = p.revision()
	} else if _, e = s.registry.Preferences(r.ctx, q); e != nil {
		return nil, e
	}
	return object{"preview": action == "preview", "changes": changed, "revision": revision, "configuration": p.config}, nil
}

func (s *Station) savePreferences(r request, p preferences, q stationtask.PreferenceRequest) error {
	if s.degrading() {
		return stationtask.ErrRegistryLost
	}
	q.Action = "apply"
	q.ClientID = r.client
	proof, e := r.proof()
	if e != nil {
		return e
	}
	q.Proof = proof
	q.Connections = map[string]stationtask.PreferenceConnection{}
	rows, _ := s.views()
	for _, v := range rows {
		if v.a == nil {
			continue
		}
		path := v.a.port.Key
		_, byPort := q.Ports[path]
		_, byBoard := q.Boards[v.serial()]
		if !byPort && !byBoard {
			continue
		}
		a := v.a
		if !a.write.TryLock() {
			return problem(423, "设备操作仍在进行中")
		}
		defer a.write.Unlock()
		if a.operation.Load() != nil {
			return problem(423, "设备操作仍在进行中")
		}
		if owner := a.input.owner(); owner != nil && !r.owns(owner) {
			return problem(423, "串口输入已被占用")
		}
		if !s.current(v) || p.connections[path].ConnectionID != a.id || p.connections[path].Serial != v.serial() {
			return problem(409, "设备偏好或连接已变化，请重新加载")
		}
		q.Connections[path] = p.connections[path]
	}
	if q.Origin != "" && len(q.Connections) == 0 {
		return problem(409, "连接已变化，请刷新后重试")
	}
	if _, e = s.registry.Preferences(r.ctx, q); e != nil {
		return e
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for serial, item := range q.Boards {
		if b := s.boards[serial]; b != nil {
			b.renamed.Store(&item.Label)
		}
	}
	for path, item := range q.Ports {
		if a := s.ports[path]; a != nil {
			if q.Origin == "" {
				name := ""
				if item.Label != nil {
					name = *item.Label
				}
				a.updatedLabel.Store(&name)
			}
			a.probeEdited.Store(true)
			profile := s.localProfile(a.serial(), path)
			if item.Probe != nil {
				var probe struct{ Mode, Command string }
				if json.Unmarshal(item.Probe, &probe) == nil {
					profile.probe = probe.Mode
					profile.command = probe.Command
					profile.automatic = profile.automatic && probe.Mode == "linux"
				}
			}
			if a.portID != "" {
				profile.probe, profile.command, profile.automatic = "manual", "", false
			}
			a.profile.Store(&profile)
		}
	}
	return nil
}

func (s *Station) probeSettings(r request) (object, error) {
	v, e := r.target(s)
	if e != nil {
		return nil, e
	}
	if !v.live() {
		return nil, problem(409, "连接已变化，请刷新后重试")
	}
	if r.data != nil && r.data["read"] != true {
		if v.byPort() {
			return nil, portModeIdentityError()
		}
		if text(r.data, "connection_id") != v.a.id {
			return nil, problem(409, "连接已变化，请刷新后重试")
		}
		raw := object{"mode": r.data["mode"]}
		if cmd, exists := r.data["command"]; exists {
			raw["command"] = cmd
		}
		probe, err := probeSetting(raw)
		if err != nil {
			return nil, err
		}
		p, err := s.loadPreferences(r)
		if err != nil {
			return nil, err
		}
		q := stationtask.PreferenceRequest{Guard: p.guard, Origin: "probe-settings", Ports: map[string]stationtask.PreferencePort{v.a.port.Key: {Probe: probe}}}
		if err = s.savePreferences(r, p, q); err != nil {
			return nil, err
		}
	}
	base, e := s.readProfile(r.ctx, v)
	if e != nil {
		return nil, e
	}
	login, family, e := s.loginProfile(r.ctx, v, base)
	if e != nil {
		return nil, e
	}
	if !s.current(v) {
		return nil, problem(409, "连接已变化，请刷新后重试")
	}
	result := object{
		"mode": base.probe, "command": base.command, "connection_id": v.a.id,
		"default_command": stationshell.Probe, "login_os_family": family,
		"console_login_source": login.consoleSource, "console_login_override": login.console.override,
	}
	if r.actor != "web" {
		delete(result, "command")
		delete(result, "default_command")
	}
	return result, nil
}

func (s *Station) rename(r request) (object, error) {
	s.scan.Lock()
	defer s.scan.Unlock()
	v, err := r.target(s)
	if err != nil {
		return nil, err
	}
	if r.actor != "web" && (!r.boardMaintainer() || r.connection != "" || !v.live() || v.serial() == "" || r.data["serial"] != v.serial() || r.data["connection_id"] != v.connection()) {
		return nil, problem(403, "修改标签需要已核实板卡的板卡维护授权")
	}
	if r.connection != "" {
		return nil, problem(403, "修改标签需要已核实板卡的板卡维护授权")
	}
	if !s.current(v) || r.data["serial"] != nil && r.data["serial"] != v.serial() || r.data["connection_id"] != nil && r.data["connection_id"] != v.connection() {
		return nil, problem(409, "设备身份已变化，请刷新后修改标签")
	}
	label := text(r.data, "label")
	q := stationtask.IdentityRequest{Action: "rename", Serial: v.serial(), ConnectionID: optional(v.connection()), Label: &label, Actor: r.metadataActor()}
	if v.b == nil {
		if !v.live() || r.data["serial"] != "" || r.data["connection_id"] != v.connection() {
			return nil, problem(409, "串口连接已变化，请刷新后修改标签")
		}
		q.Action, q.Path = "rename-attachment", v.a.port.Key
	}
	reply, e := s.registry.Identity(r.ctx, q)
	if e != nil {
		var failure *stationtask.QueueFailure
		if errors.As(e, &failure) && failure.Status == 400 {
			return nil, problem(409, failure.Detail)
		}
		if !errors.Is(e, stationtask.ErrRegistryLost) {
			return nil, e
		}
	}
	if e != nil || v.b == nil && reply.Label != label || v.b != nil && (reply.Board == nil || reply.Board.Serial != v.serial() || reply.Board.Label != label) {
		return object{"code": "device-label-outcome-unknown"}, problem(503, "标签保存结果未知，请刷新设备列表核对")
	}
	attachment := ""
	if v.b == nil {
		v.a.updatedLabel.Store(&label)
		attachment = label
	} else {
		v.b.renamed.Store(&label)
	}
	return object{"label": label, "device_key": v.key(), "serial": v.serial(), "attachment_label": attachment}, nil
}
