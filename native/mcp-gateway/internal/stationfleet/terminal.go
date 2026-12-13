//go:build decklab_registry_slice

package stationfleet

import (
	"database/sql"
	"encoding/base64"
	"errors"
	"math"
	"regexp"
	"time"
)

var sessionID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,100}$`)

func (c *command) terminal() (object, error) {
	if c.kind == "terminal-open" {
		channel := str(c.args, "channel")
		if !one(channel, "serial", "ssh", "adb") {
			return nil, issue(400, "不支持此终端通道")
		}
		if !c.grants(channel) {
			return nil, issue(403, "此次分配没有授权该通道")
		}
		sid := "serial"
		var origin int64
		var err error
		if channel == "serial" {
			origin, err = c.tail()
		} else {
			sid, err = c.connect(channel)
		}
		if err != nil || sid == "" {
			return nil, err
		}
		_, err = c.db.ExecContext(c.ctx, "INSERT OR IGNORE INTO terminals(allocation,sid,channel,start_offset) VALUES(?,?,?,?)", c.aid, sid, channel, origin)
		return object{"session_id": sid}, err
	}
	sid := str(c.args, "session_id")
	denied := issue(403, "当前分配无权访问此终端")
	if !one(c.kind, "terminal-read", "terminal-write", "terminal-close") || !sessionID.MatchString(sid) {
		return nil, denied
	}
	var start sql.NullInt64
	err := c.db.QueryRowContext(c.ctx, "SELECT start_offset FROM terminals WHERE allocation=? AND sid=?", c.aid, sid).Scan(&start)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, denied
	}
	if err != nil {
		return nil, err
	}
	switch c.kind {
	case "terminal-read":
		return c.readTerminal(sid, start)
	case "terminal-write":
		text := str(c.args, "text")
		if len(text) < 1 || len(text) > 16384 {
			return nil, issue(400, "无效的终端输入长度")
		}
		// A write can never be retried based on the lack of a local receipt.
		if c.replay {
			return nil, issue(502, "终端输入已提交但回执未确认，请先查看输出")
		}
		if _, err = c.post("session-send", extend(c.write(), object{"sid": sid, "data": text})); err != nil {
			return nil, err
		}
		return object{"session_id": sid, "sent": true}, nil
	default:
		if sid != "serial" {
			if _, err = c.post("session-close", extend(c.write(), object{"sid": sid})); err != nil {
				return nil, err
			}
		}
		_, err = c.db.ExecContext(c.ctx, "DELETE FROM terminals WHERE allocation=? AND sid=?", c.aid, sid)
		return object{"closed": true}, err
	}
}

func (c *command) tail() (int64, error) {
	answer, err := c.get("session", extend(c.target(), object{"sid": "serial", "off": int64(math.MaxInt64), "wait": "0"}))
	if err != nil {
		return 0, err
	}
	if answer["sid"] != "serial" || answer["alive"] != true {
		return 0, issue(409, "串口未连接")
	}
	off, ok := integer(answer["off"])
	if !ok || off < 0 || answer["data_b64"] != "" {
		return 0, issue(502, "工位串口偏移无效")
	}
	return off, nil
}

func (c *command) readTerminal(sid string, start sql.NullInt64) (object, error) {
	var offset int64
	if value, has := c.args["offset"]; has {
		v, ok := integer(value)
		if !ok || v < 0 {
			return nil, issue(400, "无效的输出偏移")
		}
		offset = v
	}
	origin := start.Int64
	if !start.Valid {
		// A legacy serial session without a visibility boundary starts at the
		// current tail. Never disclose output predating this allocation.
		var err error
		if sid == "serial" {
			origin, err = c.tail()
			if err != nil {
				return nil, err
			}
		}
		if _, err = c.db.ExecContext(c.ctx, "UPDATE terminals SET start_offset=? WHERE allocation=? AND sid=?", origin, c.aid, sid); err != nil {
			return nil, err
		}
	}
	if origin < 0 || offset > math.MaxInt64-origin {
		return nil, issue(400, "无效的输出偏移")
	}
	reply, err := c.get("session", extend(c.target(), object{"sid": sid, "off": origin + offset, "wait": "0"}))
	if err != nil {
		return nil, err
	}
	raw, ok := reply["data_b64"].(string)
	data, err := base64.StdEncoding.Strict().DecodeString(raw)
	end, valid := integer(reply["off"])
	if !ok || !valid || err != nil || reply["sid"] != sid || end < origin+offset || end-origin-offset < int64(len(data)) {
		return nil, issue(502, "无效的工位终端回执")
	}
	first := end - origin - int64(len(data))
	block := data[:min(len(data), 16<<10)]
	return c.finishRead(object{"session_id": sid, "off": first + int64(len(block)), "gap": first > offset, "alive": reply["alive"] == true, "data_b64": base64.StdEncoding.EncodeToString(block)}, c.target())
}

func (c *command) connect(channel string) (string, error) {
	kind := channel + "-connect"
	var answer object
	var err error
	if c.replay {
		answer, err = c.requestTask()
	} else {
		answer, err = c.post("task-start", extend(c.write(), object{"kind": kind, "request_id": c.id}))
	}
	if err != nil {
		if uncertain(err) || c.replay && failure(err).Status == 404 {
			if c.deadline > time.Now().Unix() {
				return "", nil
			}
			return "", issue(502, "原终端创建回执未确认")
		}
		return "", err
	}
	task := obj(answer["task"])
	targets, _ := task["targets"].([]any)
	if len(targets) != 1 || task["request_id"] != c.id || task["actor"] != c.actor || task["kind"] != kind || obj(targets[0])["serial"] != c.serial || obj(targets[0])["connection_id"] != c.binding {
		return "", issue(502, "工位终端任务回执与原分配不符")
	}
	state := str(task, "state")
	if one(state, "queued", "running") && c.deadline > time.Now().Unix() {
		return "", nil
	}
	result := obj(task["result"])
	sid := str(result, "sid")
	if state == "completed" && result["ok"] == true && sid != "serial" && sessionID.MatchString(sid) {
		return sid, nil
	}
	if one(state, "cancelled", "failed") && !one(str(task, "outcome"), "issued", "unknown") {
		code := str(result, "code")
		if !shortCode.MatchString(code) {
			code = ""
		}
		return "", issue(409, "工位未能打开原终端任务", code)
	}
	return "", issue(502, "原终端创建结果待核对")
}
