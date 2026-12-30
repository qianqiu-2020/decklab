//go:build decklab_registry_slice

package stationweb

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationagent"
	"decklab/mcp-gateway/internal/stationapi"
	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationdesktop"
)

func (p principal) agentPortCommands() bool {
	return p.owner || p.allMaintainer() || p.member != nil && p.member.Role == "maintainer"
}

func (s *Server) agentOperation(r *http.Request, p principal, d object) (object, int, error) {
	o := s.cfg.Agent
	path := r.URL.Path
	ctx := r.Context()
	id := assistant(p)
	if path == "/api/device-agent/check" {
		return s.agentCheck(r, p, d)
	}
	diagnostic := path == "/api/board-agent"
	if diagnostic {
		if !p.allMaintainer() && (p.grant == nil || p.grant.Scope != "device") {
			return nil, 0, agentError(403, "此调用需要该板卡的设备授权")
		}
		if !p.allMaintainer() {
			id = assistantIdentity{id: "web", serial: p.grant.Serial}
		}
	} else if id.id == "" {
		return nil, 0, agentError(403, "使用设备助手需要主访问凭证或板卡维护权限")
	}
	if d["allow_case_tools"] == true && (!p.owner || o.worker || !one(path, "/api/device-agent", "/api/device-agent/step")) {
		return nil, 0, agentError(403, "用例助手需要当前工位主用户的网页会话")
	}
	if path == "/api/device-agent/step" {
		if d["allow_case_tools"] == true {
			for key := range d {
				if !one(key, "request_id", "step", "token", "method", "allow_case_tools", "case_approval_id", "decline_case") {
					return nil, 0, agentError(400, "用例确认只能引用待处理的原步骤")
				}
			}
			if _, ok := d["decline_case"].(bool); has(d, "decline_case") && (!ok || d["decline_case"] != true || !has(d, "case_approval_id")) {
				return nil, 0, agentError(400, "用例取消参数无效")
			}
			if has(d, "case_approval_id") && stationagent.CheckID(str(d, "case_approval_id")) != nil {
				return nil, 0, agentError(400, "用例确认编号无效")
			}
		} else if has(d, "case_approval_id") || has(d, "decline_case") {
			return nil, 0, agentError(400, "本轮未启用用例助手")
		}
		turn, token, method := str(d, "request_id"), str(d, "token"), str(d, "method")
		n, ok := d["step"].(json.Number)
		step, e := n.Int64()
		if !ok || e != nil || step < 0 || !one(method, "model", "tools/call") || stationagent.CheckID(turn, token) != nil {
			return nil, 0, agentError(400, "设备助手步骤无效")
		}
		return o.turns.AdvanceBrowser(ctx, turn, id.id, token, method, int(step), d["allow_case_tools"] == true, str(d, "case_approval_id"), d["decline_case"] == true)
	}
	if r.Method == "GET" || one(path, "/api/device-agent/config", "/api/device-agent/runtime") {
		rev := ""
		if r.Method == "POST" {
			if !p.owner {
				return nil, 0, agentError(403, "只有主访问凭证可以修改设备助手的模型和运行配置")
			}
			if path == "/api/device-agent/config" {
				var e error
				rev, e = stationagent.SaveModel(o.Base, o.Root, d)
				var f *stationagent.Error
				if errors.As(e, &f) && f.Status == 409 {
					return object{"error": f.Message, "code": "model-endpoint-changed"}, 409, nil
				}
				if e != nil {
					return nil, 0, e
				}
			} else if len(d) != 0 {
				return nil, 0, agentError(400, "重新准备运行环境时无需提交模型配置")
			}
		}
		status := stationagent.ModelStatus(o.Base, o.Root)
		if rev != "" && status["config_revision"] != rev {
			return object{"error": "模型配置已变化，请核对当前配置后再保存", "code": "model-endpoint-changed"}, 409, nil
		}
		if !p.owner {
			status = object{"available": status["available"], "configured": status["configured"], "runtime": status["runtime"], "can_configure": false}
		}
		// Mac requires a bundled worker even for a configured desktop.
		// Other platforms may use a board-specific helper instead.
		if runtime.GOOS == "darwin" {
			status["desktop_available"] = stationdesktop.MacExecutable(o.Root) != ""
		}
		status["visual_cases"] = p.owner && status["desktop_available"] != false && stationagent.RunnerPath(o.Root) != ""
		status["case_tools"] = p.owner
		status["board_commands"] = true
		status["port_commands"] = p.agentPortCommands()
		status["terminal_observe"] = true
		return status, 200, nil
	}
	return s.agentStart(r, p, id, d, diagnostic)
}
func (s *Server) agentCheck(r *http.Request, p principal, d object) (object, int, error) {
	ctx := r.Context()
	o := s.cfg.Agent
	if !p.owner {
		if !p.allMaintainer() && (p.grant == nil || p.grant.Scope != "device") {
			return nil, 0, agentError(403, "需要主访问凭证或板卡设备授权")
		}
		if str(d, "key") == "" || str(d, "connection_id") == "" || !strField(d, "key", 256) || !strField(d, "connection_id", 80) {
			return nil, 0, agentError(400, "图形模型检查请求无效")
		}
		board := s.agentBoard(r, p, d, assistantIdentity{serial: p.grant.Serial}, "")
		row, e := board.Selected(ctx)
		if e != nil {
			return nil, 0, e
		}
		if row == nil || p.allMaintainer() && str(row, "serial") == "" {
			return nil, 0, agentError(404, "板卡不在授权范围内或连接已变化")
		}
		if e = board.Check(ctx); e != nil {
			return nil, 0, e
		}
	}
	m, e := stationagent.ModelConfig(o.Base, o.Root)
	if e != nil {
		return object{"ready": false, "runtime": "unconfigured", "answer": "设备助手的模型未配置，请核对模型设置"}, 200, nil
	}
	e = m.Ready(ctx)
	var f *stationagent.Error
	if errors.As(e, &f) && f.Details != nil {
		return object{"ready": false, "runtime": "ready", "answer": f.Message, "model_error": f.Details}, 200, nil
	}
	if e != nil {
		return nil, 0, e
	}
	return object{"ready": true, "runtime": "ready", "answer": "已验证图片读取和工具调用"}, 200, nil
}

type assistantRequest struct {
	chat, turn, message, mode, assertion   string
	visual, stream, browser, cases, resume bool
	limits                                 object
}

func parseAssistant(d object, owner, diagnostic bool) (assistantRequest, error) {
	invalid := agentError(400, "设备助手请求无效")
	var v assistantRequest
	for _, k := range []string{"share_serial", "allow_visual_cases", "allow_case_tools", "resume_only", "allow_board_commands", "share_terminal", "include_screenshot", "initial_setup", "stream_answer", "browser_execution"} {
		if _, ok := d[k].(bool); has(d, k) && !ok {
			return v, invalid
		}
	}
	if !has(d, "desktop") {
		d["desktop"] = "none"
	}
	v.message = strings.TrimSpace(str(d, "message"))
	v.mode = str(d, "desktop")
	v.assertion = strings.TrimSpace(str(d, "assertion"))
	v.stream = d["stream_answer"] == true
	v.browser = d["browser_execution"] == true
	v.visual = d["allow_visual_cases"] == true
	key, conn := str(d, "key"), str(d, "connection_id")
	commands := d["allow_board_commands"] == true || d["share_terminal"] == true
	v.cases = d["allow_case_tools"] == true
	v.resume = d["resume_only"] == true
	if v.resume && (!v.cases || str(d, "request_id") == "" || str(d, "chat_id") == "") {
		return v, invalid
	}
	if v.cases && (!owner || !v.browser || diagnostic || commands || v.visual || v.mode != "none" || d["share_serial"] == true || v.assertion != "" || key == "" || conn == "") {
		return v, invalid
	}
	if v.message == "" || utf8.RuneCountInString(v.message) > 2000 || !strField(d, "key", 256) || !strField(d, "connection_id", 80) || !one(v.mode, "none", "observe", "interact") || !strField(d, "assertion", 2000) || str(d, "assertion") != "" && (v.assertion == "" || v.mode == "none") ||
		(commands || v.stream || v.browser) && (diagnostic || v.assertion != "") || v.visual && (!owner || v.assertion != "") ||
		(!owner || commands || v.visual || v.mode != "none") && (key == "" || conn == "") || diagnostic && (v.mode != "none" || d["chat_id"] != nil || d["request_id"] != nil) ||
		d["include_screenshot"] == true || d["initial_setup"] == true || d["run_title"] != nil {
		return v, invalid
	}
	var e error
	v.limits, e = stationagent.CheckLimits(v.mode, d["input_limits"])
	if e != nil || v.limits != nil && v.assertion == "" {
		return v, invalid
	}
	v.chat, v.turn = str(d, "chat_id"), str(d, "request_id")
	if d["chat_id"] == nil {
		v.chat = stationagent.NewID()
	}
	if d["request_id"] == nil {
		v.turn = stationagent.NewID()
	}
	return v, stationagent.CheckID(v.chat, v.turn)
}
func (v assistantRequest) document(id assistantIdentity, b *stationagent.Board, board object, diagnostic bool) object {
	target := str(board, "label")
	if target == "" {
		target = str(board, "hostname")
	}
	if target == "" {
		target = b.Key
	}
	binding := str(board, "serial")
	if board != nil && binding == "" {
		binding = b.Key + "@" + b.ConnectionID
	}
	source, fp := "web", ""
	switch {
	case v.assertion != "":
		source = "visual"
	case diagnostic:
		source = "diagnostics"
	default:
		fields := []any{b.Key, b.ConnectionID, b.ShareSerial, v.mode, v.visual, b.Commands, b.ShareTerminal, v.stream}
		if v.browser {
			fields = append(fields, true)
		}
		fp = fmt.Sprintf("%x", sha256.Sum256([]byte(stationconfig.ASCIIJSON(fields))))
		if v.cases {
			fp = stationagent.CaseTurnPrefix + fp
		}
	}
	return object{"chat_id": v.chat, "turn_id": v.turn, "source": source, "target": target, "board": binding, "message": v.message, "request_fingerprint": fp, "resume_only": v.resume, "principal": id.id, "principal_name": id.name}
}
func (s *Server) agentStart(r *http.Request, p principal, id assistantIdentity, d object, diagnostic bool) (object, int, error) {
	ctx := r.Context()
	o := s.cfg.Agent
	v, e := parseAssistant(d, p.owner, diagnostic)
	if e != nil {
		return nil, 0, e
	}
	var release func()
	if v.cases {
		release, e = s.cfg.Updates.HoldWebCaseTurn()
		if e != nil {
			return nil, 0, agentError(423, "DeckLab 暂时无法确认更新状态，请稍后再试")
		}
		defer func() {
			if release != nil {
				release()
			}
		}()
	}
	m, e := stationagent.ModelConfig(o.Base, o.Root)
	if e != nil {
		return nil, 0, e
	}
	b := s.agentBoard(r, p, d, id, v.turn)
	var board object
	if b.Key != "" {
		if b.ConnectionID != "" {
			board, e = b.Selected(ctx)
			if e != nil {
				return nil, 0, e
			}
		}
		if board == nil {
			return nil, 0, agentError(409, "原板卡连接已改变，请重新选择在线设备")
		}
		b.Serial = str(board, "serial")
		if b.Serial == "" {
			if b.ShareTerminal || v.mode != "none" || v.visual || v.cases || diagnostic ||
				b.Commands && (board["management_mode"] != "port" || !p.agentPortCommands()) {
				return nil, 0, agentError(409, "请选择已识别的在线板卡")
			}
		}
	}
	if b.Commands {
		b.Actor = "device-agent/" + v.chat
	}
	c, e := stationagent.OpenChats(ctx, o.Base)
	if e != nil {
		return nil, 0, e
	}
	previous, history, e := c.Start(ctx, v.document(id, b, board, diagnostic))
	if e != nil {
		c.Close()
		return nil, 0, e
	}
	if previous != nil {
		c.Close()
		if v.browser {
			if state := o.turns.Resume(v.turn, id.id); state != nil {
				state["chat_id"] = v.chat
				state["turn_id"] = v.turn
				return state, 202, nil
			}
		}
		if v.resume && previous["state"] == "running" {
			return nil, 0, agentError(409, "会话已中断，未重复执行。请按原编号核对用例库和任务结果")
		}
		status := 200
		if previous["state"] == "running" {
			status = 202
		}
		return object{"chat_id": v.chat, "turn_id": v.turn, "turn": previous}, status, nil
	}
	opts := stationagent.TurnOptions{
		Message: v.message, Assertion: v.assertion, TurnID: v.turn, ConnectionID: b.ConnectionID,
		History: history, Chats: c, Library: v.visual, Commands: b.Commands, PortCommands: b.Commands && b.Serial == "",
		Terminal: b.ShareTerminal, Stream: v.stream, Browser: v.browser, Check: b.Check, Call: b.Call,
	}
	if v.cases {
		opts.Cases = &stationagent.CaseWorkspace{Session: s.planSession(r, p), Board: stationapi.Attachment{Key: b.Key, Serial: b.Serial, Connection: b.ConnectionID}}
		opts.Call = nil
	}
	desktop := &assistantDesktop{server: s, board: b, collaborator: id.collaborator}
	if v.mode != "none" {
		opts.Desktop = &stationagent.DesktopTurn{Serial: b.Serial, Mode: v.mode, InputLimits: v.limits, Check: b.Check, Request: desktop.request}
	}
	finish := func(res object, status int) object {
		defer c.Close()
		cleanup, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		b.ReturnInputs(cleanup)
		if desktop.grant != nil {
			ok := desktop.revoke(cleanup)
			res["desktop_cleanup_confirmed"] = ok
			if !ok && res["verdict"] != nil {
				res["verdict"] = "INCONCLUSIVE"
			}
		}
		if v.limits != nil {
			res["input_limits"] = v.limits
		}
		if c.Finish(cleanup, v.turn, res, status) != nil {
			res["history_error"] = "远程操作已结束，会话记录写入失败"
		}
		res["chat_id"], res["turn_id"] = v.chat, v.turn
		return res
	}
	turn, e := m.Start(ctx, opts)
	if e != nil {
		var f *stationagent.Error
		if !errors.As(e, &f) {
			f = agentError(503, "设备助手未能开始当前操作")
		}
		return finish(object{"error": f.Message}, f.Status), f.Status, nil
	}
	var res object
	if v.browser {
		onFinish := finish
		if done := release; done != nil {
			onFinish = func(res object, status int) object {
				defer done()
				return finish(res, status)
			}
		}
		res, e = o.turns.Start(turn, id.id, onFinish)
		if e == nil {
			release = nil // held by the turn until completion or expiry
			res["chat_id"], res["turn_id"] = v.chat, v.turn
			return res, 202, nil
		}
	} else {
		res, e = turn.Run(ctx)
	}
	turn.Close()
	status := 200
	if e != nil {
		res, status = turn.Failure(e)
	}
	return finish(res, status), status, nil
}
