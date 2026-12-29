//go:build decklab_registry_slice

package stationagent

import (
	"context"
	"encoding/base64"
	"errors"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationapi"
)

// Board pins every action to one attachment, retaining only observed terminal
// ownership revisions so cleanup cannot release a newer operator's control.
type Board struct {
	ListAll                              bool
	Key, ConnectionID, Serial, Actor     string
	ShareSerial, ShareTerminal, Commands bool
	Check                                func(context.Context) error
	Request                              func(context.Context, string, Object, bool) (Object, error)
	Visual                               func(context.Context, string, Object) (Object, error)
	portUnconfirmed                      bool
	borrowed                             map[string]any
	order                                []string
}

func (b *Board) devices(ctx context.Context) ([]Object, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	res, e := b.Request(ctx, "/api/devices", nil, false)
	if e != nil {
		return nil, e
	}
	return objects(res["devices"]), nil
}
func (b *Board) selected(all []Object) Object {
	for _, v := range all {
		if v["key"] == b.Key && v["connection_id"] == b.ConnectionID && yes(v["alive"]) && (b.Serial == "" || b.Serial == v["serial"]) {
			return v
		}
	}
	return nil
}
func (b *Board) Selected(ctx context.Context) (Object, error) {
	all, e := b.devices(ctx)
	if e != nil {
		return nil, e
	}
	return b.selected(all), nil
}
func (b *Board) check(ctx context.Context) error {
	if b.Check != nil {
		return b.Check(ctx)
	}
	return ctx.Err()
}
func (b *Board) request(ctx context.Context, path string, fields Object, write bool) (Object, error) {
	data := Object{"key": b.Key, "serial": b.Serial, "connection_id": b.ConnectionID}
	maps.Copy(data, fields)
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return b.Request(ctx, "/api/"+path, data, write)
}
func problem(message string) Object { return Object{"error": message} }
func agentMessage(err error, fallback string) string {
	var f *Error
	if errors.As(err, &f) {
		return limit(f.Message, 240)
	}
	return fallback
}
func busy(v any) bool { return v != nil && v != false && v != "" && v != 0 }
func (b *Board) Call(ctx context.Context, name string, args Object) (Object, error) {
	if err := b.check(ctx); err != nil {
		return nil, err
	}
	switch name {
	case "run_board_command":
		return b.command(ctx, args), nil
	case "read_shared_terminal":
		return b.observe(ctx, args)
	case "manage_terminal_input":
		return b.manage(ctx, args)
	case "list_visual_cases", "start_visual_case_run", "get_visual_case_run":
		if b.Visual == nil {
			return nil, fail(403, "未授权的板卡工具")
		}
		return b.Visual(ctx, name, args)
	case "list_devices", "get_device_status", "read_serial":
	default:
		return nil, fail(403, "未授权的板卡工具")
	}
	all, e := b.devices(ctx)
	if e != nil {
		return nil, e
	}
	board := b.selected(all)
	if name == "list_devices" {
		if !b.ListAll && b.Serial != "" {
			all = nil
			if board != nil {
				all = []Object{board}
			}
		}
		rows := []Object{}
		for _, v := range all[:min(60, len(all))] {
			rows = append(rows, Object{"label": first(v["label"], v["hostname"], v["dev"]), "online": yes(v["alive"]), "busy": busy(v["busy"]), "selected": b.Key != "" && v["key"] == b.Key})
		}
		return Object{"devices": rows, "total": len(all)}, nil
	}
	if board == nil {
		return problem("请选择在线设备并核对当前连接"), nil
	}
	if name == "get_device_status" {
		out := Object{"online": true, "busy": busy(board["busy"]) || busy(board["operation"]), "serial_capture_paused": yes(board["capture_paused"]), "last_serial_at": board["last_rx"]}
		if kind := str(obj(board["serial_conflict"])["kind"]); kind != "" {
			out["serial_conflict"] = Object{"kind": kind}
		}
		if warnings := stationapi.SerialWarnings(board); len(warnings) > 0 {
			out["serial_health"] = warnings
		}
		for _, k := range []string{"os_id", "model", "sshd", "identity_status"} {
			if s, ok := obj(board["info"])[k].(string); ok {
				out[k] = limit(s, 120)
			}
		}
		return out, nil
	}
	if !b.ShareSerial || b.Key == "" || b.ConnectionID == "" {
		return problem("本轮没有共享选中设备的串口输出"), nil
	}
	tail, e := b.tail(ctx, "serial", false, str(board["serial"]))
	if e != nil {
		return nil, e
	}
	return Object{"output": tail["data"], "off": tail["off"]}, nil
}

var sessionID = regexp.MustCompile(`^(adb|ssh)[a-f0-9]+$`)
var ownerID = regexp.MustCompile(`^[a-f0-9]{24}$`)

func channel(sid string) string {
	if sid == "serial" {
		return "serial"
	}
	if sessionID.MatchString(sid) {
		return sid[:3]
	}
	return ""
}
func summary(v Object) Object {
	client := str(v["client_id"])
	if len(client) > 6 {
		client = client[len(client)-6:]
	}
	return Object{"actor": str(v["actor"]), "client": client}
}
func controller(row Object) Object { return summary(obj(obj(row["terminal_state"])["controller"])) }
func (b *Board) sessions(ctx context.Context) ([]Object, error) {
	res, e := b.request(ctx, "sessions", nil, false)
	if e != nil {
		return nil, e
	}
	if _, ok := res["sessions"]; !ok {
		return nil, fail(502, "终端列表无效")
	}
	rows := []Object{}
	for _, v := range objects(res["sessions"]) {
		if kind := channel(str(v["sid"])); kind != "" && v["kind"] == kind && yes(v["alive"]) {
			rows = append(rows, v)
		}
	}
	return rows, nil
}
func (b *Board) tail(ctx context.Context, sid string, includeOwner bool, serial string) (Object, error) {
	fields := Object{"sid": sid, "serial": serial, "off": 0, "wait": 0, "window": "tail", "max_bytes": 4096}
	if includeOwner {
		fields["include_owner"] = 1
	}
	v, e := b.request(ctx, "session", fields, false)
	if e != nil {
		return nil, e
	}
	invalid := fail(502, "无法确认原终端的输出位置")
	encoded, ok := v["data_b64"].(string)
	if !ok || strings.ContainsAny(encoded, "\r\n") {
		return nil, invalid
	}
	raw, e := base64.StdEncoding.DecodeString(encoded)
	end, ok := integer(v["off"])
	if e != nil || v["key"] != b.Key || v["sid"] != sid || !ok || end < len(raw) {
		return nil, invalid
	}
	if _, exists := v["head_off"]; exists {
		head, a := integer(v["head_off"])
		start, z := integer(v["start_off"])
		if !a || !z || head < end || start != end-len(raw) || len(raw) > 4096 {
			return nil, invalid
		}
	} else if len(raw) > 4096 {
		raw = raw[len(raw)-4096:]
	}
	v["data"] = strings.ToValidUTF8(string(raw), "�")
	return v, nil
}
func (b *Board) observe(ctx context.Context, args Object) (Object, error) {
	if !b.ShareTerminal || b.Serial == "" {
		return problem("本轮没有共享板卡终端"), nil
	}
	sid, kind := str(args["session_id"]), str(args["channel"])
	if sid != "" && channel(sid) == "" || !slices.Contains([]string{"", "serial", "ssh", "adb"}, kind) {
		return problem("请选择当前板卡的串口、ADB 或 SSH 会话"), nil
	}
	serial := sid == "serial" || kind == "serial"
	if serial && !b.ShareSerial {
		return problem("本轮没有共享串口输出"), nil
	}
	rows, e := b.sessions(ctx)
	if e != nil {
		return nil, e
	}
	matches := []Object{}
	for _, v := range rows {
		if !serial && v["kind"] == "serial" || sid != "" && v["sid"] != sid || kind != "" && v["kind"] != kind {
			continue
		}
		matches = append(matches, Object{"channel": v["kind"], "sid": v["sid"], "controller": controller(v)})
	}
	if len(matches) == 0 {
		return problem("当前板卡没有匹配的活动终端"), nil
	}
	if len(matches) > 1 {
		return Object{"sessions": matches}, nil
	}
	result := matches[0]
	sid = str(result["sid"])
	tail, e := b.tail(ctx, sid, sid == "serial", b.Serial)
	if e != nil {
		return nil, e
	}
	current := controller(tail)
	available := current["actor"] == b.Actor
	if sid == "serial" {
		owner := obj(tail["input_owner"])
		if _, ok := tail["input_owner"]; !ok {
			row, e := b.request(ctx, "input-owner", Object{"scope": "serial"}, false)
			if e != nil {
				return nil, e
			}
			owner = obj(row["input_owner"])
		}
		current = summary(owner)
		available = owner["scope"] != "board" && (current["actor"] == "" || current["actor"] == b.Actor)
	}
	result["terminal_access"] = "observe"
	if available && b.Commands && yes(tail["alive"]) {
		result["terminal_access"] = "write"
	}
	result["controller"] = current
	result["output"] = tail["data"]
	return result, nil
}
func (b *Board) original(ctx context.Context, sid string) (Object, error) {
	if sid == "serial" {
		return b.request(ctx, "input-owner", Object{"scope": "serial"}, false)
	}
	rows, e := b.sessions(ctx)
	if e != nil {
		return nil, e
	}
	for _, row := range rows {
		if row["sid"] == sid {
			return row, nil
		}
	}
	return nil, fail(404, "原终端会话已关闭")
}
func (b *Board) owned(sid string, row Object) any {
	if sid == "serial" {
		v := obj(row["input_owner"])
		if v["actor"] == b.Actor && str(v["client_id"]) == "" && v["scope"] != "board" && ownerID.MatchString(str(v["id"])) {
			return v["id"]
		}
	} else {
		state := obj(row["terminal_state"])
		v := obj(state["controller"])
		n, ok := integer(state["control_revision"])
		if v["actor"] == b.Actor && str(v["client_id"]) == "" && ok && n >= 0 && n < 1<<53 {
			return n
		}
	}
	return nil
}
func (b *Board) handoff(ctx context.Context, sid string, claim bool, observed any) (Object, error) {
	path := "session-release"
	data := Object{"sid": sid, "control_revision": observed}
	if claim {
		path = "session-takeover"
	}
	if sid == "serial" {
		if claim {
			path = "input-claim"
			data = Object{"takeover": observed != "", "expected_owner": observed}
		} else {
			path = "input-release"
			data = Object{"id": observed}
		}
	}
	res, e := b.request(ctx, path, data, true)
	if e == nil {
		return res, nil
	}
	var f *Error
	if errors.As(e, &f) && f.Status < 500 && f.Status != 408 {
		return nil, e
	}
	if claim {
		if row, e := b.original(ctx, sid); e == nil {
			owned := b.owned(sid, row)
			if owned != nil && (sid == "serial" || owned == observed || owned == number(observed)+1) {
				row["confirmation"] = "observed"
				return row, nil
			}
		}
	}
	return nil, fail(502, "交接结果待核对，请先查询原会话状态")
}
func (b *Board) manage(ctx context.Context, args Object) (Object, error) {
	if !b.Commands || b.Serial == "" {
		return problem("当前设备未授权执行"), nil
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if v, e := b.Selected(ctx); e != nil || v == nil {
		return problem("当前设备未授权执行或连接已变化"), nil
	}
	sid := str(args["session_id"])
	claim := args["action"] == "claim"
	if channel(sid) == "" || !claim && args["action"] != "release" {
		return problem("请选择当前板卡的终端及占用或释放操作"), nil
	}
	if claim && strings.TrimSpace(str(args["reason"])) == "" {
		return problem("请说明执行当前请求为何需要接管此终端"), nil
	}
	original, e := b.original(ctx, sid)
	if e != nil {
		return nil, e
	}
	previous := b.owned(sid, original)
	if !claim && previous == nil {
		return problem("只能交还自己持有的终端控制权"), nil
	}
	var observed any
	if sid == "serial" {
		v := obj(original["input_owner"])
		if v["scope"] == "board" {
			return problem("板级执行占用仍有效，请等待原操作结束"), nil
		}
		id := str(v["id"])
		if id != "" && !ownerID.MatchString(id) {
			return problem("无法确认当前终端控制权"), nil
		}
		observed = id
	} else {
		n, ok := integer(obj(original["terminal_state"])["control_revision"])
		if !ok || n < 0 || n >= 1<<53 {
			return problem("无法确认当前终端控制权"), nil
		}
		observed = n
	}
	res, e := b.handoff(ctx, sid, claim, observed)
	if e != nil {
		return Object{"sid": sid, "channel": channel(sid), "error": agentMessage(e, "交接结果待核对，请先查询原会话状态")}, nil
	}
	owned := b.owned(sid, res)
	if claim && previous == nil && owned != nil {
		if b.borrowed == nil {
			b.borrowed = map[string]any{}
		}
		if _, exists := b.borrowed[sid]; !exists {
			b.order = append(b.order, sid)
		}
		b.borrowed[sid] = owned
	}
	if !claim {
		delete(b.borrowed, sid)
		b.order = slices.DeleteFunc(b.order, func(v string) bool { return v == sid })
	}
	current := controller(res)
	if sid == "serial" {
		current = summary(obj(res["input_owner"]))
	}
	reply := Object{"sid": sid, "channel": channel(sid), "controller": current, "terminal_access": "observe"}
	if owned != nil {
		reply["terminal_access"] = "write"
	}
	if res["confirmation"] == "observed" {
		reply["confirmation"] = "observed"
	}
	return reply, nil
}
func (b *Board) ReturnInputs(ctx context.Context) {
	for i := len(b.order) - 1; i >= 0; i-- {
		sid := b.order[i]
		release, cancel := context.WithTimeout(ctx, 3*time.Second)
		_, _ = b.handoff(release, sid, false, b.borrowed[sid])
		cancel()
	}
	b.order = nil
	b.borrowed = nil
}
