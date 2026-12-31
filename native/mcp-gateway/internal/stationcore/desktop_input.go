//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationdesktop"
	"decklab/mcp-gateway/internal/stationtask"
)

var desktopKey = regexp.MustCompile("^[a-zA-Z0-9_+.-]{1,40}$")

func validClipboard(v any, encoding string) bool {
	t, ok := v.(string)
	return ok && len(t) <= 32768 && !strings.ContainsRune(t, 0) && (encoding != "latin-1" || !strings.ContainsFunc(t, func(r rune) bool { return r > 255 }))
}
func desktopClipboard(reply object) (object, error) {
	available, ok := reply["available"].(bool)
	encoding := text(reply, "encoding")
	if reply["ok"] != true || !ok || available && !validClipboard(reply["text"], encoding) {
		return nil, stationdesktop.ErrWorker
	}
	result := object{"available": available}
	if available {
		result["text"] = reply["text"]
	}
	if encoding == "latin-1" || encoding == "utf-8" || encoding == "unicode" {
		result["encoding"] = encoding
	}
	return result, nil
}
func (d *desktopSession) command(r request, clip bool) (object, error) {
	action := text(r.data, "action")
	bad := problem(400, "invalid desktop input")
	if !requestPattern.MatchString(text(r.data, "request_id")) || text(r.data, "frame_id") == "" {
		return nil, bad
	}
	var fields []string
	if clip {
		if action != "write" || !validClipboard(r.data["text"], text(d.clipboard(), "encoding")) {
			return nil, bad
		}
		action = "clipboard"
		fields = []string{"text"}
	} else {
		switch action {
		case "click", "drag", "scroll":
			fields = []string{"x", "y"}
			if action == "drag" {
				fields = append(fields, "end_x", "end_y")
			}
			for _, key := range fields {
				if _, ok := r.data[key]; !ok {
					return nil, bad
				}
				if _, e := intField(r.data, key, 0, -1<<31, 1<<31-1); e != nil {
					return nil, bad
				}
			}
			if action == "scroll" {
				steps, e := intField(r.data, "steps", 0, -20, 20)
				if e != nil || steps == 0 {
					return nil, bad
				}
				fields = append(fields, "steps")
			} else {
				if !slices.Contains([]string{"left", "middle", "right"}, text(r.data, "button")) {
					return nil, bad
				}
				fields = append(fields, "button")
			}
		case "key":
			keys, _ := r.data["keys"].([]any)
			if len(keys) < 1 || len(keys) > 4 {
				return nil, bad
			}
			for _, key := range keys {
				k, _ := key.(string)
				if !desktopKey.MatchString(k) {
					return nil, bad
				}
			}
			fields = []string{"keys"}
		case "text", "secret":
			t, ok := r.data["text"].(string)
			if !ok || utf8.RuneCountInString(t) > 1024 || strings.ContainsRune(t, 0) {
				return nil, bad
			}
			if action == "secret" {
				reservedLogin := r.reservedDesktop() && d.systemLogin && reservedDesktop.MatchString(d.id)
				if !reservedLogin && (!r.owner || r.client == "") || d.stage != "login" || d.config["engine"] != "freerdp" || text(d.config, "certificate_sha256") == "" {
					return nil, problem(403, "口令输入仅限原操作者的已核验系统登录桌面")
				}
				if t == "" || utf8.RuneCountInString(t) > 256 || strings.ContainsFunc(t, func(ch rune) bool { return !unicode.IsPrint(ch) }) {
					return nil, bad
				}
			}
			fields = []string{"text"}
		default:
			return nil, bad
		}
	}
	if !r.only(append(fields, "sid", "frame_id", "action")...) || r.data["kind"] != nil {
		return nil, bad
	}
	cmd := object{"action": action}
	for _, k := range fields {
		cmd[k] = r.data[k]
	}
	return cmd, nil
}

func (d *desktopSession) input(r request, v view, clip bool) (int, object, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed || d.worker == nil {
		return 409, nil, problem(409, "desktop session closed")
	}
	if clip {
		if text(r.data, "connection_id") != v.connection() || text(r.data, "serial") != v.serial() || text(r.data, "frame_id") == "" {
			return 400, nil, problem(400, "剪贴板需要已确认的板卡、连接和截图")
		}
		if r.actor == "web" && r.client == "" || r.actor != "web" && !r.boardMaintainer() {
			return 403, nil, problem(403, "剪贴板仅限原桌面的主操作者")
		}
		caps := d.clipboard()
		if r.data["action"] == "read" {
			if !r.only("sid", "frame_id", "action") || r.data["request_id"] != nil {
				return 400, nil, problem(400, "invalid clipboard read")
			}
			if caps["read"] != true {
				return 409, nil, problem(409, "当前桌面不支持读取文本剪贴板")
			}
			result, e := d.readClipboard(r, v)
			return 200, result, e
		}
		if caps["discrete_write"] != true {
			return 409, nil, problem(409, "当前桌面不支持单次剪贴板写入")
		}
	}
	cmd, e := d.command(r, clip)
	if e != nil {
		return 400, nil, e
	}
	input := maps.Clone(cmd)
	input["sid"], input["serial"], input["frame_id"] = d.id, d.serial, r.data["frame_id"]
	if clip {
		input["client_id"], input["connection_id"] = r.client, d.connection
	}
	digest, e := d.s.registry.DesktopDigest(r.ctx, input)
	if e != nil {
		return 400, nil, e
	}
	q := stationtask.DesktopAdmission{Actor: r.actor, ClientID: r.client, RequestID: text(r.data, "request_id"), Serial: d.serial, ConnectionID: d.connection, InputDigest: digest}
	j := &job{s: d.s, r: r, target: v, kind: "desktop-input"}
	j.accept = func(j *job, capacity stationtask.WorkerCapacity) (stationtask.Accepted, error) {
		q.Active, q.Limit, q.Closing = capacity.Active, capacity.Limit, capacity.Closing
		return j.s.registry.AdmitDesktop(j.r.ctx, q)
	}
	j.run = func(j *job) error { return d.runInput(j, cmd) }
	id, e := j.launch()
	if e != nil {
		return 409, nil, e
	}
	data, e := d.s.readJob(r, id)
	return 202, data, e
}

// Recheck the exact observation at dispatch, after queueing. A new
// screenshot, resolution, display generation or attachment retires it.
func (d *desktopSession) observed(r request, v view, age time.Duration) error {
	if e := d.check(r, v); e != nil {
		return e
	}
	if d.streamDone != nil {
		return problem(423, "桌面已有实时会话，请在该会话操作")
	}
	if d.frame.id == "" || d.frame.id != text(r.data, "frame_id") || time.Since(d.frame.at) > age {
		return problem(409, "请先重新截图观察当前桌面")
	}
	if e := stationdesktop.CheckReservation(r.ctx, d.config, "idle"); e != nil {
		return e
	}
	_, mode, e := d.shot(r.ctx)
	if e != nil {
		return e
	}
	if d.frame.mode != mode {
		d.frame = desktopFrame{}
		return problem(409, "显示模式已变化，请重新截图")
	}
	return d.check(r, v)
}

// The caller holds d.mu and the shared remote-input gate around dispatch.
// A live session permits one controller. No UART ownership changes here.
func (d *desktopSession) authorize(r request, v view, claim bool) error {
	if e := d.check(r, v); e != nil {
		return e
	}
	if !d.controls(r) {
		return problem(403, "desktop input belongs to another client")
	}
	if claim && d.control == nil {
		if !v.live() {
			return problem(409, "board connection changed")
		}
		v.a.desktopClaim.Lock()
		defer v.a.desktopClaim.Unlock()
	}
	if e := d.s.remoteAccess(r.ctx, r, v, "desktop"); e != nil {
		return e
	}
	if claim && d.control == nil {
		c := &desktopInputOwner{session: d, target: v.a}
		proof, err := r.proof()
		if err != nil {
			return err
		}
		if proof != nil {
			c.leaseID, c.generation = proof.ID, proof.Generation
		}
		if !v.a.desktopInput.CompareAndSwap(nil, c) {
			return problem(423, "desktop input is controlled by another client")
		}
		d.control = c
	}
	return nil
}

func (d *desktopSession) readClipboard(r request, v view) (object, error) {
	if e := d.observed(r, v, 30*time.Second); e != nil {
		return nil, e
	}
	if !v.live() || !v.a.remoteInput.TryRLock() {
		return nil, problem(423, "board operation in progress")
	}
	defer v.a.remoteInput.RUnlock()
	if e := d.authorize(r, v, false); e != nil {
		return nil, e
	}
	ctx, cancel := context.WithTimeout(r.ctx, 4*time.Second)
	defer cancel()
	reply, e := d.worker.Call(ctx, object{"action": "clipboard_read"})
	if e != nil {
		return nil, e
	}
	if e = d.authorize(r, v, false); e != nil {
		return nil, e
	}
	result, e := desktopClipboard(reply)
	if e == nil {
		d.log("desktop-clipboard-read", "读取桌面文本剪贴板")
	}
	return result, e
}
func (d *desktopSession) runInput(j *job, cmd object) error {
	durable := context.WithoutCancel(j.ctx)
	registry := j.s.registry
	started, e := registry.Queue(durable, stationtask.QueueRequest{TaskID: j.id, Operation: "claim", TracksOutcome: true})
	if e != nil {
		registry.Fence()
		return e
	}
	if !started {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	route := d.transport()
	if route != "helper" {
		route = text(d.config, "provider") + "-" + route
	}
	receipt := object{"session_id": d.id, "action": cmd["action"], "desktop_route": route}
	transition := func(event string, failure error) error {
		q := stationtask.DesktopTransition{TaskID: j.id, Event: event}
		if failure != nil {
			q.Entered, q.Cancelled = true, j.ctx.Err() != nil
			var f *stationtask.QueueFailure
			if errors.As(failure, &f) {
				q.Error = f.Detail
			}
		} else {
			q.Result, _ = json.Marshal(receipt)
		}
		changed, e := registry.ChangeDesktop(durable, q)
		if e != nil {
			return e
		}
		if !changed && event != "fail" {
			return problem(409, "desktop task already settled")
		}
		return nil
	}
	e = d.dispatch(j.r, j.target, cmd, func() error { return transition("issue", nil) })
	if e != nil {
		if err := transition("fail", e); err != nil {
			registry.Fence()
		}
		return e
	}
	receipt["input_result"], receipt["application_result"] = "sent", "observe-screen"
	if cmd["action"] == "clipboard" {
		receipt["application_result"] = "clipboard-only"
	}
	if e = transition("complete", nil); e != nil {
		registry.Fence()
	}
	return e
}

func (d *desktopSession) dispatch(r request, v view, command object, issue func() error) error {
	age := 10 * time.Minute
	cmd := maps.Clone(command)
	if cmd["action"] == "clipboard" {
		age = 30 * time.Second
		cmd["action"] = "clipboard_write"
	}
	if e := d.observed(r, v, age); e != nil {
		return e
	}
	for _, prefix := range []string{"", "end_"} {
		if cmd[prefix+"x"] == nil {
			continue
		}
		if _, e := intField(cmd, prefix+"x", 0, 0, int64(d.frame.mode.Width-1)); e != nil {
			return problem(409, "输入坐标超出已观察画面")
		}
		if _, e := intField(cmd, prefix+"y", 0, 0, int64(d.frame.mode.Height-1)); e != nil {
			return problem(409, "输入坐标超出已观察画面")
		}
	}
	if !v.live() || !v.a.remoteInput.TryRLock() {
		return problem(423, "board operation in progress")
	}
	defer v.a.remoteInput.RUnlock()
	// A failure before issue must not leave a new controller behind.
	claimed := d.control == nil
	if e := d.authorize(r, v, true); e != nil {
		return e
	}
	defer func() {
		if claimed {
			d.release()
		}
	}()
	if e := stationdesktop.Activity(r.ctx, d.config, "running"); e != nil {
		return e
	}
	if e := d.authorize(r, v, false); e != nil {
		_ = stationdesktop.Activity(context.Background(), d.config, "idle")
		return e
	}
	if e := issue(); e != nil {
		_ = stationdesktop.Activity(context.Background(), d.config, "idle")
		return e
	}
	claimed = false
	_, e := d.worker.Call(r.ctx, cmd)
	if e == nil {
		e = d.authorize(r, v, false)
	}
	if e != nil {
		_ = stationdesktop.Activity(context.Background(), d.config, "unknown")
	} else {
		e = stationdesktop.Activity(r.ctx, d.config, "idle")
	}
	d.preview = ""
	if e != nil {
		d.frame = desktopFrame{}
		return problem(502, "图形输入结果未知，请先截图核对，不要重放输入")
	}
	return nil
}
