//go:build decklab_registry_slice

package stationvisual

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/png"
	"maps"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationagent"
	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/visualframe"
)

// Model is injected so that the agent runner and ad-hoc and registered
// graphical cases share one model configuration and Rust execution engine.
type Model struct {
	Name string
	Run  func(context.Context, string, string, *stationagent.DesktopTurn, *stationagent.Chats, string) (Object, error)
}
type LoadModel func(context.Context) (*Model, error)
type Bind func(context.Context) (*Backend, error)

func SafeError(e error) *Error {
	var f *Error
	var agent *stationagent.Error
	switch {
	case errors.As(e, &f):
		return f
	case errors.As(e, &agent):
		return &Error{Status: agent.Status, Message: agent.Message}
	case errors.Is(e, context.DeadlineExceeded), errors.Is(e, context.Canceled):
		return &Error{Status: 504, Message: "图形测试已超时或中断，请核对原任务"}
	default:
		return &Error{Status: 503, Message: "图形操作结果待核对，请检查原板卡占用和桌面会话"}
	}
}

func (b *Backend) newDesktop(serial, mode, session string, include bool, limits Object) *stationagent.DesktopTurn {
	request := func(ctx context.Context, path string, p Object, post bool) (Object, error) {
		m, e := b.desktop(ctx, path, p, post)
		if e != nil {
			safe := SafeError(e)
			return m, &stationagent.Error{Status: safe.Status, Message: safe.Message}
		}
		return m, nil
	}
	return &stationagent.DesktopTurn{Mode: mode, Serial: serial, SessionID: session, IncludeScreenshot: include, InputLimits: maps.Clone(limits), Check: b.Check, Request: request}
}
func closeDesktop(ctx context.Context, d *stationagent.DesktopTurn) bool {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	return d.Close(cleanup)
}
func turnDoc(chat, turn, actor, message, title string, board Object) Object {
	target := str(board, "label")
	if target == "" {
		target = str(board, "hostname")
	}
	if target == "" {
		target = str(board, "key")
	}
	return Object{"chat_id": chat, "turn_id": turn, "board": str(board, "serial") + ":" + actor, "target": target, "source": "visual", "message": message, "title": title}
}
func turnFailure(e error) Object {
	result := Object{"answer": SafeError(e).Message, "verdict": "INCONCLUSIVE"}
	var agent *stationagent.Error
	if errors.As(e, &agent) && agent.Details != nil {
		result["model_error"] = agent.Details
	}
	return result
}

func (s *Service) AdHoc(ctx context.Context, p, board Object, bind Bind, load LoadModel) (Object, int, error) {
	limits, e := validAdHoc(p)
	if e != nil {
		return nil, 400, e
	}
	if e := s.checkDesktop(); e != nil {
		return nil, 409, e
	}
	b, e := bind(ctx)
	if e != nil {
		return nil, 403, e
	}
	b.proof = obj(p, "execution_lease")
	// Once a caller-provided ID is registered, client disconnects must not
	// cancel a dispatched input. The actor, lease and deadline still apply.
	if p["request_id"] != nil {
		active, cancel := context.WithTimeout(context.WithoutCancel(ctx), 160*time.Second)
		defer cancel()
		ctx = active
	}
	chat, turn := str(p, "chat_id"), str(p, "request_id")
	if chat == "" {
		chat = uid()
	}
	if turn == "" {
		turn = uid()
	}
	message := strings.TrimSpace(str(p, "message"))
	store, e := stationagent.OpenChats(ctx, s.base)
	if e != nil {
		return nil, 503, e
	}
	defer store.Close()
	if e = store.Begin(ctx, turnDoc(chat, turn, b.Actor, message, str(p, "run_title"), board)); e != nil {
		return nil, 409, e
	}
	status := 200
	result := Object{}
	model, e := load(ctx)
	if e != nil {
		result = turnFailure(e)
		result["runtime_error"] = "unavailable"
		result["tools"] = []Object{}
		result["desktop_cleanup_confirmed"] = true
	} else {
		d := b.newDesktop(str(board, "serial"), str(p, "desktop"), "", p["include_screenshot"] == true, limits)
		initial := p["initial_setup"] == true
		e = d.OpenReserved(ctx, initial, false)
		opened := e == nil
		if opened {
			result, e = model.Run(ctx, message, strings.TrimSpace(str(p, "assertion")), d, store, turn)
		}
		clean := closeDesktop(ctx, d)
		if e != nil {
			result = turnFailure(e)
			if !opened && !(initial && clean && SafeError(e).Status == 409) {
				status = SafeError(e).Status
				result["error"] = result["answer"]
				delete(result, "answer")
				delete(result, "verdict")
			}
		}
		if result == nil {
			result = Object{"verdict": "INCONCLUSIVE", "answer": "未收到本轮图形测试结果"}
		}
		if result["tools"] == nil {
			result["tools"] = d.Events
		}
		if d.InputUnconfirmed {
			result["input_unconfirmed"] = true
		}
		if (!clean || d.InputUnconfirmed) && result["verdict"] != nil {
			result["verdict"] = "INCONCLUSIVE"
		}
		result["desktop_cleanup_confirmed"] = clean
		result["agent_runtime"] = Object{"model": model.Name, "engine": stationagent.Engine}
		if d.IncludeScreenshot {
			if d.Screenshot != nil {
				result["screenshot"] = d.Screenshot
			}
			if len(d.IntermediateScreenshots) > 0 {
				result["screenshots_before_input"] = d.IntermediateScreenshots
			}
		}
	}
	if limits != nil {
		result["input_limits"] = limits
	}
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if e = store.Finish(finish, turn, result, status); e != nil {
		result["history_error"] = "远程操作已结束，会话记录写入失败"
	}
	result["chat_id"], result["turn_id"] = chat, turn
	return result, status, nil
}

func (r *registration) beginTurn(ctx context.Context, chats Chats, c Object, actor string) (string, error) {
	turn := uid()
	references := obj(r.record, "case_turns")
	if references == nil {
		references = Object{}
		r.record["case_turns"] = references
	}
	references[str(c, "id")] = turn
	if e := r.checkpoint(); e != nil {
		return "", e
	}
	doc := turnDoc(str(r.record, "run_id"), turn, actor, str(c, "title")+"\n"+str(c, "steps"), str(r.record, "title"), r.board)
	return turn, chats.Begin(ctx, doc)
}

func pixels(capture Object) ([]byte, error) {
	invalid := problem(409, "无法校验登录截图的格式或尺寸")
	raw := str(capture, "image")
	if raw == "" {
		raw = str(capture, "png_base64")
	}
	if raw == "" || len(raw) > 8<<20 {
		return nil, invalid
	}
	data, e := base64.StdEncoding.Strict().DecodeString(raw)
	if e != nil {
		return nil, invalid
	}
	config, e := png.DecodeConfig(bytes.NewReader(data))
	if e != nil || config.Width > 8192 || config.Height > 8192 || config.Width*config.Height > 32<<20 {
		return nil, invalid
	}
	frame := obj(capture, "frame")
	if frame["id"] == nil || config.Width != integer(frame["width"]) || config.Height != integer(frame["height"]) {
		return nil, invalid
	}
	return data, nil
}

func decoded(data []byte) (image.Image, error) {
	im, e := png.Decode(bytes.NewReader(data))
	if e != nil || len(data) < 26 {
		return nil, problem(409, "无法校验登录截图的格式或尺寸")
	}
	return visualframe.PNGColors(im, data[24], data[25]), nil
}
func (r *registration) saveScreen(id string, capture Object, before int) ([]byte, string, error) {
	if !casePattern.MatchString(id) {
		return nil, "", problem(400, "无效的图形用例编号")
	}
	data, e := pixels(capture)
	if e != nil {
		return nil, "", e
	}
	name := id + ".png"
	if before > 0 {
		name = id + "-before-" + strconv.Itoa(before) + ".png"
	}
	if e = stationowner.ReplacePrivate(filepath.Join(r.service.runs, str(r.record, "run_id"), name), data, nil); e != nil {
		return nil, "", e
	}
	return data, name, nil
}
func (r *registration) saveObservations(id string, result Object, screens []Object) error {
	if len(screens) == 0 {
		return nil
	}
	observations := []Object{}
	for _, screen := range screens {
		if len(observations) == 4 {
			break
		}
		_, name, e := r.saveScreen(id, screen, len(observations)+1)
		if e != nil {
			return e
		}
		item := Object{"image": name, "frame": screen["frame"]}
		if index, ok := screen["input_index"]; ok {
			item["input_index"] = index
		}
		observations = append(observations, item)
	}
	result["input_observations"] = observations
	return nil
}

func acknowledged(c Object, events []Object) bool {
	inputs := map[string]int{}
	for _, ev := range events {
		if ev["ok"] == true && str(ev, "id") != "" && ev["outcome"] == "acknowledged" {
			inputs[str(ev, "tool")]++
		}
	}
	required, _ := c["required_inputs"].([]any)
	for _, v := range required {
		tool, _ := v.(string)
		inputs[tool]--
		if inputs[tool] < 0 {
			return false
		}
	}
	return true
}

func playbackKind(c Object) string {
	if c[stationagent.MusicComparison] == true {
		return stationagent.MusicComparison
	}
	if c[stationagent.VideoComparison] == true {
		return stationagent.VideoComparison
	}
	return ""
}

func (r *registration) judge(c, result Object, d *stationagent.DesktopTurn, ready bool) error {
	if c["team_only"] == true {
		result["visual_verdict"] = result["verdict"]
		proof := str(c, "input_proof")
		if c["desktop"] == "observe" {
			proof = "observe"
		} else if proof == "" {
			proof = "desktop-action"
		}
		result["input_confirmed"] = ready && acknowledged(c, d.Events) && verifiedInteraction(proof, d.Events, obj(d.Screenshot, "frame")) && d.DocumentInputConfirmed(str(c, "desktop_probe"))
		if result["input_confirmed"] != true && result["verdict"] == "PASS" {
			result["verdict"], result["answer"] = "INCONCLUSIVE", "缺少同一会话的操作、输入回执或最终画面"
		}
	}
	playback := playbackKind(c)
	if !ready && playback != "" {
		if result["verdict"] != "INCONCLUSIVE" {
			result["verdict"], result["answer"] = "INCONCLUSIVE", "播放操作或同一桌面会话未确认"
		}
	} else if !ready && c["volume_comparison"] == true {
		if result["verdict"] == "PASS" {
			result["verdict"], result["answer"] = "INCONCLUSIVE", "缺少音量操作的完整回执或同一会话的确认"
		}
	} else if !ready || result["verdict"] == "PASS" && !acknowledged(c, d.Events) {
		result["verdict"], result["answer"] = "INCONCLUSIVE", "缺少已确认的图形输入或桌面清理回执"
	}
	delete(result, "pinyin_input_confirmed")
	delete(result, "volume_comparison")
	if c["volume_comparison"] == true {
		ev := d.VolumeEvidence()
		if ready && ev != nil {
			result["volume_comparison"] = ev
		}
		if result["verdict"] == "PASS" && ev["restored"] != true {
			result["verdict"], result["answer"] = "INCONCLUSIVE", "缺少同一滑块的两次拖动和精确恢复证据，请核对原图"
		}
	}
	delete(result, stationagent.VideoComparison)
	delete(result, stationagent.MusicComparison)
	if playback != "" {
		ev, advanced := d.PlaybackEvidence(playback)
		if ready && ev != nil {
			result[playback] = ev
		}
		if result["verdict"] == "PASS" && !advanced || result["verdict"] == "FAIL" && ev["reported"] != true {
			result["verdict"], result["answer"] = "INCONCLUSIVE", "缺少同一步的相邻回放画面或有效的视频计时读数"
			if playback == stationagent.MusicComparison {
				result["answer"] = "未能从同一步的两张相邻原图确认测试歌曲、暂停按钮和递增的播放时间"
			}
		}
	}
	delete(result, "setup_comparison")
	if c["setup_comparison"] != nil {
		if evidence := d.SetupEvidence(); evidence != nil {
			result["setup_comparison"] = evidence
		} else if result["verdict"] == "PASS" {
			result["verdict"], result["answer"] = "INCONCLUSIVE", "缺少已核对的本步中间画面或恢复画面"
		}
	}
	if proof := str(c, "input_proof"); proof != "" && result["verdict"] == "PASS" && !verifiedInteraction(proof, d.Events, obj(d.Screenshot, "frame")) {
		result["verdict"], result["answer"] = "INCONCLUSIVE", "未核实同一会话的打开操作、所需输入顺序或最终画面，请按原回放核对"
	}
	delete(result, "screenshot")
	if d.Screenshot == nil {
		if result["verdict"] == "PASS" || result["verdict"] == "FAIL" {
			result["verdict"], result["answer"] = "INCONCLUSIVE", "缺少本轮最终截图"
		}
	} else {
		data, _, e := r.saveScreen(str(c, "id"), d.Screenshot, 0)
		if e != nil {
			return e
		}
		result["screenshot"] = d.Screenshot["frame"]
		if check := c["pixel_check"]; check != nil && check != "" && check != false {
			im, e := decoded(data)
			var ratio float64
			if e == nil {
				ratio, e = visualframe.Nonblack(im)
			}
			if e != nil {
				result["verdict"], result["answer"] = "INCONCLUSIVE", "无法独立校验本轮截图的像素"
			} else {
				result["nonblack_ratio"] = ratio
				if ready && ratio <= .02 {
					result["verdict"], result["answer"] = "FAIL", fmt.Sprintf("桌面非黑像素占 %.1f%%。", ratio*100)
				}
			}
		}
	}
	if e := r.saveObservations(str(c, "id"), result, d.IntermediateScreenshots); e != nil {
		return e
	}
	if c["pinyin_step"] != nil {
		if ready && d.PinyinInputConfirmed(integer(c["pinyin_step"])) {
			result["pinyin_input_confirmed"] = true
		} else if result["verdict"] == "PASS" {
			result["verdict"], result["answer"] = "INCONCLUSIVE", "未核实本步拼音操作的原始按键、回执或前后画面"
		}
	}
	return nil
}

func (r *execution) runCase(ctx context.Context, b *Backend, store *stationagent.Chats, model *Model, c Object, session string) (Object, error) {
	turn, e := r.beginTurn(ctx, store, c, b.Actor)
	if e != nil {
		return nil, e
	}
	d := b.newDesktop(str(r.board, "serial"), str(c, "desktop"), session, true, obj(c, "input_limits"))
	d.CompareFirstInput = obj(r.record, "team_case") != nil && c["session"] == "desktop"
	if c["team_only"] == true {
		d.CheckDocumentInput(str(c, "desktop_probe"), str(obj(r.record, "desktop_check"), "test_file"))
	}
	message := str(c, "steps")
	if c["pinyin_step"] != nil {
		parent := r.teamDesktop
		if r.login != nil {
			parent = r.login.desktop
		}
		step := integer(c["pinyin_step"])
		e = d.BindPinyinStep(parent, step)
		message = pinyinInstructions(step) + "\n" + message
	} else if c["volume_comparison"] == true {
		d.CompareFirstInput = false
		if r.login == nil {
			return nil, problem(409, "无法核对音量用例的登录会话")
		}
		e = d.BindVolumeComparison(r.login.desktop, r.login.boot)
	} else if playback := playbackKind(c); playback != "" {
		d.CompareFirstInput = false
		media := obj(r.record, "media")
		parent, boot := r.teamDesktop, str(media, "boot_id")
		if r.login != nil {
			parent = r.login.desktop
			if boot != r.login.boot || media["session"] != r.login.session {
				parent = nil
			}
		}
		if playback == stationagent.MusicComparison && (media["state"] != "prepared" || media["music_indexed"] != true || str(media, "session") == "") {
			e = problem(409, "未确认专用桌面的测试音轨与音乐索引")
		} else {
			e = d.BindPlaybackComparison(playback, parent, boot, str(r.record, "run_id"), turn)
		}
	} else if kind := str(c, "setup_comparison"); kind != "" {
		e = d.BindSetupComparison(r.teamDesktop, kind)
	} else if session == "" {
		e = d.OpenReserved(ctx, c["session"] == "setup", false)
	} else if c["team_only"] != true && r.account["source"] == "titanx" && r.login != nil && c["session"] == "desktop" && d.Mode == "interact" {
		d.ConfirmSystemPrompt = func(ctx context.Context) error {
			err := r.login.confirmPrompt(ctx, turn, session)
			if r.login.desktop.InputUnconfirmed || r.login.backend.unknown {
				d.InputUnconfirmed = true
			}
			return err
		}
	}
	var result Object
	if e == nil {
		result, e = model.Run(ctx, message, str(c, "assertion"), d, store, turn)
	}
	if e != nil {
		result = turnFailure(e)
	}
	if result == nil {
		result = Object{"verdict": "INCONCLUSIVE", "answer": "未收到本轮图形测试结果"}
	}
	delete(result, "tools")
	result["desktop_cleanup_confirmed"] = nil
	if session == "" {
		result["desktop_cleanup_confirmed"] = closeDesktop(ctx, d)
	}
	if d.InputUnconfirmed {
		result["input_unconfirmed"] = true
	}
	delete(result, "desktop_connection")
	if d.Connection != nil {
		result["desktop_connection"] = d.Connection
	}
	ready := (session != "" || result["desktop_cleanup_confirmed"] == true) && !d.InputUnconfirmed
	if c["team_only"] == true || c["pinyin_step"] != nil || c["volume_comparison"] == true || playbackKind(c) != "" {
		ready = ready && e == nil
		if ready && r.login != nil {
			if check := r.login.current("no"); check != nil {
				ready = false
				if result["verdict"] == "PASS" {
					result["verdict"], result["answer"] = "INCONCLUSIVE", SafeError(check).Message
				}
			}
		}
	}
	err := r.judge(c, result, d, ready)
	if err != nil {
		result["verdict"], result["answer"] = "INCONCLUSIVE", SafeError(err).Message
	}
	if e = store.Finish(ctx, turn, result, 200); e != nil {
		err = e
	}
	result["id"], result["turn_id"] = c["id"], turn
	return result, err
}
