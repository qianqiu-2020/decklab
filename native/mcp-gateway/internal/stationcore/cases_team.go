//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationcases"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationusb"
	"decklab/mcp-gateway/internal/teamrounds"
)

var caseChannels = []string{"adb-command", "ssh-command", "serial-command"}

func (r request) teamDeviceScope() bool {
	view := r.q.Get("view")
	if r.stationCaseBrowse() {
		return false
	}
	return !r.managesCases() && !r.caseAuthor && r.caseDebug == nil || view == "personal-logs" || view == "plans" || view == "detail" && r.q.Has("key") ||
		view == "cases" && r.q.Has("key") && r.q.Has("connection_id")
}

func (r request) stationCaseBrowse() bool {
	view := r.q.Get("view")
	return r.managesCases() && !r.q.Has("key") && (view == "plans" && r.caseSerial == "" || view == "cases" || view == "authoring")
}

func (s *Station) teamCatalogue(r request) (object, error) {
	q := r.q
	view := q.Get("view")
	switch view {
	case "", "cases", "detail", "plans", "personal-logs":
	default:
		return nil, problem(400, "不支持的团队用例查询")
	}
	boardHistory := (view == "plans" || view == "personal-logs") && r.managesCases() && q.Get("key") != "" && q.Get("serial") != "" && q.Get("connection_id") != ""
	if !r.owner && !r.caseMember && view != "cases" && view != "detail" && !r.stationCaseBrowse() && !boardHistory {
		return nil, problem(403, "Agent 可查询团队用例列表和详情")
	}
	p, e := s.casePlatform(nil)
	if e != nil {
		return nil, e
	}
	if p == nil {
		return object{"configured": false}, nil
	}
	if view == "plans" {
		if !r.managesCases() {
			return nil, problem(403, "请使用工位或板卡维护权限查看计划")
		}
		if r.stationCaseBrowse() {
			if q.Has("serial") || q.Has("connection_id") {
				return nil, problem(400, "请选择完整板卡连接")
			}
			return p.Plans(r.ctx, s.config.workbench, "", q)
		}
		v, err := r.target(s)
		if !boardHistory || err != nil || !v.live() || v.serial() != q.Get("serial") || v.connection() != q.Get("connection_id") ||
			r.caseSerial != "" && r.caseSerial != v.serial() {
			return nil, problem(409, "当前板卡连接已变化")
		}
		out, err := p.Plans(r.ctx, s.config.workbench, v.serial(), q)
		if !s.current(v) {
			return nil, problem(409, "当前板卡连接已变化")
		}
		return out, err
	}
	if !r.teamDeviceScope() {
		out, err := p.Browse(r.ctx, q)
		s.checkTeamComponent(child(out, "case"))
		return out, err
	}
	v, e := r.target(s)
	if e != nil || !v.live() || q.Get("connection_id") != v.connection() {
		return nil, problem(409, "当前板卡连接已变化")
	}
	var model string
	if v.b != nil {
		model = text(v.b.info, "model")
	}
	if !r.managesCases() || view != "cases" {
		if v.serial() == "" {
			return nil, problem(409, "请选择已登记板卡")
		}
		m, e := p.Mapping(r.ctx, s.config.workbench, v.serial())
		if e != nil {
			return nil, e
		}
		if !r.managesCases() && m == nil {
			return nil, problem(403, "当前板卡尚未接入 TitanX 工位")
		}
		var out object
		if view == "personal-logs" {
			if q.Get("serial") != v.serial() || !r.managesCases() {
				return nil, problem(403, "请使用主访问身份或板卡维护授权查看当前板卡日志")
			}
			if q.Has("task_id") {
				// A link in a historical receipt must not send its plan
				// number to another site or look it up under another slot.
				id, serial := q.Get("task_id"), v.serial()
				if !taskID.MatchString(id) || m == nil {
					return nil, problem(409, "查看此计划需要原板卡和个人接入")
				}
				reply, err := s.registry.Receipt(r.ctx, stationtask.ReceiptQuery{Actor: r.actor, TaskID: &id, Serial: &serial})
				if err != nil {
					return nil, err
				}
				t := reply.Task
				if t == nil || t.Kind != "team-plan" || len(t.BoardTargets) != 1 || t.BoardTargets[0] != serial {
					return nil, problem(404, "该板卡没有此计划")
				}
				result := decodeCase(t.Result)
				if result["personal"] != true || result["platform_origin"] != p.Fingerprint() || result["platform_device"] != m.Code ||
					fmt.Sprint(result["platform_task_id"]) != q.Get("plan_id") {
					return nil, problem(409, "原计划与当前平台、槽位或计划编号不匹配")
				}
			}
			out, e = p.PersonalHistory(r.ctx, m, q)
			if e != nil {
				return nil, e
			}
			if code := text(out, "case_code"); code != "" {
				round, _ := strconv.Atoi(q.Get("round"))
				plan, _ := strconv.ParseInt(text(out, "plan_id"), 10, 64)
				where, err := s.registry.Evidence(r.ctx, stationtask.TeamEvidence{Action: "target", Origin: p.Fingerprint(),
					PlanID: plan, Serial: v.serial(), JobID: text(out, "job_id"), CaseRef: q.Get("task_case_id"), CaseCode: code, Round: round})
				if err != nil {
					return nil, err
				}
				if where.Target != "" {
					out["target"] = where.Target
				}
				for _, kind := range caseChannels {
					rows, err := s.registry.Evidence(r.ctx, stationtask.TeamEvidence{Action: "receipts", Serial: v.serial(), JobID: text(out, "job_id"), CaseCode: code, Round: round, Kind: kind})
					if err != nil {
						return nil, err
					}
					out[strings.TrimSuffix(kind, "-command")+"_receipts"] = rows.Receipts
				}
			}
		} else {
			out, e = p.BrowseForBoard(r.ctx, q, model)
			if e != nil {
				return nil, e
			}
		}
		item := child(out, "case")
		if item["projects"] != nil {
			item["project"] = p.DefaultProject(r.ctx, m, item)
			if err := stationcases.CheckProjectBoard(item, model); err != nil {
				item["runnable"], item["project_error"] = false, err.Error()
			}
		}
		if item != nil && m != nil {
			item["device_code"], item["device_state"] = m.Code, m.DeviceState
		}
		if item["target"] == "pc" {
			switch {
			case !r.managesCases() && !r.caseDebug.AllowsPC(text(item, "code"), text(item, "script_sha256")):
				item["pc_shell_access"] = "owner_required"
			case !m.SupportsPCShell():
				item["pc_shell_access"] = "unavailable"
			default:
				item["pc_shell_access"] = "allowed"
			}
			item["runnable"] = item["runnable"] == true && item["pc_shell_access"] == "allowed"
		}
		if item["execution_mode"] == "ai_visual" {
			config, _, err := s.desktopConfig(v.serial())
			if err != nil {
				return nil, err
			}
			item["desktop_access"] = desktopAccess(config)
			// Capability only. A plan can flash the OS before this step.
			item["desktop_usb_available"] = r.managesCases() && item["desktop_access"] == "allowed" && s.desktopUSBAvailable(v, config)
			item["runnable"] = item["runnable"] == true && item["desktop_access"] == "allowed" && m != nil &&
				(config != nil || s.desktopUSBAvailable(v, nil))
			s.checkTeamComponent(item)
		}
		if !s.current(v) {
			return nil, problem(409, "当前板卡连接已变化")
		}
		out["mapped"] = m != nil
		return out, nil
	}
	out, e := p.BrowseForBoard(r.ctx, q, model)
	if !s.current(v) {
		return nil, problem(409, "当前板卡连接已变化")
	}
	return out, e
}

type teamCase struct {
	batch                     int
	platform                  *stationcases.Platform
	mapping                   *stationcases.Mapping
	plan                      stationcases.Plan
	item                      object
	approvedSHA, approvedCode string
	// A board script pin restricts the existing board route. It never authorizes host execution.
	boardSHA      string
	pcWorker      pcBinding
	environment   stationcases.CaseEnvironment
	releaseDevice stationadb.Device
	uploadBoot    string
}

func (j *job) teamCase() (*string, error) {
	r, a := j.r, &j.admission
	if !r.managesCases() && !caseAgent.MatchString(r.actor) {
		return nil, problem(403, "运行团队用例需要主访问身份或已登记板卡的授权")
	}
	if _, ok := r.data["team_batch"]; ok {
		return j.batchCase()
	}
	if !r.only("source", "case", "case_code", "rounds", "visual_sha256", "script_sha256", "board_script_sha256", "project") || a.Proof != nil {
		return nil, problem(400, "未知团队用例参数或已持有板卡执行占用")
	}
	id, ei := intField(r.data, "case", 0, 1, 999999999999999999)
	rounds, er := intField(r.data, "rounds", 1, 1, teamrounds.ScriptLimit)
	if ei != nil || id == 0 || er != nil {
		return nil, problem(400, "请选择团队用例并填写 1 到 1000 轮")
	}
	c := &teamCase{plan: stationcases.Plan{CaseID: id, Rounds: int(rounds)}}
	doc := object{"source": "titanx", "serial": a.Serial, "generation": a.ConnectionID, "case": id, "rounds": rounds}
	if _, present := r.data["case_code"]; present {
		c.plan.CaseCode = text(r.data, "case_code")
		if !stationcases.ValidCaseCode(c.plan.CaseCode) {
			return nil, problem(400, "请核对新计划的 TitanX 用例代码")
		}
		doc["case_code"] = c.plan.CaseCode
	}
	if _, present := r.data["project"]; present {
		c.plan.Project = text(r.data, "project")
		if !stationcases.ValidProjectCode(c.plan.Project) {
			return nil, problem(400, "请为新的团队计划填写有效的项目标识")
		}
		doc["project"] = c.plan.Project
	}
	if _, present := r.data["visual_sha256"]; present {
		c.plan.VisualSHA256 = text(r.data, "visual_sha256")
		if !stationtask.ValidDigest(c.plan.VisualSHA256) {
			return nil, problem(400, "请重新查看图形用例并提交其中的 visual_sha256")
		}
		doc["visual_sha256"] = c.plan.VisualSHA256
	}
	if _, supplied := r.data["script_sha256"]; supplied {
		if !r.managesCases() {
			if r.caseDebug == nil || r.caseDebug.Serial != a.Serial || !r.caseDebug.AllowsPC(r.caseDebug.CaseCode, text(r.data, "script_sha256")) {
				return nil, problem(403, "上位机脚本需要主用户或板卡维护者确认用例编号和脚本内容")
			}
			c.approvedCode = r.caseDebug.CaseCode
		}
		c.approvedSHA = text(r.data, "script_sha256")
		if c.plan.VisualSHA256 != "" || !stationtask.ValidDigest(c.approvedSHA) {
			return nil, problem(400, "请查看并确认新的上位机脚本计划及 script_sha256")
		}
		doc["script_sha256"] = c.approvedSHA
	}
	if _, supplied := r.data["board_script_sha256"]; supplied {
		c.boardSHA = text(r.data, "board_script_sha256")
		if c.approvedSHA != "" || c.plan.VisualSHA256 != "" || !stationtask.ValidDigest(c.boardSHA) {
			return nil, problem(400, "板端脚本摘要只能用于新的板端脚本计划")
		}
		doc["board_script_sha256"] = c.boardSHA
	}
	return c.match(j, doc)
}

func (c *teamCase) match(j *job, doc object) (*string, error) {
	r, a := j.r, &j.admission
	var e error
	a.InputDigest, e = j.s.registry.Digest(r.ctx, doc)
	if e != nil {
		return nil, e
	}
	reply, e := j.s.registry.Team(r.ctx, stationtask.TeamRun{Action: "match", Actor: a.Actor, RequestID: a.RequestID, InputDigest: a.InputDigest})
	j.teamMonitor = true
	j.prepare, j.accept, j.run = c.prepare, c.accept, c.run
	return reply.TaskID, e
}

func (c *teamCase) check(ctx context.Context, j *job, result object) error {
	if c.plan.VisualSHA256 != "" {
		if err := j.s.checkTeamDesktop(j.target.serial()); err != nil {
			return err
		}
	}
	if !j.s.config.ADB.Ready() {
		return problem(503, "控制机缺少 adb")
	}
	if e := j.s.checkADBBoard(ctx, j.target); e != nil {
		return e
	}
	d, e := j.s.findADB(ctx, j.target, false, nil)
	if e != nil || d.Serial != j.target.serial() || stationusb.ValidPath(d.Port) && !d.Generation.Known() || !j.s.config.ADB.Verify(d) {
		return problem(409, "无法确认团队任务当前的板卡 USB 接线")
	}
	if d.Model != "" && !c.plan.MatchesProjectBoard(d.Model) {
		return problem(409, "当前板型与已核对的 Debian 项目板型不符")
	}
	if c.environment.Release {
		if d.Model != "" && (!stationcases.ReleaseBoard(d.Model, c.environment.Chip) ||
			c.environment.BatchModel != "" && !stationcases.SameBatchModel(c.environment.BatchModel, d.Model)) ||
			!stationadb.ValidBoot(d.BootID) || c.uploadBoot != "" && d.BootID != c.uploadBoot ||
			c.releaseDevice.Serial != "" && !c.releaseDevice.SameBoot(d) {
			return problem(409, "发版步骤的实板、启动或 USB 连接已变化，已停止下发")
		}
		c.releaseDevice = stationadb.Device{Serial: d.Serial, BootID: d.BootID, Port: d.Port, Generation: d.Generation}
	} else if stationcases.OtherChip(c.plan.Project, stationcases.BoardChip(d.Model)) {
		return problem(409, "当前 ADB 板型与用例项目不符")
	}
	requirePC := c.approvedSHA != ""
	e = c.platform.Match(ctx, c.mapping, d.Serial, d.Port, requirePC)
	if e != nil {
		return e
	}
	// The platform may still report a former slot after a local pause or
	// disconnect. Recheck the current profile before recording each intent.
	current, err := c.platform.LocalPersonalMapping(j.s.config.workbench, d.Serial)
	if err != nil || current == nil || current.Code != c.mapping.Code {
		return problem(409, "当前工位配置或板卡槽位已变化")
	}
	if e := j.s.checkADBBoard(ctx, j.target); e != nil {
		return e
	}
	if result != nil && c.environment.Required() {
		evidence, err := checkCaseEnvironment(ctx, j.s, d, c.environment)
		if err != nil {
			return err
		}
		if previous := child(result, "environment"); previous != nil && !maps.Equal(previous, evidence) {
			return problem(409, "团队用例下发前板卡启动或系统环境已变化")
		}
		result["environment"] = evidence
	}
	if !j.s.config.ADB.Verify(d) {
		return problem(409, "当前板卡连接已变化")
	}
	return nil
}

// Availability of the local worker is independent of the board's access
// policy. The owner can also view details before selecting a board.
func (s *Station) checkTeamComponent(item object) {
	if item["execution_mode"] == "ai_visual" && s.missingMacDesktop() {
		item["desktop_available"], item["desktop_usb_available"], item["runnable"] = false, false, false
	}
}

// The remote desktop always runs as the Edge agent, even when the station
// owner submits the plan. Recheck the live setting before creating and issuing.
func (s *Station) checkTeamDesktop(serial string) error {
	config, _, err := s.desktopConfig(serial)
	if err != nil {
		return err
	}
	if desktopAccess(config) != "allowed" {
		return problem(403, "本板已关闭 AI 桌面访问，请在「桌面 → 连接设置」中开启")
	}
	if s.missingMacDesktop() {
		return problem(409, "此工位尚未安装桌面组件")
	}
	if config == nil {
		v, err := s.selectView("", serial, "")
		if err != nil {
			return err
		}
		if !s.desktopUSBAvailable(v, nil) {
			return problem(409, "请确认板卡在线并连接 USB ADB，或由主用户配置网络桌面")
		}
	}
	if s.desktops.get(serial) != nil {
		return problem(409, "该板桌面正在使用，请关闭原桌面会话后再启动图形用例")
	}
	return nil
}

func (c *teamCase) verifyDefinition() error {
	if c.item["projects_explicit"] == false && stationcases.RequiresDebian(c.item, c.plan.Project) {
		return problem(409, "Debian 用例需要已评审的显式项目归属")
	}
	if c.boardSHA != "" && (c.item["target"] != "board" || c.item["execution_mode"] != "script" || c.item["script_sha256"] != c.boardSHA) {
		return problem(409, "板端脚本或执行位置已变化，请重新核对用例")
	}
	if c.plan.Rounds > teamrounds.StandardLimit && (c.item["execution_mode"] != "script" || c.plan.ScriptSHA256 == "" || c.plan.VisualSHA256 != "") {
		return problem(400, "只有个人工位的团队脚本可以超过 100 轮")
	}
	if c.item["target"] == "pc" {
		if !c.mapping.SupportsPCShell() {
			return problem(409, "暂时无法确认上位机脚本支持。请检查本机 Edge 和板卡是否在线、空闲，等工位上报后再刷新")
		}
		if c.item["runnable"] != true || !stationcases.PCVersionAvailable(c.item) || c.item["execution_mode"] != "script" ||
			c.approvedCode != "" && c.approvedCode != c.item["code"] || c.approvedSHA == "" || c.approvedSHA != c.item["script_sha256"] || c.plan.VisualSHA256 != "" {
			return problem(409, "请由主用户或板卡维护者核对已生效的上位机脚本，并确认最新的 script_sha256")
		}
		return nil
	}
	if c.approvedSHA != "" {
		return problem(409, "所选用例已不是个人设备上位机脚本，请重新查看")
	}
	if c.item["execution_mode"] == "ai_visual" {
		if c.item["runnable"] != true {
			return problem(409, "图形用例需要通过评审并填写前提、操作步骤和每步预期结果")
		}
		if c.plan.VisualSHA256 == "" || c.item["visual_sha256"] != c.plan.VisualSHA256 {
			return problem(409, "请重新查看图形用例，核对步骤并使用最新的 visual_sha256")
		}
		return nil
	}
	if c.plan.VisualSHA256 != "" {
		return problem(409, "所选用例已不是个人设备图形用例，请重新查看")
	}
	if c.item["runnable"] != true {
		return problem(409, "请检查个人工位的用例类型、评审状态和板端脚本")
	}
	return nil
}

func (c *teamCase) prepare(j *job) error {
	ctx, serial := j.r.ctx, j.target.serial()
	p, e := j.s.casePlatform(&c.pcWorker)
	if e != nil {
		return e
	}
	if d := j.r.caseDebug; d != nil && (d.Serial != serial || p == nil) {
		return problem(403, "调试授权仅适用于指定板卡的个人接入")
	}
	c.platform = p
	if p != nil {
		c.mapping, e = p.Mapping(ctx, j.s.config.workbench, serial)
		if e != nil {
			return e
		}
	}
	if c.mapping == nil {
		return problem(409, "本板尚未关联 TitanX 设备编号和节点槽位")
	}
	if c.batch > 0 {
		if e := c.prepareBatch(ctx, j); e != nil {
			return e
		}
	} else {
		if e := c.definition(ctx); e != nil {
			return e
		}
		if e := c.bindPlan(j); e != nil {
			return e
		}
	}
	return c.check(ctx, j, nil)
}

func (c *teamCase) definition(ctx context.Context) error {
	p := c.platform
	var e error
	c.plan.Code = c.mapping.Code
	c.item, e = p.DetailWithCode(ctx, c.plan.CaseID, c.plan.CaseCode)
	if e != nil {
		return e
	}
	c.plan.CaseCode = text(c.item, "code")
	c.plan.ScriptSHA256 = text(c.item, "script_sha256")
	if e = c.verifyDefinition(); e != nil {
		return e
	}
	if c.plan.Project == "" {
		c.plan.Project = p.DefaultProject(ctx, c.mapping, c.item)
	}
	if e = c.plan.CheckProject(c.item); e != nil {
		return e
	}
	c.environment, e = p.CaseEnvironment(c.plan.CaseCode, text(c.item, "prerequisite"), c.plan.Project, c.plan.VisualSHA256 != "")
	if e != nil {
		return e
	}
	return nil
}
func (c *teamCase) accept(j *job, capacity stationtask.WorkerCapacity) (stationtask.Accepted, error) {
	a := j.admission
	q := stationtask.TeamRun{Action: "accept", Actor: a.Actor, TaskID: randomID(), ClientID: a.ClientID, Serial: a.Serial, ConnectionID: a.ConnectionID, RequestID: a.RequestID, InputDigest: a.InputDigest, CaseID: c.plan.CaseID, Rounds: c.plan.Rounds, PlatformDevice: c.plan.Code, PlatformOrigin: c.platform.Fingerprint(), Delegated: new(true), Active: capacity.Active, Limit: capacity.Limit}
	if c.plan.Batch != nil {
		q.Batch = c.plan.Batch.Cases
	}
	reply, e := j.s.registry.Team(j.r.ctx, q)
	if e != nil {
		return stationtask.Accepted{}, e
	}
	if reply.TaskID == nil {
		return stationtask.Accepted{}, stationtask.ErrRegistryLost
	}
	return stationtask.Accepted{TaskID: *reply.TaskID, Replayed: reply.Replayed}, nil
}

func (j *job) team(q stationtask.TeamRun) error {
	q.Actor, q.TaskID = j.r.actor, j.id
	_, e := j.s.registry.Team(context.WithoutCancel(j.ctx), q)
	return e
}

// Progress is descriptive only. The durable issue and terminal receipts own
// the plan. Losing a status update must never interrupt tracking or retry Start.
type teamProgress struct {
	terminal int
	total    int
	stages   []object
	write    func(stationtask.TeamRun) error
}

func (p *teamProgress) report(phase string, passed int) {
	p.stages = append(p.stages, object{"phase": phase, "at_ms": time.Now().UnixMilli()})
	raw, _ := json.Marshal(object{"done": passed, "total": p.total, "phase": phase, "stages": p.stages})
	_ = p.write(stationtask.TeamRun{Action: "progress", Progress: raw})
}

func (p *teamProgress) failed() {
	if len(p.stages) == 0 {
		return
	}
	switch p.stages[len(p.stages)-1]["phase"] {
	case "creating-team-plan", "verifying-team-plan":
		p.report("team-plan-not-started", 0)
	case "starting-team-plan", "waiting-team-plan":
		p.report("team-plan-unconfirmed", 0)
	case "reading-team-results":
		p.report("team-results-unconfirmed", 0)
	}
}

func (c *teamCase) run(j *job) error {
	reply, e := j.s.registry.Team(context.WithoutCancel(j.ctx), stationtask.TeamRun{Action: "claim", Actor: j.r.actor, TaskID: j.id})
	if e != nil {
		j.s.registry.Fence()
		return e
	}
	if reply.TaskID == nil {
		return nil
	}
	progress := teamProgress{total: c.plan.Rounds, write: j.team}
	finish := stationtask.TeamRun{Action: "finish"}
	e = c.execute(j, &progress, &finish)
	if e != nil {
		progress.failed()
		finish.Error = "无法核对团队用例平台回执"
		var f *stationtask.QueueFailure
		if errors.As(caseError(e), &f) {
			finish.Error = f.Detail
		}
		finish.Cancelled = errors.Is(e, context.Canceled)
		if finish.Cancelled && progress.terminal == -2 {
			finish.Error = "TitanX 已确认取消计划"
		}
	}
	if err := j.team(finish); err != nil {
		j.s.registry.Fence()
		return err
	}
	return e
}

func (c *teamCase) execute(j *job, progress *teamProgress, finish *stationtask.TeamRun) error {
	p, plan := c.platform, &c.plan
	plan.Name = "DeckLab-" + j.id
	result := object{"source": "titanx", "case_id": plan.CaseID, "case_code": c.item["code"], "case_name": c.item["name"], "platform_device": plan.Code, "platform_plan": plan.Name}
	result["platform_origin"] = p.Fingerprint()
	if plan.Project != "" {
		result["project"] = plan.Project
	}
	if plan.Batch != nil {
		delete(result, "case_id")
		delete(result, "case_code")
		delete(result, "case_name")
		result["cases"] = plan.Batch.Cases
	} else if plan.VisualSHA256 != "" {
		result["execution_mode"] = "ai_visual"
		result["visual_sha256"] = plan.VisualSHA256
	} else {
		// Pin the execution site with the reviewed bytes. The main branch
		// may have moved by the time a user opens this receipt.
		result["target"] = c.item["target"]
		result["script_sha256"] = plan.ScriptSHA256
	}
	result["personal"] = true
	check := func() error {
		if err := j.ctx.Err(); err != nil {
			return err
		}
		if c.batch > 0 {
			if _, err := c.batchIntent(j.ctx, j); err != nil {
				return err
			}
		}
		if err := c.check(j.ctx, j, result); err != nil {
			return err
		}
		return j.ctx.Err()
	}
	if err := check(); err != nil {
		return err
	}
	raw, _ := json.Marshal(result)
	if len(raw) > 32768 {
		return problem(413, "团队用例定义过大")
	}
	if e := j.team(stationtask.TeamRun{Action: "creating", Result: raw}); e != nil {
		return e
	}
	progress.report("creating-team-plan", 0)
	var e error
	plan.ID, e = p.Create(j.ctx, plan)
	if e != nil {
		return e
	}
	result["platform_task_id"] = plan.ID
	if e = j.team(stationtask.TeamRun{Action: "created", PlatformID: plan.ID}); e != nil {
		return e
	}
	progress.report("verifying-team-plan", 0)
	remote, _, e := p.Verify(j.ctx, *plan, false)
	if e != nil {
		return e
	}
	if c.approvedSHA != "" {
		script, err := p.PCScript(j.ctx, plan.CaseCode, c.approvedSHA)
		if err != nil {
			return err
		}
		permit := &pcApproval{platform: p, binding: c.pcWorker, serial: j.target.serial(), device: plan.Code, code: plan.CaseCode,
			plan: plan.ID, ref: strconv.FormatInt(remote, 10), rounds: plan.Rounds, digest: c.approvedSHA, script: script}
		if err := j.s.pcCases.add(permit); err != nil {
			return err
		}
		defer j.s.pcCases.remove(permit)
	}
	if e = check(); e != nil {
		return e
	}
	issue := stationtask.TeamRun{Action: "issue", PlatformID: plan.ID}
	if plan.Batch != nil {
		result["cases"] = plan.Batch.Cases
		issue.Result, _ = json.Marshal(result)
	}
	if e = j.team(issue); e != nil {
		return e
	}
	stopErr := progress.startAndWait(j.s.ctx, j.ctx, p, plan.ID)
	if stopErr != nil && (progress.terminal == 0 || plan.ScriptSHA256 == "" && plan.Batch == nil) {
		return stopErr
	}
	progress.report("reading-team-results", 0)
	summary, e := p.TerminalResults(j.s.ctx, *plan, remote, progress.terminal)
	if e != nil {
		if stopErr != nil {
			return stopErr
		}
		return e
	}
	if plan.Rounds > teamrounds.StandardLimit {
		finish.Archive, e = teamrounds.Pack(summary.Rounds)
		if e != nil {
			return problem(502, "平台轮次记录无效")
		}
	} else {
		if plan.Batch != nil {
			result["cases"] = plan.Batch.Cases
		} else {
			result["recent_rounds"] = summary.Rounds
		}
		result["completed_rounds"] = summary.Passed
		raw, _ := json.Marshal(result)
		if len(raw) > 64<<10 {
			return problem(502, "平台轮次记录过大")
		}
		finish.Result = raw
	}
	if stopErr != nil {
		progress.report("team-plan-stopped", summary.Passed)
		return stopErr
	}
	if !summary.Success {
		progress.report("team-test-incomplete", summary.Passed)
		return problem(409, "团队测试未通过，请核对平台作业状态和逐轮结果")
	}
	progress.report("team-test-completed", summary.Passed)
	return nil
}

type teamPlanMonitor interface {
	Start(context.Context, int64) error
	State(context.Context, int64) (int, error)
}

// Once issued, a request cancellation must not prevent reading the original
// plan state. The station lifetime still bounds all follow-up requests.
func (p *teamProgress) startAndWait(station, request context.Context, platform teamPlanMonitor, tid int64) error {
	p.report("starting-team-plan", 0)
	if err := platform.Start(station, tid); err != nil {
		return err
	}
	p.report("waiting-team-plan", 0)
	// Give TitanX five minutes after the requested plan timeout to report
	// its final state. A missed receipt still requires reconciliation.
	ctx, stop := context.WithTimeout(station, (stationcases.PlanTimeoutMinutes+5)*time.Minute)
	defer stop()
	cancel := request.Done()
	for ctx.Err() == nil {
		// TitanX owns cancellation after issue. A local cancellation can
		// wake the poller once but cannot resolve or repeat the operation.
		if request.Err() != nil {
			cancel = nil
		}
		status, e := platform.State(ctx, tid)
		if errors.Is(e, stationcases.ErrPlanState) {
			return e
		}
		if e == nil && stationcases.Terminal(status) {
			if e = p.write(stationtask.TeamRun{Action: "terminal", PlatformID: tid, PlatformStatus: &status}); e != nil {
				return e
			}
			p.terminal = status
			if status == 2 {
				return nil
			}
			p.report("team-plan-stopped", 0)
			// Personal plans are cancelled on the platform. The local
			// request can remain active while the platform reports -2.
			if status == -2 {
				return context.Canceled
			}
			return problem(409, "TitanX 计划已中断")
		}
		select {
		case <-ctx.Done():
		case <-cancel:
		case <-time.After(3 * time.Second):
		}
	}
	return problem(504, "未能确认团队任务结束，请查看原平台计划")
}

func (s *Station) recoverTeam(r request, task *stationtask.TaskReceipt) (object, error) {
	delegated := r.principal != nil && (r.actor == "web" || r.actor != task.Actor)
	if !r.owner && !delegated {
		return nil, problem(403, "恢复团队任务需要主访问身份或维护授权")
	}
	var details stationtask.TeamDetails
	if json.Unmarshal(task.Flash, &details) != nil || details.NativeTeam.PlatformID <= 0 {
		return nil, problem(409, "原 TitanX 计划编号未确认，暂不能释放该任务")
	}
	saved := details.NativeTeam
	if !saved.Delegated {
		return nil, problem(409, "旧版工位的计划需要在原版本按原接入核实并恢复，不能用个人接入代为释放")
	}
	p, e := s.config.workbench.Configured()
	if e != nil || p == nil || p.Fingerprint() != saved.PlatformOrigin {
		return nil, problem(409, "恢复需要连接原 TitanX 平台")
	}
	result := decodeCase(task.Result)
	plan := stationcases.Plan{CaseCode: text(result, "case_code"), Project: text(result, "project"), Name: "DeckLab-" + task.ID, ID: saved.PlatformID, CaseID: saved.CaseID, Rounds: saved.Rounds, Code: saved.PlatformDevice}
	if saved.Batch != nil {
		plan.Batch = &stationcases.BatchPlan{Cases: saved.Batch}
		if plan.Project != saved.Batch[0].Project || result["platform_plan"] != plan.Name || result["platform_device"] != plan.Code {
			return nil, problem(409, "原批次与设备或项目不符")
		}
	}
	_, status, e := p.Verify(r.ctx, plan, true)
	if e != nil {
		return nil, caseError(e)
	}
	s.jobs.mu.Lock()
	active := s.jobs.active[task.ID] != nil
	s.jobs.mu.Unlock()
	if active {
		return nil, problem(409, "原团队任务正在本工位运行")
	}
	_, e = s.registry.Team(r.ctx, stationtask.TeamRun{Action: "recover", TaskID: task.ID, Actor: "web", AttemptID: text(r.data, "attempt_id"), Reason: strings.TrimSpace(text(r.data, "reason")), PlatformID: plan.ID, PlatformOrigin: p.Fingerprint(), PlatformStatus: &status, WorkerActive: &active})
	if e != nil {
		return nil, e
	}
	out := object{"ok": true}
	if delegated {
		s.noteRecovery(r, task.BoardTargets, "flash", task.ID, out)
	}
	reply, e := s.registry.Receipt(r.ctx, stationtask.ReceiptQuery{Actor: "web", TaskID: &task.ID})
	if e != nil || reply.Task == nil {
		return nil, problem(503, "恢复已记录，请重新读取原团队任务")
	}
	out["task"] = reply.Task
	return out, nil
}
