//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"math"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"decklab/mcp-gateway/internal/stationcases"
	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/strictjson"
)

const (
	rebootCase = "reboot-aging"
	rtcCase    = "rtc-wake"
)

var caseAgent = regexp.MustCompile("^shared-agent/[0-9a-f]{16}$")
var boardUART = regexp.MustCompile("^/dev/ttyS[0-9]{1,3}$")

func builtins(definitions bool) []object {
	rows := []object{
		{"id": rebootCase, "name": "软件重启老化（NOR → UFS → Debian）", "kind": "builtin",
			"description": "每轮软件重启一次，检查新启动编号和 NOR → UFS → Debian 启动路径。",
			"step_pairs": []object{
				{"command": "核对板卡序列号，记录启动编号、固件版本、EFI 启动项、ESP 和系统根盘。", "expected": "连接的是所选板卡，启动环境符合配置，根盘位于 UFS。"},
				{"command": "执行 systemctl --no-block reboot，观察串口。", "expected": "提交重启命令后，串口出现 NOR 启动标记。"},
				{"command": "重新连接板卡，核对 Linux 启动编号、服务状态和启动路径。", "expected": "启动编号已改变，multi-user.target 已启动。固件、EFI 启动项、ESP 和根盘与起始记录一致。"},
			},
			"mechanisms": []string{"控制机按已登记的 USB 路径找到当前 ADB 连接，启动前核对板卡序列号和 Linux 启动编号。", "控制机最多观察 180 秒。通过条件包括新启动编号、从串口捕获的 NOR 启动标记，以及重连后读取的启动项与根盘。退出码 0 只说明重启命令已提交。"}},
		{"id": rtcCase, "name": "深度挂起与 RTC 唤醒", "kind": "builtin",
			"description": "每轮设置 35 秒 RTC 闹钟，进入深度挂起后通过串口核对唤醒。",
			"step_pairs": []object{
				{"command": "检查深度挂起、pm_test、串口挂起策略和已有闹钟。记录 RTC 唤醒计数和内核日志位置。", "expected": "支持 deep 挂起，测试条件满足，已取得唤醒前的计数。"},
				{"command": "在 rtc0 设置 35 秒闹钟，向串口写入布防标记，执行 systemctl suspend。", "expected": "串口收到布防标记，板卡进入深度挂起。"},
				{"command": "唤醒后核对启动编号、内核日志、RTC 计数、挂起服务和闹钟。", "expected": "同一次启动内恰好进入和退出 deep 各一次，RTC 唤醒计数增加，systemd-suspend 成功，闹钟已清除。"},
			},
			"mechanisms": []string{"K1 读取专用 RTC 中断，K3 核对 RTC 设备自身的唤醒事件。板端用内核日志、计数变化、挂起服务状态和闹钟共同判定。", "控制机通过串口等待同一次启动的布防标记和结果，观察上限为 235 秒。证据不足的轮次记为无结果。"}},
	}
	// Older clients display steps as plain strings. Derive those from the
	// same reviewed pairs so both representations describe the same checks.
	for _, row := range rows {
		steps := []string{}
		for _, pair := range row["step_pairs"].([]object) {
			steps = append(steps, text(pair, "command")+text(pair, "expected"))
		}
		row["steps"] = steps
		if !definitions {
			delete(row, "step_pairs")
		}
	}
	if definitions {
		rows[0]["script"] = "systemctl --no-block reboot"
		rows[1]["script"] = "rtcwake -m no -s 35 -d rtc0\nsystemctl suspend"
	}
	return rows
}
func caseItem(item stationtask.BoardCase, definitions bool) object {
	row := object{"id": item.ID, "kind": "shell", "name": item.Name, "timeout": item.Timeout, "revision": item.Revision}
	if strings.HasPrefix(item.ID, "mixed-") {
		delete(row, "timeout")
		row["kind"], row["target"] = "mixed", "mixed"
		if definitions {
			row["steps"] = item.Commands
		}
		return row
	}
	row["target"] = "board"
	if strings.HasPrefix(item.ID, "pc-") {
		row["target"] = "pc"
	}
	if definitions {
		if item.Prerequisite != "" {
			row["prerequisite"] = item.Prerequisite
		}
		if len(item.StepPairs) > 0 {
			row["step_pairs"] = item.StepPairs
		}
		row["commands"], row["script"] = item.Commands, item.Script
	}
	return row
}
func caseMutation(data object) (stationtask.LibraryRequest, error) {
	var q stationtask.LibraryRequest
	bad := problem(400, "无法识别用例字段")
	deleting := data["action"] == "delete"
	for k := range data {
		if k == "steps" && data["target"] == "mixed" && !deleting || k == "id" || k == "revision" || k == "actor" || deleting && k == "action" || !deleting && slices.Contains([]string{"name", "script", "commands", "timeout", "target", "prerequisite", "step_pairs"}, k) {
			continue
		}
		return q, bad
	}
	if deleting || data["id"] != nil || data["revision"] != nil {
		id := text(data, "id")
		revision, e := intField(data, "revision", 0, 1, math.MaxInt64)
		if e != nil || revision == 0 || id == "" {
			return q, bad
		}
		q.ID, q.Revision = &id, &revision
	}
	if deleting {
		q.Action = "delete"
		return q, nil
	}
	name := text(data, "name")
	if strings.ContainsFunc(name, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return q, bad
	}
	name = strings.TrimSpace(name)
	if data["target"] == "mixed" {
		for _, key := range []string{"timeout", "commands", "script", "prerequisite", "step_pairs"} {
			if _, ok := data[key]; ok {
				return q, bad
			}
		}
		plan, err := stationcases.ParseMixedCase(name, data["steps"])
		if err != nil {
			return q, problem(400, err.Error())
		}
		q.Action, q.Name, q.Target = "save", &name, "mixed"
		q.Steps, err = json.Marshal(plan.Steps)
		return q, err
	}
	timeout, e := intField(data, "timeout", 0, 1, 180)
	if e != nil || timeout == 0 {
		return q, bad
	}
	seconds := int(timeout)
	_, hasScript := data["script"]
	_, hasCommands := data["commands"]
	if hasScript == hasCommands {
		return q, bad
	}
	normalize := strings.NewReplacer("\r\n", "\n", "\r", "\n")
	script := text(data, "script")
	if len(script) > 8192 {
		return q, problem(400, "本机调试的脚本最多 8192 字节")
	}
	script = normalize.Replace(script)
	if value, exists := data["target"]; exists {
		if value != "pc" && value != "board" {
			return q, bad
		}
		q.Target = text(data, "target")
	}
	if q.Target == "pc" && !hasScript || hasScript && (stationcases.ShellTarget(script) == "pc") != (q.Target == "pc") {
		return q, problem(400, "执行位置与脚本不一致。上位机脚本须在前 20 行声明 # @case.target pc")
	}
	if v, exists := data["prerequisite"]; exists {
		pre, ok := v.(string)
		if !ok {
			return q, bad
		}
		q.Prerequisite = normalize.Replace(pre)
	}
	if raw, exists := data["step_pairs"]; exists {
		items, ok := raw.([]any)
		if !ok || len(items) > 16 {
			return q, bad
		}
		for _, x := range items {
			step, _ := x.(object)
			if len(step) != 2 || text(step, "command") == "" || text(step, "expected") == "" {
				return q, bad
			}
			q.StepPairs = append(q.StepPairs, map[string]string{"command": normalize.Replace(text(step, "command")), "expected": normalize.Replace(text(step, "expected"))})
		}
	}
	commands := []map[string]*string{}
	if hasCommands {
		steps, ok := data["commands"].([]any)
		if !ok || len(steps) < 1 || len(steps) > 16 {
			return q, bad
		}
		for _, raw := range steps {
			row, _ := raw.(object)
			cmd := text(row, "command")
			_, expected := row["expected"]
			if cmd == "" || len(cmd) > 8192 || stationcases.ShellTarget(cmd) == "pc" || len(row) != 1 && !(expected && len(row) == 2) {
				return q, bad
			}
			want, ok := row["expected"].(string)
			if expected && !ok {
				return q, bad
			}
			cmd = normalize.Replace(cmd)
			commands = append(commands, map[string]*string{"command": &cmd, "expected": &want})
		}
	}
	q.Action, q.Name, q.Timeout, q.Commands, q.Script = "save", &name, &seconds, &commands, &script
	return q, nil
}

func caseError(err error) error {
	var e *stationcases.Error
	if errors.As(err, &e) {
		return problem(e.Status, e.Message)
	}
	return err
}
func (r request) managesCases() bool {
	return r.owner || r.caseMember || r.caseSerial != "" || r.maintainerScope == "all"
}

func (s *Station) cases(r request) (int, object, error) {
	portList := r.path == "board-test-cases" && r.data == nil && r.q.Get("view") == "" && r.portMaintainer()
	if r.connection != "" && !portList || !r.managesCases() && (!caseAgent.MatchString(r.actor) || r.path == "board-test-cases" && !r.boardMaintainer() && !portList) {
		return 403, nil, problem(403, "用例库需要主访问身份或已登记板卡的授权")
	}
	if r.path == "team-test-cases" && (r.data != nil && r.q.Has("project") || !stationcases.ValidCatalogueFilter(r.q)) {
		return 400, nil, problem(400, "请在用例列表中指定一个有效的 TitanX 项目标识")
	}
	if r.path == "team-test-cases" && (r.data != nil || r.q.Get("view") == "authoring") {
		if !r.managesCases() && !r.caseAuthor && r.caseDebug == nil {
			return 403, nil, problem(403, "创建和发布团队用例需要工位主用户或板卡维护权限")
		}
		if r.data != nil && s.degrading() {
			return 503, nil, stationtask.ErrRegistryLost
		}
		var pin *pcBinding
		if r.data["target"] == "pc" {
			pin = new(pcBinding)
		}
		p, err := s.casePlatform(pin)
		if err != nil {
			return 0, nil, caseError(err)
		}
		if p == nil {
			return 409, nil, problem(409, "请在 TitanX 工位接入中启用个人设备并配置 MCP 个人密钥")
		}
		var reply object
		if r.caseDebug != nil {
			after, finish := s.pcCases.submitting(p, r.data, pin)
			defer finish()
			reply, err = s.teamAuthoring.ByDebugger(r.ctx, p, s.config.workbench, r.actor, *r.caseDebug, r.q, r.data, after)
		} else if r.caseAuthor {
			reply, err = s.teamAuthoring.ByAgent(r.ctx, p, s.config.workbench, r.actor, r.q, r.data)
		} else if !r.owner {
			actor := r.actor
			if r.caseMember {
				actor = "collaborator/" + text(r.member, "id")
			}
			after, finish := s.pcCases.submitting(p, r.data, pin)
			defer finish()
			reply, err = s.teamAuthoring.ByMaintainer(r.ctx, p, s.config.workbench, actor, r.caseSerial, r.q, r.data, after)
		} else if r.data != nil {
			after, finish := s.pcCases.submitting(p, r.data, pin)
			defer finish()
			reply, err = s.teamAuthoring.Submit(r.ctx, p, s.config.workbench, r.data, after)
		} else {
			reply, err = s.teamAuthoring.Read(r.ctx, p, s.config.workbench, r.q)
		}
		if err == nil && reply != nil && r.data == nil && r.q.Get("action") == "devices" && r.managesCases() {
			index, e := stationcases.InstalledReleaseIndex(s.config.Base, s.config.BundleRoot)
			reply["debian_release_template"] = e == nil && index != nil
			reply["debian_release_image"] = reply["debian_release_template"]
			reply["debian_release_after_flash"] = reply["debian_release_template"]
			reply["desktop_checks_supported"] = e == nil && index.SupportsDesktopChecks()
			reply["plan_temporary_upload"] = true
			reply["plan_team_batch"] = true
			reply["debian_release_batch"] = e == nil && index.HasBatch()
			reply["debian_release_layers"] = e == nil && index.Selection() != nil
			reply["debian_release_full"] = e == nil && index.Selection() != nil && len(index.Selection().Full) > 0
			for _, suite := range []string{"setup", "login", "desktop", "pinyin"} {
				reply["debian_release_k1_"+suite] = e == nil && index.SupportsK1Visual(suite)
			}
		}
		return 200, reply, caseError(err)
	}
	manageLocal := r.managesCases()
	if r.data != nil {
		if !manageLocal || r.path != "board-test-cases" {
			return 403, nil, problem(403, "修改本地用例需要主访问身份或板卡维护授权")
		}
		if s.degrading() {
			return 503, nil, stationtask.ErrRegistryLost
		}
		q, e := caseMutation(r.data)
		if e != nil {
			return 400, nil, e
		}
		reply, e := s.registry.CaseLibrary(r.ctx, q)
		if e != nil {
			return 0, nil, e
		}
		if reply.Deleted != nil {
			return 200, object{"deleted": reply.Deleted}, nil
		}
		return 200, object{"case": caseItem(*reply.Case, true)}, nil
	}
	if r.q.Get("view") == "round" {
		data, e := s.caseRound(r)
		return 200, data, caseError(e)
	}
	if r.path == "team-test-cases" {
		data, e := s.teamCatalogue(r)
		return 200, data, caseError(e)
	}
	result := object{}
	port := false
	if r.q.Get("key") != "" || !manageLocal {
		v, e := r.target(s)
		if e != nil || !v.live() || r.q.Get("connection_id") != v.connection() {
			return 409, nil, problem(409, "请选择授权板卡的当前连接")
		}
		port = v.byPort()
		if port {
			if !r.owner && !r.caseMember && !portList {
				return 403, nil, problem(403, "当前授权不包含接口用例")
			}
			result["channel"] = "serial"
		} else if v.serial() == "" || r.connection != "" {
			return 409, nil, problem(409, "请选择已识别板卡或接口模式的当前连接")
		} else {
			maps.Copy(result, s.caseAvailability(r.ctx, v))
		}
		if !s.current(v) {
			return 409, nil, problem(409, "当前板卡连接已变化")
		}
	}
	reply, e := s.registry.CaseLibrary(r.ctx, stationtask.LibraryRequest{Action: "list"})
	if e != nil {
		return 0, nil, e
	}
	rows := builtins(manageLocal)
	if port {
		rows = rows[:0]
	}
	for _, item := range *reply.Cases {
		if !port && (manageLocal || !strings.HasPrefix(item.ID, "mixed-")) || port && strings.HasPrefix(item.ID, "shell-") {
			rows = append(rows, caseItem(item, manageLocal))
		}
	}
	result["cases"] = rows
	// Choose the initial library without making a remote request. An invalid
	// or unavailable team configuration must not hide the local run history.
	if manageLocal {
		if p, err := s.config.workbench.Configured(); err == nil && p != nil {
			result["prefer_team"] = true
		}
	}
	return 200, result, nil
}

type caseLink struct {
	port, uart, revision string
	cases                []string
}

func (s *Station) caseWiring(serial string) object {
	if doc := s.wiring.Load(); doc != nil {
		return stationconfig.ObjectAt(*doc, "board_tests", serial)
	}
	return nil
}
func (s *Station) caseLink(ctx context.Context, v view) (caseLink, error) {
	var link caseLink
	if !v.live() || v.serial() == "" {
		return link, problem(409, "请先连接并识别当前板卡的串口")
	}
	if !s.config.ADB.Ready() {
		return link, problem(409, "控制机缺少 adb")
	}
	registered := s.caseWiring(v.serial())
	link.revision = stationconfig.Digest(registered)
	d, e := s.findADB(ctx, v, false, nil)
	if e != nil {
		return link, problem(409, e.Error())
	}
	if d.Serial != v.serial() || d.Port == "" || link.revision != stationconfig.Digest(s.caseWiring(v.serial())) {
		return link, problem(409, "板卡用例接线已变化")
	}
	if d.UID != "0" {
		return link, problem(409, "当前板卡的 USB 调试连接缺少 root 权限")
	}
	link.port = d.Port
	if registered != nil {
		link.uart = text(registered, "uart")
		ids, _ := registered["cases"].([]any)
		for _, id := range ids {
			if id == rebootCase || id == rtcCase {
				link.cases = append(link.cases, id.(string))
			}
		}
	} else {
		for _, name := range strings.Fields(d.Consoles) {
			if boardUART.MatchString("/dev/" + name) {
				if link.uart != "" {
					return link, problem(409, "无法唯一确认板端串口控制台，请在硬件配置中登记接线")
				}
				link.uart = "/dev/" + name
			}
		}
		if d.Model == "SpacemiT K3 CoM260 IFX" {
			link.cases = append(link.cases, rebootCase)
		}
	}
	if !boardUART.MatchString(link.uart) {
		return link, problem(409, "无法唯一确认板端串口控制台，请在硬件配置中登记接线")
	}
	if !slices.Contains(link.cases, rtcCase) {
		link.cases = append(link.cases, rtcCase)
	}
	return link, nil
}
func (s *Station) caseAvailability(ctx context.Context, v view) object {
	link, e := s.caseLink(ctx, v)
	if e != nil {
		return object{"test_cases": []string{}, "test_cases_reason": e.Error()}
	}
	return object{"test_cases": link.cases, "test_case_connection": object{"usb_port": link.port, "uart": link.uart}}
}

func (s *Station) submitCase(r request) (object, error) {
	m := r.data
	id, serial, conn := text(m, "request_id"), text(m, "serial"), text(m, "connection_id")
	if r.share != "" || r.connection != "" || r.member != nil && !r.caseMember {
		return nil, problem(403, "板卡用例需要授权")
	}
	if !requestPattern.MatchString(id) || serial == "" || conn == "" {
		return nil, problem(400, "请选择原板卡连接并指定请求编号")
	}
	j := &job{s: s, r: r, kind: "board-test"}
	a := &j.admission
	a.Actor, a.ClientID, a.Kind, a.Serial, a.ConnectionID, a.RequestID = r.actor, r.client, j.kind, serial, conn, id
	var e error
	a.Proof, e = r.proof()
	if e != nil {
		return nil, e
	}
	var prior *string
	if m["source"] == "titanx" {
		prior, e = j.teamCase()
	} else {
		prior, e = j.localCase()
	}
	if e != nil {
		return nil, caseError(e)
	}
	if prior != nil {
		return s.readJob(r, *prior)
	}
	v, e := r.target(s)
	if e != nil || !v.live() {
		return nil, problem(409, "当前板卡连接已变化")
	}
	j.target = v
	checkInput := func() error {
		if err := r.checkDesktopInput(v.a); err != nil {
			return err
		}
		if v.a.transfer.Load() != nil {
			return problem(423, "file transfer in progress")
		}
		if own := v.a.input.owner(); own != nil && !r.owns(own) {
			return problem(423, "serial input already owned")
		}
		return nil
	}
	if e = checkInput(); e != nil {
		return nil, e
	}
	if e = j.prepare(j); e != nil {
		return nil, caseError(e)
	}
	// Wait after any catalog lookup, without holding a writer across
	// network I/O. The case still needs normal durable admission.
	leave, err := s.admitAfterMaintenance(r, &j.target)
	if err != nil {
		return nil, err
	}
	defer leave()
	if !v.a.remoteInput.TryLock() {
		return nil, problem(423, "terminal input busy")
	}
	defer v.a.remoteInput.Unlock()
	if e = checkInput(); e != nil {
		return nil, e
	}
	key, e := j.launch()
	if e != nil {
		if other := stationtask.BlockingTask(e); other != "" {
			if _, check := s.readJob(r, other); check == nil {
				return object{"blocking_task_id": other}, e
			}
		}
		return nil, e
	}
	return s.readJob(r, key)
}
func (j *job) localCase() (*string, error) {
	r, a := j.r, &j.admission
	m := r.data
	maintainer := r.boardMaintainer() && caseAgent.MatchString(r.actor)
	if !r.owner && !r.caseMember && !maintainer && !(strings.HasPrefix(r.actor, "fleet/") && a.Proof != nil) {
		return nil, problem(403, "板卡用例需要主访问身份、板卡维护授权或中心分配授权")
	}
	if !r.only("case", "case_revision", "rounds", "seconds") {
		return nil, problem(400, "用例仅接受已保存的用例和轮数或时长")
	}
	id := text(m, "case")
	attempt := stationtask.CaseAttempt{ID: id, Maintainer: maintainer, Builtin: id == rtcCase || id == rebootCase}
	rounds, er := intField(m, "rounds", 0, 1, 10000)
	seconds, es := intField(m, "seconds", 0, 1, 7*86400)
	revision, ev := intField(m, "case_revision", 0, 1, math.MaxInt64)
	attempt.Rounds, attempt.Seconds, attempt.Revision = int(rounds), int(seconds), revision
	if er != nil || es != nil || ev != nil || !attempt.Valid() {
		return nil, problem(400, "请重新选择用例版本并填写轮数或时长")
	}
	doc := object{"serial": a.Serial, "case": id, "rounds": m["rounds"], "seconds": m["seconds"]}
	if !attempt.Builtin {
		doc["case_revision"] = revision
	}
	var e error
	a.InputDigest, e = j.s.registry.Digest(r.ctx, doc)
	if e != nil {
		return nil, e
	}
	a.CaseRun = &attempt
	c := &localCase{attempt: attempt}
	j.prepare, j.run = c.prepare, c.run
	return j.s.registry.Match(r.ctx, stationtask.Prior{RequestID: a.RequestID, InputDigest: a.InputDigest, Actor: r.actor, Kind: j.kind})
}
func decodeCase(raw json.RawMessage) object {
	v, _ := strictjson.Decode(raw)
	m, _ := v.(object)
	return m
}

// The record index can contain many long runs. Read individual receipts
// only on selection. A changed platform must not retarget an old plan link.
func (s *Station) caseSummaries(tasks []json.RawMessage, links bool) object {
	var site *stationcases.Platform
	if links {
		site, _ = s.casePlatform(nil)
	}
	rows := make([]object, 0, len(tasks))
	for _, raw := range tasks {
		row := decodeCase(raw)
		result := child(row, "result")
		if site != nil && result["source"] == "titanx" {
			if link := site.ReceiptPlanURL(result); link != "" {
				row["plan_url"] = link
			}
		}
		summary := object{}
		for _, key := range []string{"case", "case_name", "case_code", "case_revision", "source", "personal", "target", "execution_mode", "completed_rounds", "total_rounds", "in_flight", "platform_task_id", "platform_device"} {
			if value, ok := result[key]; ok {
				summary[key] = value
			}
		}
		if row["kind"] == "case-plan" {
			summary["case_name"] = child(result, "case_plan")["name"]
		}
		if c := child(child(result, "serial_receipt"), "local_case"); c != nil {
			summary["serial_receipt"] = object{"local_case": object{"id": c["id"], "name": c["name"], "revision": c["revision"]}}
		}
		row["result"] = summary
		rows = append(rows, row)
	}
	return object{"tasks": rows}
}
