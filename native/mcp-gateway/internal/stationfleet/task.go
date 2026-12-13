//go:build decklab_registry_slice

package stationfleet

import (
	"database/sql"
	"errors"
	"regexp"
	"slices"
	"unicode/utf8"
)

var (
	taskID       = regexp.MustCompile(`^[a-f0-9]{24}$`)
	layoutDigest = regexp.MustCompile(`^[a-f0-9]{64}$`)
	// The center never controls selectors, actor, request IDs or lease fields.
	taskFields = map[string][]string{
		"board-test":     {"case", "case_revision", "rounds", "seconds"},
		"serial-command": {"command", "timeout"}, "ssh-command": {"command", "timeout"}, "adb-command": {"command", "timeout"},
		"hardware-reset": {}, "hardware-power-on": {}, "hardware-power-off": {}, "hardware-wake": {}, "hardware-enter-download": {},
		"flash-preview":  {"artifact_id", "mode", "selections", "verify", "target_storage", "reset_after", "skip_ec", "firmware_artifact_id", "firmware_table", "loader_source", "binding_revision"},
		"flash":          {"plan_id", "binding_revision"},
		"image-download": {"name", "url", "sha256"},
	}
)

func (c *command) checkJobs() error {
	rows, err := c.db.QueryContext(c.ctx, "SELECT task_id FROM jobs WHERE allocation=?", c.aid)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	for _, id := range ids {
		task, err := c.readTask(id)
		if err != nil {
			return err
		}
		if one(str(task, "state"), "running", "queued") {
			return issue(423, "原任务仍在运行")
		}
		if !one(str(task, "kind"), "image-download", "flash-preview") && (one(str(task, "outcome"), "issued", "unknown") || task["state"] == "interrupted") {
			return issue(409, "原任务的物理结果未确定，请先在工位核查", "lease-recovery")
		}
	}
	return nil
}

func (c *command) readTask(id string) (object, error) {
	answer, err := c.get("task", object{"id": id, "serial": c.serial})
	if err != nil {
		return nil, err
	}
	task := obj(answer["task"])
	if task["actor"] != c.actor || task["id"] != id {
		return nil, issue(502, "工位任务回执与当前分配不符")
	}
	return task, nil
}
func (c *command) allocatedTask() (object, error) {
	id := str(c.args, "task_id")
	if !taskID.MatchString(id) {
		return nil, issue(400, "无效的任务编号")
	}
	var found bool
	if err := c.db.QueryRowContext(c.ctx, "SELECT EXISTS(SELECT 1 FROM jobs WHERE allocation=? AND task_id=?)", c.aid, id).Scan(&found); err != nil {
		return nil, err
	}
	if !found {
		return nil, issue(403, "当前分配无权读取此任务")
	}
	return c.readTask(id)
}
func (c *command) requestTask() (object, error) {
	return c.get("task", object{"request_id": c.id, "serial": c.serial})
}

func (c *command) taskBody(kind string, params object) (string, object, error) {
	body := extend(params, c.write())
	body["request_id"] = c.id
	switch kind {
	case "image-download":
		return "image-download", body, nil
	case "flash-preview":
		caps, err := c.flashCapabilities()
		if err != nil {
			return "", nil, err
		}
		if revision, has := params["binding_revision"]; has {
			if _, ok := integer(revision); !ok || revision != caps["binding_revision"] {
				return "", nil, issue(409, "刷机绑定已变更，请重新读取")
			}
		}
		body["binding_revision"] = caps["binding_revision"]
		if str(caps, "target_id") != "" {
			body["target_id"], body["target_generation"] = caps["target_id"], caps["target_generation"]
		}
		delete(body, "connection_id")
		return "flash-plan", body, nil
	case "flash":
		plan := str(params, "plan_id")
		revision, ok := integer(params["binding_revision"])
		if !taskID.MatchString(plan) || !ok {
			return "", nil, issue(400, "请指定已查看的刷机计划及绑定版本")
		}
		var target, generation sql.NullString
		err := c.db.QueryRowContext(c.ctx, `SELECT target_id,target_generation FROM flash_previews
   WHERE allocation=? AND plan_id=? AND binding_revision=?`, c.aid, plan, revision).Scan(&target, &generation)
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil, issue(409, "请先读取本次分配的刷机预览并核对写入范围")
		}
		if err != nil {
			return "", nil, err
		}
		delete(body, "connection_id")
		if target.String != "" {
			body["target_id"], body["target_generation"] = target.String, generation.String
		}
	}
	body["kind"] = kind
	return "task-start", body, nil
}
func (c *command) startTask() (object, error) {
	kind := str(c.args, "kind")
	params := object{}
	if raw, has := c.args["params"]; has {
		params = obj(raw)
	}
	fields, ok := taskFields[kind]
	invalid := issue(400, "此任务种类或参数不支持中心分配")
	// A pre-upgrade command may have reached the collector before the
	// receipt was saved. Replay only looks up the original request ID.
	if (!ok && !(c.replay && kind == "identify")) || params == nil {
		return nil, invalid
	}
	for k := range params {
		if !slices.Contains(fields, k) {
			return nil, invalid
		}
	}
	capability := kind
	if one(kind, "flash-preview", "image-download") {
		capability = "flash"
	}
	if !c.grants(capability) {
		return nil, issue(403, "此次分配没有授权该任务")
	}
	var reply object
	var err error
	if !c.replay {
		route, body, e := c.taskBody(kind, params)
		if e != nil {
			return nil, e
		}
		reply, err = c.post(route, body)
		if err != nil && !uncertain(err) {
			return nil, err
		}
	}
	if c.replay || err != nil {
		reply, err = c.requestTask()
		if err != nil {
			return nil, issue(502, "原任务结果尚未核实")
		}
	}
	task := obj(reply["task"])
	id := str(task, "id")
	if task["request_id"] != c.id {
		if kind != "image-download" {
			return nil, issue(502, "工位任务请求编号不匹配")
		}
		// A cached artifact may be bound to more than one request. Verify this
		// exact alias under the original allocation rather than trusting its ID.
		cached, err := c.requestTask()
		if err != nil {
			return nil, err
		}
		if id == "" || obj(cached["task"])["id"] != id {
			return nil, issue(502, "镜像缓存回执不匹配")
		}
	}
	if task["actor"] != c.actor || task["kind"] != kind || !taskID.MatchString(id) {
		return nil, issue(502, "工位任务回执不匹配")
	}
	if _, err = c.db.ExecContext(c.ctx, "INSERT OR IGNORE INTO jobs VALUES(?,?)", c.aid, id); err != nil {
		return nil, err
	}
	return object{"task_id": id, "request_id": c.id, "state": task["state"]}, nil
}

func (c *command) taskResult() (object, error) {
	task, err := c.allocatedTask()
	if err != nil {
		return nil, err
	}
	if task["kind"] == "flash-preview" && task["state"] == "completed" {
		plan := obj(obj(task["result"])["plan"])
		revision, ok := integer(plan["binding_revision"])
		if !taskID.MatchString(str(plan, "id")) || !ok {
			return nil, issue(502, "工位刷机预览回执不完整")
		}
		if _, err = c.db.ExecContext(c.ctx, "INSERT OR IGNORE INTO flash_previews VALUES(?,?,?,?,?)", c.aid, plan["id"], revision, plan["target_id"], plan["target_generation"]); err != nil {
			return nil, err
		}
	}
	result := pick(task, "request_id", "kind", "state", "outcome", "progress", "result", "error")
	result["task_id"] = task["id"]
	if task["kind"] == "flash" {
		result["flash"] = pick(obj(task["flash"]), "inspection", "prepared_plan", "selection_deadline", "payload_candidates", "write_result", "verify_result", "boot_result")
	}
	return result, nil
}

func (c *command) taskLog() (object, error) {
	task, err := c.allocatedTask()
	if err != nil {
		return nil, err
	}
	if !one(str(task, "state"), "completed", "failed", "cancelled", "interrupted") {
		return nil, issue(409, "任务结束后可读取对应的串口归档", "task-not-finished")
	}
	log, err := c.get("logs", extend(c.board(), object{"task_window": task["id"]}))
	if err != nil {
		return nil, err
	}
	data, valid := log["data"].(string)
	limited, ok := log["limited"].(bool)
	if !ok || !valid {
		return nil, issue(502, "工位串口归档回执无效")
	}
	revision := hash(data)
	var offset int64
	if c.args["cursor"] != nil {
		cursor := obj(c.args["cursor"])
		if !exact(cursor, "offset", "revision") {
			return nil, issue(400, "无效的日志游标")
		}
		if cursor["revision"] != revision {
			return nil, issue(409, "日志归档已变化，请从第一页重新读取", "archive-changed")
		}
		if offset, ok = integer(cursor["offset"]); !ok || offset < 0 || offset > int64(len(data)) {
			return nil, issue(400, "无效的日志偏移")
		}
		if offset < int64(len(data)) && !utf8.RuneStart(data[offset]) {
			return nil, issue(400, "日志偏移不在字符边界")
		}
	}
	end := min(len(data), int(offset)+32*1024)
	for end < len(data) && !utf8.RuneStart(data[end]) {
		end--
	}
	var next any
	if end < len(data) {
		next = object{"offset": end, "revision": revision}
	}
	return object{"task_id": task["id"], "data": data[offset:end], "limited": limited, "total_bytes": len(data), "from": log["from"], "to": log["to"], "offset": offset, "next": next}, nil
}
