//go:build decklab_registry_slice

package stationagent

import (
	"context"
	"decklab/mcp-gateway/internal/stationapi"
	"encoding/base64"
	"errors"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

func refused(s string) Object { return Object{"error": s, "outcome": "not-issued"} }
func (b *Board) shared(ctx context.Context, sid, kind string) (Object, error) {
	rows, e := b.sessions(ctx)
	if e != nil {
		return nil, e
	}
	for _, k := range []string{"adb", "ssh"} {
		for _, row := range rows {
			if row["kind"] == k && (sid == "" || row["sid"] == sid) && (kind == "" || kind == k) && (row["actor"] == b.Actor || controller(row)["actor"] == b.Actor) {
				return row, nil
			}
		}
	}
	return nil, nil
}
func (b *Board) conflict(ctx context.Context, sid, message string, current Object) Object {
	v := refused(message)
	v["sid"] = sid
	v["channel"] = channel(sid)
	v["terminal_access"] = "observe"
	v["controller"] = current
	if b.ShareTerminal {
		if tail, e := b.observe(ctx, Object{"session_id": sid}); e == nil {
			v["observation"] = tail
		}
	}
	return v
}
func (b *Board) waitControl(ctx context.Context, borrowed string) (string, Object) {
	if borrowed == "serial" {
		return "", nil
	}
	sid := borrowed
	deadline := time.Now().Add(10 * time.Second)
	for {
		row, e := b.shared(ctx, sid, "")
		if e != nil {
			return "", refused("无法核对原终端控制权，命令未下发")
		}
		if row == nil {
			if sid == "" {
				return "", nil
			}
			return "", Object{"error": "原终端会话已关闭或控制权已变化，命令未下发", "outcome": "not-issued", "sid": sid, "channel": channel(sid)}
		}
		sid = str(row["sid"])
		holder := controller(row)
		if holder["actor"] == "" || holder["actor"] == b.Actor {
			return sid, nil
		}
		if time.Now().After(deadline) || wait(ctx, 400*time.Millisecond) != nil {
			return "", b.conflict(ctx, sid, "终端由其他操作者控制，请在原会话旁观", holder)
		}
	}
}
func (b *Board) command(ctx context.Context, args Object) Object {
	if !b.Commands || b.Actor == "" || b.Key == "" || b.ConnectionID == "" {
		return refused("本轮没有允许执行板端命令")
	}
	cmd, preferred := str(args["command"]), first(args["channel"], "auto")
	if strings.TrimSpace(cmd) == "" || len(cmd) > 2048 || !utf8.ValidString(cmd) || strings.IndexFunc(cmd, func(r rune) bool { return r == 127 || r < 32 && r != '\n' }) >= 0 || !slices.Contains([]string{"auto", "ssh", "adb", "serial"}, preferred) {
		return refused("请提交不超过 2048 字节的板端命令")
	}
	if b.Serial == "" {
		return b.portCommand(ctx, cmd, preferred)
	}
	if board, e := b.Selected(ctx); e != nil || board == nil {
		return refused("请选择已识别的在线板卡并核对当前连接")
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	borrowed := ""
	if len(b.order) > 0 {
		borrowed = b.order[len(b.order)-1]
	}
	if borrowed == "serial" && preferred == "auto" {
		preferred = "serial"
	}
	sid, blocked := b.waitControl(ctx, borrowed)
	if blocked != nil {
		return blocked
	}
	original := channel(sid)
	channels := []string{"ssh", "adb", "serial"}
	if preferred != "auto" {
		channels = []string{preferred}
	} else if original == "adb" {
		channels[0], channels[1] = "adb", "ssh"
	}
	if b.check(ctx) != nil {
		return refused("设备助手授权已撤销或过期")
	}
	claim, e := b.request(ctx, "input-claim", Object{"scope": "board", "ttl": 120}, true)
	proof := obj(claim["execution_lease"])
	if e != nil || proof == nil {
		var f *Error
		if errors.As(e, &f) && f.Status == 423 && b.ShareTerminal && b.ShareSerial {
			if v, err := b.original(ctx, "serial"); err == nil {
				owner := obj(v["input_owner"])
				if owner != nil && owner["scope"] != "board" && owner["actor"] != b.Actor {
					return b.conflict(ctx, "serial", "串口由其他操作者控制，请在原会话旁观", summary(owner))
				}
			}
		}
		return refused(agentMessage(e, "占用回执待核对，本轮未下发命令"))
	}
	release := true
	defer func() {
		if release {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			defer cancel()
			_, _ = b.request(cleanup, "input-release", Object{"scope": "board", "connection_id": "", "execution_lease": proof}, true)
		}
	}()
	attempts := []Object{}
	out := refused("板卡命令等待超时")
	for _, kind := range channels {
		if b.check(ctx) != nil {
			out = refused("设备助手授权已撤销或过期")
			break
		}
		if board, err := b.Selected(ctx); err != nil || board == nil {
			out = refused("原板卡连接已变化，已停止下发")
			break
		}
		if ctx.Err() != nil {
			break
		}
		if sid != "" && kind != original {
			row, e := b.shared(ctx, sid, original)
			if e != nil || row == nil {
				out = refused("无法核对原终端，命令未下发")
				out["sid"] = sid
				break
			}
			current := controller(row)
			if current["actor"] != "" && current["actor"] != b.Actor {
				out = b.conflict(ctx, sid, "终端由其他操作者控制", current)
				break
			}
		}
		if kind == "adb" || kind == original {
			bound := ""
			if kind == original {
				bound = sid
			}
			out = b.interactive(ctx, cmd, bound, kind, proof)
			release = out["outcome"] != "unknown"
			attempts = append(attempts, picked(out, "channel", "outcome", "sid"))
			if yes(out["blocked"]) || out["outcome"] != "not-issued" {
				break
			}
			continue
		}
		var next bool
		out, release, next = b.startTask(ctx, cmd, kind, proof)
		attempts = append(attempts, picked(out, "channel", "outcome", "id", "error"))
		if !next {
			break
		}
	}
	out["attempts"] = attempts
	return out
}

// A managed port may be at a firmware prompt. Use the collector's raw input
// path without a shell frame, login, board lease or transport fallback.
func (b *Board) portCommand(ctx context.Context, cmd, preferred string) Object {
	if preferred != "serial" && preferred != "auto" || strings.Contains(cmd, "\n") {
		return refused("接口模式仅支持单行串口命令")
	}
	if b.portUnconfirmed {
		return refused("上次串口写入结果未确认，本轮已停止写入，请核对原终端")
	}
	board, err := b.Selected(ctx)
	if err != nil || board == nil || board["management_mode"] != "port" || str(board["serial"]) != "" {
		return refused("原接口连接已变化，请重新选择在线接口")
	}
	if board["input_owner"] != nil {
		return refused("串口输入已被占用，命令未下发")
	}
	if b.check(ctx) != nil || ctx.Err() != nil {
		return refused("授权已失效或请求已取消，命令未下发")
	}
	line := cmd + "\r"
	receipt, err := b.request(ctx, "session-send", Object{"sid": "serial", "data": line}, true)
	var f *Error
	if errors.As(err, &f) && f.Status >= 400 && f.Status < 500 && f.Status != 408 {
		return refused(f.Message)
	}
	n, ok := integer(receipt["written"])
	if err != nil || !yes(receipt["ok"]) || receipt["key"] != b.Key || !ok || n != len(line) {
		b.portUnconfirmed = true
		return Object{"channel": "serial", "outcome": "unknown", "error": "串口写入结果未确认，请核对原终端，勿重复发送"}
	}
	return Object{"channel": "serial", "outcome": "acknowledged", "written": n}
}

func (b *Board) startTask(ctx context.Context, cmd, kind string, proof Object) (result Object, release, next bool) {
	id := NewID()
	taskKind := kind + "-command"
	result = Object{"channel": kind, "request_id": id, "outcome": "unknown"}
	v, e := b.request(ctx, "task-start", Object{"request_id": id, "kind": taskKind, "command": cmd, "timeout": 12, "execution_lease": proof}, true)
	var f *Error
	if errors.As(e, &f) && f.Status < 500 && f.Status != 408 {
		result["error"] = f.Message
		result["outcome"] = "not-issued"
		return result, true, f.Status == 404 || f.Status == 409
	}
	task := obj(v["task"])
	// A lost response only permits reading the original request ID. Never
	// resubmit or try a second transport without an explicit not-issued receipt.
	if e != nil {
		task = nil
	}
	for {
		if task == nil {
			row, err := b.request(ctx, "task", Object{"request_id": id}, false)
			if err != nil {
				break
			}
			task = obj(row["task"])
		}
		if task["kind"] != taskKind || task["request_id"] != id || str(task["id"]) == "" || result["id"] != nil && result["id"] != task["id"] {
			break
		}
		result["id"] = task["id"]
		if slices.Contains(terminalStates, str(task["state"])) {
			execution := first(task["outcome"], "unknown")
			data := obj(task["result"])
			receipt := obj(data[kind+"_receipt"])
			result["outcome"] = execution
			result["state"] = task["state"]
			if execution == "not-issued" {
				result["error"] = limit(first(task["error"], "命令未下发"), 240)
				return result, true, true
			}
			if _, ok := integer(receipt["exit_code"]); !ok {
				result["error"] = "未收到板端退出回执，请查看原任务"
			}
			result["exit_code"] = receipt["exit_code"]
			out, errText := str(receipt["stdout"]), str(receipt["stderr"])
			result["stdout"] = limit(out, 8192)
			result["stderr"] = limit(errText, 4096)
			result["output_truncated"] = number(receipt["stdout_truncated_bytes"]) > 0 || number(receipt["stderr_truncated_bytes"]) > 0 || out != result["stdout"] || errText != result["stderr"]
			return result, yes(data["cleanup_confirmed"]), false
		}
		if wait(ctx, 250*time.Millisecond) != nil {
			break
		}
		task = nil
	}
	result["error"] = "原任务执行回执待核对，请按任务或请求编号查询"
	return result, false, false
}

func (b *Board) interactive(ctx context.Context, cmd, sid, kind string, proof Object) Object {
	out := Object{"channel": kind, "outcome": "not-issued"}
	bad := func(s string) Object { out["error"] = s; return out }
	row, e := b.shared(ctx, sid, kind)
	if e != nil || sid != "" && row == nil {
		out["sid"] = sid
		out["blocked"] = true
		return bad("原终端会话已关闭或控制权已变化，命令未下发")
	}
	if row != nil {
		sid = str(row["sid"])
		holder := controller(row)
		if holder["actor"] != "" && holder["actor"] != b.Actor {
			out = b.conflict(ctx, sid, "终端由其他操作者控制", holder)
			out["blocked"] = true
			return out
		}
	} else {
		res, e := b.request(ctx, "adb-connect", Object{"execution_lease": proof}, true)
		if e != nil {
			return bad(agentMessage(e, "无法读取终端，请查看原会话"))
		}
		sid = str(res["sid"])
	}
	if channel(sid) != kind {
		return bad("无法确认终端会话编号")
	}
	out["sid"] = sid
	line, parse, e := stationapi.AgentCommandFrame(cmd)
	if e != nil {
		return bad("板端命令无效")
	}
	read := func(off int) (Object, error) {
		return b.request(ctx, "session", Object{"sid": sid, "off": off, "window": "page", "max_bytes": 65536, "wait": 0}, false)
	}
	head, e := read(math.MaxInt64)
	off, ok := integer(head["off"])
	if e != nil || head["key"] != b.Key || head["sid"] != sid || !yes(head["alive"]) || !ok || off < 0 || off == math.MaxInt64 {
		return bad("终端已断开或输出位置无效")
	}
	if writable, exists := head["terminal_writable"]; exists && !yes(writable) {
		out = b.conflict(ctx, sid, "终端由其他操作者控制", controller(head))
		out["blocked"] = true
		return out
	}
	out["start_off"] = off
	out["off"] = off
	if b.check(ctx) != nil || ctx.Err() != nil {
		return bad("等待终端超时，命令未下发")
	}
	out["outcome"] = "unknown"
	sent, e := b.request(ctx, "session-send", Object{"sid": sid, "data": line, "execution_lease": proof}, true)
	if e != nil || !yes(sent["ok"]) {
		return bad("未收到终端输入回执，请查看原会话")
	}
	var captured []byte
	for ctx.Err() == nil {
		v, e := read(off)
		if e != nil {
			return bad("无法读取终端，请查看原会话")
		}
		encoded, valid := v["data_b64"].(string)
		raw, e := base64.StdEncoding.DecodeString(encoded)
		end, ok := integer(v["off"])
		start, has := integer(v["start_off"])
		if !valid || e != nil || v["key"] != b.Key || v["sid"] != sid || !ok || end != off+len(raw) || yes(v["gap"]) || v["start_off"] != nil && (!has || start != off) {
			return bad("命令输出有缺口，请查看原会话")
		}
		off = end
		out["off"] = off
		if len(captured)+len(raw) > 1<<20 {
			return bad("命令输出超过读取上限，请查看原会话")
		}
		captured = append(captured, raw...)
		if len(raw) > 0 {
			if text, code := parse(captured); code >= 0 {
				out["outcome"] = "observed"
				out["exit_code"] = code
				out["stdout"] = limit(text, 8192)
				out["output_truncated"] = text != out["stdout"]
				return out
			}
		}
		if !yes(v["alive"]) {
			return bad("终端已断开，命令结果待核对")
		}
		if !yes(v["more"]) || len(raw) == 0 {
			if wait(ctx, 150*time.Millisecond) != nil {
				break
			}
		}
	}
	return bad("等待命令回显超时，请查看原会话")
}
