//go:build decklab_registry_slice

package stationagent

import (
	"context"
	"errors"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

var desktopInputs = map[string]string{"click_desktop": "click", "press_desktop_key": "key", "drag_desktop": "drag", "scroll_desktop": "scroll", "type_desktop_text": "text"}
var aliases = map[string]string{
	"ctrl": "Control_L", "control": "Control_L", "control_l": "Control_L", "alt": "Alt_L", "alt_l": "Alt_L", "shift": "Shift_L", "shift_l": "Shift_L", "super": "Super_L", "super_l": "Super_L", "enter": "Return", "return": "Return", "esc": "Escape", "escape": "Escape", "backspace": "BackSpace", "tab": "Tab", "delete": "Delete", "left": "Left", "right": "Right", "up": "Up", "down": "Down", "space": "space", "home": "Home", "end": "End", "insert": "Insert", "prior": "Prior", "next": "Next",
}
var singleKey = regexp.MustCompile(`^(?:[a-z0-9]|f(?:[1-9]|1[0-2]))$`)
var terminalStates = []string{"completed", "failed", "cancelled", "interrupted"}

type DesktopTurn struct {
	Mode, SessionID, Serial         string
	IncludeScreenshot               bool
	CompareFirstInput               bool
	InputLimits                     Object
	Check                           func(context.Context) error
	Request                         func(context.Context, string, Object, bool) (Object, error)
	IntermediateScreenshots, Events []Object
	Connection, Screenshot          Object
	InputUnconfirmed                bool
	// Installed only by the test login executor. The model can report an
	// obstacle, but it cannot choose an account, a password or a recipient.
	ConfirmSystemPrompt func(context.Context) error

	frame                     Object
	retained                  int
	reserved, openUnconfirmed bool
	initialSetup              bool
	document                  *documentInput
	pinyin                    *pinyinStep
	setup                     *setupComparison
	volume                    *volumeComparison
	playback                  *playbackComparison
	captureAfter              time.Time
}

type desktopIdentity struct{ session, serial, boot string }

func (d *DesktopTurn) comparisonIdentity(parent *DesktopTurn, boot string) (desktopIdentity, bool) {
	if parent == nil || !parent.reserved || parent.initialSetup || parent.openUnconfirmed || parent.InputUnconfirmed ||
		d.SessionID == "" || parent.SessionID != d.SessionID || d.Serial == "" || parent.Serial != d.Serial ||
		boot == "" || parent.Connection["boot_id"] != boot || parent.Connection["provider"] != "rdp" ||
		d.Mode != "interact" || !d.IncludeScreenshot || d.CompareFirstInput || d.setup != nil || d.volume != nil || d.playback != nil || d.InputUnconfirmed ||
		d.frame != nil || d.Screenshot != nil || len(d.IntermediateScreenshots) != 0 || len(d.Events) != 0 {
		return desktopIdentity{}, false
	}
	return desktopIdentity{session: d.SessionID, serial: d.Serial, boot: boot}, true
}

func (p desktopIdentity) matches(session Object) bool {
	return session["id"] == p.session && session["serial"] == p.serial && session["boot_id"] == p.boot && session["provider"] == "rdp"
}

func CheckLimits(mode string, v any) (Object, error) {
	if v == nil {
		return nil, nil
	}
	invalid := fail(400, "图形输入次数限制无效")
	if mode != "interact" || len(obj(v)) == 0 {
		return nil, invalid
	}
	out := Object{}
	for k, n := range obj(v) {
		i, ok := integer(n)
		if desktopInputs[k] == "" || !ok || i < 1 || i > 20 {
			return nil, invalid
		}
		out[k] = i
	}
	return out, nil
}
func (d *DesktopTurn) check(ctx context.Context) error {
	if ctx.Err() != nil {
		return fail(504, "设备助手超过本轮执行时间")
	}
	if d.Check != nil {
		return d.Check(ctx)
	}
	return nil
}
func (d *DesktopTurn) OpenReserved(ctx context.Context, initialSetup, systemLogin bool) error {
	if err := d.check(ctx); err != nil {
		return err
	}
	d.reserved = true
	d.initialSetup = false
	d.InputUnconfirmed = false
	d.captureAfter = time.Time{}
	d.frame = nil
	d.Screenshot = nil
	d.Connection = nil
	d.SessionID = "desktop-reserved-" + NewID()
	req := Object{"sid": d.SessionID}
	if initialSetup {
		req["initial_setup"] = true
	}
	if systemLogin {
		req["system_login"] = true
	}
	res, err := d.Request(ctx, "/api/desktop/open", req, true)
	if err != nil {
		var rejected *Error
		// An idempotent close can race an open whose response was lost.
		// A 502 is definitive only if the collector already closed this SID.
		d.openUnconfirmed = true
		if errors.As(err, &rejected) {
			switch rejected.Status {
			case 400, 401, 403, 404, 409, 413, 422, 423:
				d.openUnconfirmed = false
			case 502:
				d.openUnconfirmed = res["closed_sid"] != d.SessionID
			}
		}
		return err
	}
	s := obj(res["session"])
	if s["id"] != d.SessionID || s["serial"] != d.Serial || initialSetup && s["login_stage"] != "initial" || systemLogin && s["login_stage"] != "login" {
		d.openUnconfirmed = true
		return fail(502, "桌面会话与当前板卡不匹配")
	}
	d.openUnconfirmed = false
	d.initialSetup = initialSetup
	d.Connection = picked(s, "provider", "transport", "display_kind", "boot_id")
	return nil
}
func wait(ctx context.Context, d time.Duration) error {
	if d > 0 {
		select {
		case <-time.After(d):
		case <-ctx.Done():
			return fail(504, "设备助手超过本轮执行时间")
		}
	}
	return nil
}
func (d *DesktopTurn) Capture(ctx context.Context) (Object, error) {
	if err := wait(ctx, time.Until(d.captureAfter)); err != nil {
		return nil, err
	}
	if err := d.check(ctx); err != nil {
		return nil, err
	}
	d.captureAfter = time.Time{}
	d.frame = nil
	d.Screenshot = nil
	if d.SessionID == "" {
		if d.Serial == "" {
			return nil, fail(502, "请选择在线且已确认板号的设备")
		}
		res, e := d.Request(ctx, "/api/desktop/open", Object{}, true)
		if e != nil {
			return nil, e
		}
		s := obj(res["session"])
		if str(s["id"]) == "" || s["serial"] != d.Serial {
			return nil, fail(502, "桌面会话与当前板卡不匹配")
		}
		d.SessionID = str(s["id"])
	}
	res, e := d.Request(ctx, "/api/desktop/frame", Object{"sid": d.SessionID}, false)
	if e != nil {
		return nil, e
	}
	s, frame, image := obj(res["session"]), obj(res["frame"]), str(res["png_base64"])
	w, ow := integer(frame["width"])
	h, oh := integer(frame["height"])
	if image == "" || len(image) > 6<<20 || str(frame["id"]) == "" || !ow || !oh || w <= 0 || h <= 0 || s["id"] != d.SessionID || s["serial"] != nil && s["serial"] != d.Serial {
		return nil, fail(502, "当前截图无效或过大")
	}
	if d.pinyin != nil && !d.pinyin.matches(s) {
		return nil, fail(409, "拼音专项的桌面会话或启动已变化")
	}
	if d.volume != nil && !d.volume.matches(s) {
		return nil, fail(409, "音量步骤的登录会话或启动已变化")
	}
	if d.volume != nil {
		// Navigation frames may have left the four saved observations.
		for _, event := range d.Events {
			if event["frame_id"] == frame["id"] {
				return nil, fail(409, "未取得新的操作后画面")
			}
		}
	}
	if d.playback != nil && !d.playback.matches(s) {
		return nil, fail(409, "播放步骤的桌面会话或启动已变化")
	}
	if d.setup != nil || d.volume != nil || d.playback != nil {
		if d.setup != nil && !d.setup.matches(s) {
			return nil, fail(409, "首次设置的桌面身份或启动已变化")
		}
		for _, screen := range d.IntermediateScreenshots {
			if obj(screen["frame"])["id"] == frame["id"] {
				return nil, fail(409, "未取得新的操作后画面")
			}
		}
	}
	d.frame = Object{"id": frame["id"], "width": w, "height": h}
	d.Connection = picked(s, "provider", "transport", "display_kind", "boot_id")
	if d.IncludeScreenshot {
		d.Screenshot = Object{"frame": maps.Clone(d.frame), "png_base64": image}
	}
	return Object{"frame": maps.Clone(d.frame), "image": image}, nil
}
func names(v any) []string {
	if list, ok := v.([]string); ok {
		return list
	}
	raw, _ := v.([]any)
	out := []string{}
	for _, name := range raw {
		if _, ok := name.(string); !ok {
			return nil
		}
		out = append(out, str(name))
	}
	return out
}
func (d *DesktopTurn) Input(ctx context.Context, name string, args Object) (Object, error) {
	if d.Mode != "interact" {
		return nil, fail(502, "本轮只允许截图")
	}
	if d.InputUnconfirmed {
		return nil, fail(502, "上一条桌面输入未确认，当前请求只能继续截图")
	}
	action := desktopInputs[name]
	if action == "" || d.InputLimits != nil && number(d.InputLimits[name]) <= 0 {
		return nil, fail(502, "本轮未授权此输入，或已达到次数上限："+name)
	}
	if d.frame == nil || args["frame_id"] != d.frame["id"] {
		return nil, fail(502, "请先截图，并使用最近一帧的编号")
	}
	op := Object{"action": action}
	switch action {
	case "click", "drag", "scroll":
		points := map[string]string{"x": "width", "y": "height"}
		if action == "drag" {
			points["end_x"] = "width"
			points["end_y"] = "height"
		}
		for k, dim := range points {
			v, ok := integer(args[k])
			if !ok || v < 0 || v >= number(d.frame[dim]) {
				return nil, fail(502, "坐标超出原始截图尺寸")
			}
			op[k] = v
		}
		if action == "scroll" {
			v, ok := integer(args["steps"])
			if !ok || v == 0 || v < -20 || v > 20 {
				return nil, fail(502, "滚动步数无效")
			}
			op["steps"] = v
		} else {
			op["button"] = "left"
		}
	case "key":
		keys := []string{}
		for _, name := range names(args["keys"]) {
			for _, k := range strings.Split(name, "+") {
				k = strings.ToLower(strings.TrimSpace(k))
				if aliases[k] != "" {
					k = aliases[k]
				} else if !singleKey.MatchString(k) {
					return nil, fail(502, "图形按键不受支持，请使用单个键名或 Ctrl、Alt、Shift 组合")
				}
				keys = append(keys, k)
			}
		}
		if len(keys) == 0 || len(keys) > 4 {
			return nil, fail(502, "请提供按键数组")
		}
		op["keys"] = keys
	case "text":
		text := str(args["text"])
		if text == "" || utf8.RuneCountInString(text) > 256 || strings.IndexFunc(text, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
			return nil, fail(502, "只能输入 1 至 256 个可显示字符")
		}
		op["text"] = text
	}
	if !d.document.permits(op) {
		return nil, fail(409, "请按用例逐键选字或点击屏幕键盘，不能粘贴测试正文")
	}
	var next pinyinProgress
	if d.pinyin != nil {
		var ok bool
		if !d.pinyinEvidence() {
			return nil, fail(409, "拼音专项原会话、画面或输入回执不完整，已停止本步。")
		}
		if !d.pinyin.editorAllows(name, args, op) {
			return nil, fail(409, "此操作与当前画面的编辑器位置或可用按键不符，已停止本步。")
		}
		if next, ok = d.pinyin.next(op); !ok {
			return nil, fail(409, "拼音专项操作顺序不符，已停止本步。搜索字母须逐键发送，组合键仅用于指定快捷键。")
		}
	}
	if v := d.volume; v != nil && (v.drags >= 2 || v.drags == 1 && action != "drag") {
		return nil, fail(409, "请仅按用例拖低一次并恢复一次，再根据截图报告结果")
	}
	var requested Object
	if d.volume != nil && d.volume.drags == 1 && action == "drag" {
		requested = d.restoreVolume(op)
	}
	if d.setup != nil && !d.setup.allows(op) {
		return nil, fail(409, "只允许按本步定义执行首次设置操作，请核对已有画面和回执")
	}
	if e := d.check(ctx); e != nil {
		return nil, e
	}
	if d.InputLimits != nil {
		d.InputLimits[name] = number(d.InputLimits[name]) - 1
	}
	n := len(d.IntermediateScreenshots)
	receipt := d.sendInput(ctx, op)
	if receipt["state"] == "completed" && receipt["outcome"] == "acknowledged" {
		d.document.observe(op)
	}
	if d.pinyin != nil {
		d.acknowledgePinyin(next, receipt)
	}
	if requested != nil {
		receipt["requested_input"] = requested
	}
	if d.volume != nil && action == "drag" && receipt["outcome"] == "acknowledged" {
		d.volume.drags++
	}
	if d.setup != nil {
		d.setup.observe(op, receipt, n, d.IntermediateScreenshots)
	}
	return receipt, nil
}
func (d *DesktopTurn) LoginSecret(ctx context.Context, text string) (Object, error) {
	if d.Mode != "interact" || !d.reserved || d.InputUnconfirmed || d.frame == nil {
		return nil, fail(502, "本轮尚未核验可以输入口令的桌面画面")
	}
	if e := d.check(ctx); e != nil {
		return nil, e
	}
	return d.sendInput(ctx, Object{"action": "secret", "text": text}), nil
}
func (d *DesktopTurn) submit(ctx context.Context, payload Object) Object {
	id := payload["request_id"]
	check := func(res Object, recovered bool, taskID string) Object {
		t := obj(res["task"])
		s := str(t["state"])
		if str(t["id"]) == "" || taskID != "" && taskID != t["id"] || s != "running" && s != "queued" && !slices.Contains(terminalStates, s) {
			return nil
		}
		if _, ok := t["request_id"]; (recovered || d.pinyin != nil || ok) && t["request_id"] != id {
			return nil
		}
		if _, ok := t["kind"]; (recovered || d.pinyin != nil || ok) && t["kind"] != "desktop-input" {
			return nil
		}
		return t
	}
	lookup := func(taskID string) Object {
		res, e := d.Request(ctx, "/api/task", Object{"request_id": id}, false)
		if e != nil {
			return nil
		}
		return check(res, true, taskID)
	}
	res, err := d.Request(ctx, "/api/desktop/input", payload, true)
	t := check(res, false, "")
	if err != nil || t == nil {
		var f *Error
		if errors.As(err, &f) && f.Status < 500 && f.Status != 408 {
			return nil
		}
		t = lookup("")
	}
	deadline := time.Now().Add(12 * time.Second)
	for (t["state"] == "queued" || t["state"] == "running") && time.Now().Before(deadline) {
		if wait(ctx, 150*time.Millisecond) != nil {
			break
		}
		taskID := str(t["id"])
		raw, e := d.Request(ctx, "/api/task", Object{"id": taskID}, false)
		next := check(raw, false, taskID)
		if e != nil || next == nil {
			if found := lookup(taskID); found != nil {
				return found
			}
			break
		}
		t = next
	}
	return t
}

// Plan retention before refining a drag. Only the reviewed volume step may
// displace navigation images. After its first drag, no other input except
// the return drag is allowed, so the last image is reserved for that drag.
func (d *DesktopTurn) inputFrameSpace(drag bool) (drop int, fits bool) {
	if d.Screenshot == nil {
		return 0, false
	}
	size := d.retained + len(str(d.Screenshot["png_base64"]))
	n := len(d.IntermediateScreenshots)
	for n >= 4 || size > 6<<20 {
		if !drag || d.volume == nil || n <= d.volume.drags {
			return 0, false
		}
		n--
		size -= len(str(d.IntermediateScreenshots[n-d.volume.drags]["png_base64"]))
		drop++
	}
	return drop, true
}

func (d *DesktopTurn) sendInput(ctx context.Context, op Object) Object {
	frame := d.frame["id"]
	d.frame = nil
	if d.volume != nil {
		d.volume.inputs++
	}
	if drop, fits := d.inputFrameSpace(op["action"] == "drag"); fits {
		if drop > 0 {
			end := len(d.IntermediateScreenshots) - d.volume.drags
			for _, screen := range d.IntermediateScreenshots[end-drop : end] {
				d.retained -= len(str(screen["png_base64"]))
			}
			d.IntermediateScreenshots = slices.Delete(d.IntermediateScreenshots, end-drop, end)
		}
		if d.volume != nil {
			d.Screenshot["input_index"] = d.volume.inputs
		}
		d.IntermediateScreenshots = append(d.IntermediateScreenshots, d.Screenshot)
		d.retained += len(str(d.Screenshot["png_base64"]))
	}
	d.Screenshot = nil
	id := "device-agent-" + NewID()
	req := maps.Clone(op)
	req["sid"] = d.SessionID
	req["frame_id"] = frame
	req["request_id"] = id
	receipt := picked(d.submit(ctx, req), "id", "state", "outcome")
	safe := maps.Clone(op)
	delete(safe, "text")
	delete(safe, "keys")
	receipt["input"] = safe
	receipt["session_id"] = d.SessionID
	receipt["request_id"] = id
	receipt["frame_id"] = frame
	if d.volume != nil {
		receipt["input_index"] = d.volume.inputs
	}
	if keys := names(op["keys"]); len(keys) > 0 {
		chord, special := false, true
		for _, k := range keys {
			chord = chord || k == "Control_L" || k == "Alt_L" || k == "Super_L"
			special = special && len(k) > 1 && k != "space"
		}
		if chord || special {
			receipt["shortcut"] = keys
		}
	}
	if receipt["state"] != "completed" || receipt["outcome"] != "acknowledged" {
		unsent := slices.Contains([]string{"failed", "cancelled", "interrupted"}, str(receipt["state"])) && receipt["outcome"] == "not-issued"
		d.InputUnconfirmed = !unsent
		if !unsent {
			receipt["outcome"] = "unknown"
		}
		receipt["error"] = "桌面输入未获得成功回执，请从任务记录核对，勿重放"
	} else if d.IncludeScreenshot {
		d.captureAfter = time.Now().Add(350 * time.Millisecond)
	}
	return receipt
}
func (d *DesktopTurn) Close(ctx context.Context) bool {
	if d.SessionID == "" {
		return !d.openUnconfirmed
	}
	result, e := d.Request(ctx, "/api/desktop/close", Object{"sid": d.SessionID}, true)
	return e == nil && yes(result["ok"]) && !d.openUnconfirmed
}
