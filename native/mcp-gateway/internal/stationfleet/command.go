//go:build decklab_registry_slice

package stationfleet

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"time"

	"decklab/mcp-gateway/internal/stationconfig"
)

type allocation struct {
	id, resource, key, serial, binding, actor, token, lease, state, caps string
	generation                                                           int64
}

func lookup(ctx context.Context, db *sql.DB, id string) (allocation, error) {
	var a allocation
	err := db.QueryRowContext(ctx, `SELECT id,resource,key,serial,binding,actor,token,lease_id,state,capabilities,generation
 FROM allocations WHERE id=?`, id).Scan(&a.id, &a.resource, &a.key, &a.serial, &a.binding, &a.actor, &a.token, &a.lease, &a.state, &a.caps, &a.generation)
	if errors.Is(err, sql.ErrNoRows) {
		return allocation{}, nil
	}
	return a, err
}
func (a allocation) grants(capability string) bool {
	var allowed []string
	return json.Unmarshal([]byte(a.caps), &allowed) == nil && slices.Contains(allowed, capability)
}
func (a allocation) proof() object {
	return object{"id": a.lease, "token": a.token, "generation": a.generation}
}
func (a allocation) target() object {
	return object{"key": a.key, "serial": a.serial, "connection_id": a.binding}
}
func (a allocation) board() object { return object{"key": a.key, "serial": a.serial} }
func (a allocation) write() object { return extend(a.target(), object{"execution_lease": a.proof()}) }
func (a allocation) owns(owner object) bool {
	generation, ok := integer(owner["generation"])
	return ok && owner["id"] == a.lease && owner["actor"] == a.actor && generation == a.generation
}

type command struct {
	ctx                                      context.Context
	db                                       *sql.DB
	node                                     *Node
	id, aid, kind, serial, binding, resource string
	replay                                   bool
	deadline                                 int64
	args                                     object
	allocation
}

func (c *command) get(route string, query object) (object, error) {
	return c.node.request(c.ctx, route, c.actor, query, nil)
}
func (c *command) post(route string, body object) (object, error) {
	return c.node.request(c.ctx, route, c.actor, nil, body)
}

// process is only called while holding the cross-process dispatch lock.
// The signature and command ID survive crashes independently of the receipt.
// A resumed command must observe prior work before taking any new action.
func (n *Node) process(ctx context.Context, db *sql.DB, m object) (bool, error) {
	c := command{ctx: ctx, db: db, node: n, id: str(m, "command_id"), aid: str(m, "allocation_id"), kind: str(m, "kind"), serial: str(m, "serial"), binding: str(m, "connection_id"), resource: str(m, "resource_id"), args: obj(m["args"])}
	if !idPattern.MatchString(c.id) || !idPattern.MatchString(c.aid) || c.kind == "" {
		return false, issue(502, "中心返回的操作编号或类型无效")
	}
	sig := hash(stationconfig.CompactASCII(m))
	var old string
	var receipt sql.NullString
	err := db.QueryRowContext(ctx, "SELECT signature,receipt FROM commands WHERE id=?", c.id).Scan(&old, &receipt)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		_, err = db.ExecContext(ctx, "INSERT INTO commands(id,signature,allocation,kind) VALUES(?,?,?,?)", c.id, sig, c.aid, c.kind)
		if err != nil {
			return false, err
		}
	case err != nil:
		return false, err
	case old != sig:
		return false, issue(409, "中心操作编号被重复用于不同请求")
	case receipt.Valid:
		_, err = db.ExecContext(ctx, "UPDATE commands SET pending=1 WHERE id=?", c.id)
		return err == nil, err
	default:
		c.replay = true
	}
	result, err := c.execute(m)
	if err == nil && result == nil {
		return false, nil
	}
	status := "ok"
	if err != nil {
		var e *Error
		if !errors.As(err, &e) {
			return false, err
		}
		status = "failed"
		code := e.Code
		if code == "" {
			code = "station-error"
		}
		switch {
		case one(c.kind, "task-get", "task-serial-log", "terminal-read") && uncertain(err) && !one(code, "stale-lease", "lease-recovery"):
			code = "collector-read-unavailable"
		case uncertain(err) || one(code, "stale-lease", "lease-recovery"):
			status = "unknown"
		case e.Status == 423 || one(code, "input-owned", "busy"):
			status = "busy"
		}
		result = object{"error": e.Message, "code": code}
	} else if b, e := json.Marshal(result); e != nil {
		return false, e
	} else if len(b) > 256<<10 {
		result = pick(result, "task_id", "kind", "state", "outcome")
		result["details_at_station"], result["bytes"] = true, len(b)
	}
	payload, err := json.Marshal(object{"command_id": c.id, "status": status, "result": result})
	if err != nil {
		return false, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "UPDATE commands SET receipt=? WHERE id=?", string(payload), c.id); err != nil {
		return false, err
	}
	if c.kind == "claim" && !c.replay && (status == "busy" || result["code"] == "not-issued") {
		_, err = tx.ExecContext(ctx, `DELETE FROM allocations WHERE id=? AND state='claiming' AND generation=0 AND resource=? AND binding=?`, c.aid, c.resource, c.binding)
	} else if status == "unknown" && one(c.kind, "terminal-write", "terminal-open", "task-start") {
		_, err = tx.ExecContext(ctx, "UPDATE allocations SET state='uncertain' WHERE id=? AND state='active'", c.aid)
	}
	if err != nil {
		return false, err
	}
	return true, tx.Commit()
}

func (c *command) execute(m object) (object, error) {
	if c.args == nil {
		return nil, issue(400, "无效的工位操作参数")
	}
	if value, ok := m["valid_until"]; ok {
		if c.deadline, ok = integer(value); !ok || c.deadline < 0 {
			return nil, issue(400, "无效的操作截止时间")
		}
	}
	if c.deadline != 0 && c.deadline <= time.Now().Unix() && !c.replay {
		return nil, issue(409, "操作已过期，工位尚未执行", "not-issued")
	}
	saved, err := lookup(c.ctx, c.db, c.aid)
	if err != nil {
		return nil, err
	}
	c.allocation = saved
	if saved.id != "" && (saved.resource != c.resource || saved.serial != c.serial || saved.binding != c.binding) {
		return nil, issue(409, "操作与原分配的设备身份不符")
	}
	if c.kind == "claim" {
		return c.claim()
	}
	if !one(c.state, "active", "uncertain") {
		if c.kind == "release" && c.state == "released" {
			return object{"released": true}, nil
		}
		return nil, issue(409, "未找到当前工位分配", "stale-lease")
	}
	owner, err := c.node.owner(c.ctx, c.actor, c.board())
	if err != nil {
		if c.replay && one(c.kind, "terminal-open", "renew") && c.deadline > time.Now().Unix() && uncertain(err) {
			return nil, nil
		}
		return nil, err
	}
	if c.kind == "release" {
		return c.release(c.owns(owner))
	}
	if !c.owns(owner) || owner["state"] != "active" && !(owner["state"] == "recovery" && one(c.kind, "task-get", "terminal-close")) {
		return nil, issue(409, "工位占用已到期或变更", "stale-lease")
	}
	if c.state == "uncertain" && !one(c.kind, "task-get", "terminal-read", "terminal-close") {
		return nil, issue(409, "上次操作尚未核实，请查看原任务或终端", "lease-recovery")
	}
	switch c.kind {
	case "renew":
		return c.renew(owner)
	case "task-serial-log":
		if !c.grants("serial") {
			return nil, issue(403, "此次分配没有授权串口日志")
		}
		page, err := c.taskLog()
		if err != nil {
			return nil, err
		}
		return c.finishRead(page, c.board())
	case "flash-capabilities":
		if !c.grants("flash") || len(c.args) != 0 {
			return nil, issue(403, "此次分配没有授权该刷机查询")
		}
		return c.flashCapabilities()
	case "flash-selection":
		if !c.grants("flash") {
			return nil, issue(403, "此次分配没有授权确认刷机")
		}
		return c.flashSelection()
	case "task-start":
		return c.startTask()
	case "task-get":
		return c.taskResult()
	default:
		return c.terminal()
	}
}
func (c *command) finishRead(data, target object) (object, error) {
	owner, err := c.node.owner(c.ctx, c.actor, target)
	if err != nil {
		return nil, err
	}
	if !c.owns(owner) || owner["state"] != "active" {
		return nil, issue(409, "读取期间工位占用已到期或变更", "stale-lease")
	}
	return data, nil
}
func (c *command) ttl() (int64, error) {
	ttl, ok := integer(c.args["ttl"])
	if !ok || ttl < 30 || ttl > 3600 {
		return 0, issue(400, "无效的租约时长")
	}
	return ttl, nil
}

var projectUnsafe = regexp.MustCompile(`[^a-zA-Z0-9._-]`)

func (c *command) claim() (object, error) {
	cfg, err := c.node.config(c.ctx)
	if err != nil {
		return nil, err
	}
	values, ok := c.args["capabilities"].([]any)
	invalid := issue(400, "无效的分配能力列表")
	if !ok || len(values) > 64 {
		return nil, invalid
	}
	allowed := make([]string, 0, len(values))
	for _, value := range values {
		name, _ := value.(string)
		if !shortCode.MatchString(name) {
			return nil, invalid
		}
		allowed = append(allowed, name)
	}
	slices.Sort(allowed)
	allowed = slices.Compact(allowed)
	prior := c.allocation.id != ""
	if !prior && (!cfg.Enrolled || cfg.Paused || !cfg.shares(c.serial) || c.deadline != 0 && c.deadline <= time.Now().Unix()) {
		return nil, issue(423, "工位暂停接单或申请已过期")
	}
	if prior && !one(c.state, "claiming", "active") {
		return nil, issue(409, "原占用已失效", "stale-lease")
	}
	ttl, err := c.ttl()
	if err != nil {
		return nil, err
	}
	code := "not-issued"
	project := projectUnsafe.ReplaceAllString(truncate(str(c.args, "project"), 32), "_")
	actor := "fleet/" + project + "/" + c.aid
	if prior {
		code = "lease-recovery"
		// Both station generations store sorted, unique capabilities. Only
		// observe the original claim, never replace its grants during recovery.
		var saved []string
		if actor != c.actor || json.Unmarshal([]byte(c.caps), &saved) != nil || saved == nil || !slices.Equal(saved, allowed) {
			return nil, issue(409, "操作与原分配的项目或授权不符", code)
		}
	} else if slices.Contains(allowed, "identify") {
		return nil, issue(409, "板卡身份需要在工位确认", code)
	}
	rows, err := c.node.devices(c.ctx)
	if err != nil {
		if prior {
			return nil, issue(409, "无法核对原工位设备", code)
		}
		return nil, err
	}
	row := rows[c.serial]
	if row == nil || row["connection_id"] != c.binding || prior && c.key != row["key"] {
		return nil, issue(409, "工位设备身份或连接已变更", code)
	}
	caps, online := features(row)
	if !online || resourceID(row) != c.resource {
		return nil, issue(409, "工位资源当前不可用", code)
	}
	if _, has := row["links"]; has {
		for _, capability := range allowed {
			if !caps[capability] && !(prior && capability == "identify") {
				return nil, issue(409, "工位设备能力已变更", code)
			}
		}
	}
	var proof, owner object
	observe := prior
	if !prior {
		permissions, _ := json.Marshal(allowed)
		a := allocation{id: c.aid, serial: c.serial, binding: c.binding, resource: c.resource, key: str(row, "key"), actor: actor, lease: newID(), token: token(32), state: "claiming", caps: string(permissions)}
		_, err = c.db.ExecContext(c.ctx, `INSERT INTO allocations(id,resource,key,serial,binding,actor,token,lease_id,state,capabilities)
  VALUES(?,?,?,?,?,?,?,?,?,?)`, a.id, a.resource, a.key, a.serial, a.binding, a.actor, a.token, a.lease, a.state, a.caps)
		if err != nil {
			return nil, err
		}
		c.allocation = a
		body := extend(c.target(), object{"scope": "board", "ttl": ttl, "fleet_claim": object{"id": a.lease, "token": a.token, "expires_before": c.deadline}})
		answer, err := c.post("input-claim", body)
		if err != nil {
			e := failure(err)
			if !uncertain(err) {
				if e.Status != 423 && !one(e.Code, "stale-lease", "lease-recovery") {
					return nil, issue(e.Status, e.Message, "not-issued")
				}
				return nil, err
			}
			observe = true
		} else {
			proof, owner = obj(answer["execution_lease"]), obj(answer["input_owner"])
		}
	}
	if observe {
		owner, err = c.node.owner(c.ctx, c.actor, c.target())
		if err != nil {
			return nil, issue(409, "无法核对原工位占用", "lease-recovery")
		}
		proof = object{"id": c.lease, "token": c.token, "generation": owner["generation"]}
	}
	generation, ok := integer(proof["generation"])
	if !ok || generation < 1 || c.generation != 0 && c.generation != generation || proof["id"] != c.lease || proof["token"] != c.token {
		return nil, issue(502, "工位占用回执不匹配")
	}
	c.generation = generation
	if !c.owns(owner) || owner["serial"] != c.serial || owner["state"] != "active" || owner["expires"] == nil {
		return nil, issue(502, "工位占用回执不匹配")
	}
	if _, err = c.db.ExecContext(c.ctx, "UPDATE allocations SET generation=?,state='active' WHERE id=?", generation, c.aid); err != nil {
		return nil, err
	}
	return object{"expires": owner["expires"]}, nil
}

func (c *command) expiry(owner object) (float64, error) {
	value, _ := owner["expires"].(json.Number)
	expires, err := value.Float64()
	now := float64(time.Now().UnixNano()) / 1e9
	if err != nil || expires <= now || expires > now+3601 || owner["serial"] != c.serial || owner["state"] != "active" || !c.owns(owner) {
		return 0, issue(502, "续租回执与原占用不符")
	}
	return expires, nil
}

func (c *command) renew(owner object) (object, error) {
	ttl, err := c.ttl()
	if err != nil {
		return nil, err
	}
	var before sql.NullFloat64
	if !c.replay {
		expires, err := c.expiry(owner)
		if err != nil {
			return nil, err
		}
		if _, err = c.db.ExecContext(c.ctx, "UPDATE commands SET lease_expires_before=? WHERE id=?", expires, c.id); err != nil {
			return nil, err
		}
		before = sql.NullFloat64{Valid: true, Float64: expires}
		response, err := c.post("input-renew", extend(c.board(), object{"ttl": ttl, "execution_lease": c.proof()}))
		if err == nil {
			var expiry float64
			expiry, err = c.expiry(obj(response["input_owner"]))
			if err == nil {
				return object{"expires": expiry}, nil
			}
		}
		if !uncertain(err) {
			return nil, err
		}
	} else {
		if err = c.db.QueryRowContext(c.ctx, "SELECT lease_expires_before FROM commands WHERE id=?", c.id).Scan(&before); err != nil {
			return nil, err
		}
		if before.Valid {
			expiry, err := c.expiry(owner)
			if err != nil {
				return nil, err
			}
			if expiry != before.Float64 {
				return object{"expires": expiry}, nil
			}
		}
	}
	if before.Valid && c.deadline > time.Now().Unix() {
		return nil, nil
	}
	return nil, issue(409, "原续租回执未确认，请核对工位", "lease-recovery")
}

func (c *command) release(ours bool) (object, error) {
	if ours {
		var open bool
		if err := c.db.QueryRowContext(c.ctx, "SELECT EXISTS(SELECT 1 FROM terminals WHERE allocation=?)", c.aid).Scan(&open); err != nil {
			return nil, err
		}
		if c.state != "active" || open {
			return nil, issue(423, "请先核对未决操作并关闭此分配的终端")
		}
		if err := c.checkJobs(); err != nil {
			return nil, err
		}
		answer, err := c.post("input-release", extend(c.board(), object{"scope": "board", "execution_lease": c.proof()}))
		if err != nil {
			return nil, err
		}
		if owner, ok := answer["input_owner"]; !ok || owner != nil {
			return nil, issue(502, "无法确认占用已释放")
		}
	}
	tx, err := c.db.BeginTx(c.ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	for _, query := range []string{"UPDATE allocations SET state='released',token='' WHERE id=?", "DELETE FROM terminals WHERE allocation=?", "DELETE FROM jobs WHERE allocation=?", "DELETE FROM flash_previews WHERE allocation=?"} {
		if _, err = tx.ExecContext(c.ctx, query, c.aid); err != nil {
			return nil, err
		}
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return object{"released": true}, nil
}
