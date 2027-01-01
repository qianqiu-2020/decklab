//go:build decklab_registry_slice

package stationvisual

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationcases"
	"decklab/mcp-gateway/internal/stationconfig"
)

var titles = map[string]string{
	"initial-user": "创建首个用户",
	"setup":        "首次设置图形自测", "login": "登录与锁屏自测", "desktop": "桌面图形自测",
	"post-setup": "登录与桌面图形自测", "login-desktop": "登录后运行",
	"team-setup": "首次设置团队用例", "team-login": "登录与锁屏团队用例",
	"team-desktop": "本地运行团队用例", "team-login-desktop": "登录后本地运行团队用例",
}

type registration struct {
	service                          *Service
	board, record, account, external Object
	origin                           *loginOrigin
}

func identity(board Object) Object {
	return Object{"serial": board["serial"], "key": board["key"], "connection_id": board["connection_id"]}
}

func (s *Service) begin(payload Object, principal string, board Object, fromAgent bool) (*registration, Object, error) {
	return s.beginWithTeam(payload, Caller{Principal: principal, FromAgent: fromAgent}, board, nil)
}

func (s *Service) beginWithTeam(payload Object, caller Caller, board Object, loadTeam LoadTeam) (*registration, Object, error) {
	for _, key := range []string{"plan_task_id", "plan_step", "previous_run_id", "session_handoff", "session_handoff_confirmed", "handoff_uid", "initial_user_run_id", "initial_uid", "initial_user", "initial_user_desktop_exit"} {
		if has(payload, key) {
			return nil, nil, problem(400, "仅计划执行器可指定会话交接")
		}
	}
	principal, fromAgent := caller.Principal, caller.FromAgent
	manager := !fromAgent && (principal == "web" || caller.CaseMaintainer)
	id, stage, selection := str(payload, "run_id"), str(payload, "stage"), payload["case_id"]
	initial := stage == "initial-user"
	if initial && (!manager || principal == "" || caller.Setup != nil || caller.Sequence != nil) {
		return nil, nil, problem(403, "创建首个用户需要本板维护权限，并单独发起")
	}
	if initial && (!stationcases.InitialUserRequest(payload, false) || payload["connection_id"] != board["connection_id"] ||
		has(payload, "key") && payload["key"] != board["key"] || has(payload, "serial") && payload["serial"] != board["serial"]) ||
		!initial && has(payload, "boot_id") || caller.Sequence != nil && caller.Sequence.InitialUserRunID != "" && payload["desktop_transport"] != "usb" {
		return nil, nil, problem(400, "请核对板卡、启动编号与专用账号，只使用 USB 首次设置")
	}
	if !runPattern.MatchString(id) {
		return nil, nil, problem(400, "无效的会话或消息编号")
	}
	if caller.Setup != nil && (stage != "team-setup" || caller.Sequence != nil) {
		return nil, nil, problem(409, "首次设置计划阶段不符")
	}
	if q := caller.Sequence; q != nil && q.Release != nil && (!q.ValidRelease() || q.Release.Stage() != stage || payload["desktop_transport"] != "usb") {
		return nil, nil, problem(409, "登录计划阶段或通路不符")
	}
	if principal == "" || str(board, "serial") == "" || str(board, "key") == "" || str(board, "connection_id") == "" {
		return nil, nil, problem(409, "板卡身份或当前连接已变化")
	}
	// Keep single-case login distinct from the release group. Older runners
	// must reject it rather than start a group or skip the requested sign-in.
	team := stage == "team-desktop" || stage == "team-login-desktop" || stage == "team-setup" || stage == "team-login"
	single := stage == "login-desktop" || stage == "team-login-desktop"
	combined := stage == "post-setup" || single
	_, selected := selection.(string)
	if titles[stage] == "" || selection != nil && (!selected || stage == "post-setup") {
		return nil, nil, problem(400, "请选择图形用例阶段")
	}
	if has(payload, "desktop_transport") && (payload["desktop_transport"] != "usb" || !stationcases.USBDesktopStage(stage)) {
		return nil, nil, problem(400, "仅团队首次设置、专用登录和登录后桌面可指定 USB 桌面")
	}
	accountRevision := str(payload, "login_account_revision")
	group := stage == "login" || stage == "post-setup"
	bindAccount := initial || single || stage == "team-login" || group && has(payload, "login_account_revision")
	if bindAccount {
		if !manager {
			return nil, nil, problem(403, "仅工位主用户或板卡维护者可以选择登录后运行单项桌面用例")
		}
		if !initial && !group && !casePattern.MatchString(str(payload, "case_id")) || !digestPattern.MatchString(accountRevision) {
			return nil, nil, problem(400, "请选择一项桌面用例并核对本板的专用登录账号")
		}
	} else if has(payload, "login_account_revision") {
		return nil, nil, problem(400, "所选阶段不需要账号版本")
	}
	camera, ok := payload["camera_test_card"].(bool)
	if has(payload, "camera_test_card") && !ok || camera && stage != "desktop" && stage != "team-desktop" && !combined {
		return nil, nil, problem(400, "相机用例需要在已登录桌面确认测试卡")
	}
	external := obj(payload, "execution_lease")
	if payload["execution_lease"] != nil {
		if principal == "web" || stage != "desktop" && stage != "team-desktop" || str(payload, "case_id") == "" {
			return nil, nil, problem(403, "复用占用需要板卡设备授权及指定的桌面用例")
		}
		if !validProof(external) {
			return nil, nil, problem(400, "无效的板卡占用凭证")
		}
	}
	target := identity(board)
	var definition, teamItem Object
	var business []Object
	if has(payload, "team_case") || !team && has(payload, "visual_sha256") ||
		has(payload, "case_code") && (!team || !stationcases.ValidCaseCode(str(payload, "case_code"))) {
		return nil, nil, problem(400, "请从团队用例详情选择本地执行")
	}
	// A run can name an application, never an executable path or a command.
	// Preserve the original field on requests from earlier workstation clients.
	appKey := "preferred_app"
	if has(payload, "preferred_browser") {
		if !team || has(payload, appKey) {
			return nil, nil, problem(400, "请只指定一个目标应用")
		}
		appKey = "preferred_browser"
	}
	app := str(payload, appKey)
	if has(payload, appKey) {
		if !manager {
			return nil, nil, problem(403, "仅工位主用户或板卡维护者可以指定目标应用")
		}
		if !single && stage != "desktop" && stage != "team-desktop" || !casePattern.MatchString(str(payload, "case_id")) ||
			app != strings.TrimSpace(app) || !appNamePattern.MatchString(app) {
			return nil, nil, problem(400, "请为单项桌面用例填写应用名称，最多 80 字，不要填写路径或命令")
		}
	}
	// Keep original receipts readable after the desktop component is removed.
	desktopErr := s.checkDesktop()
	if team {
		if !manager || loadTeam == nil {
			return nil, nil, problem(403, "仅工位主用户或板卡维护者可在本地运行团队图形用例")
		}
		// Fetch outside the mutex. Existing requests must remain readable even
		// when the remote definition has changed or the platform is offline.
		if _, statErr := os.Stat(filepath.Join(s.runs, id, "run.json")); desktopErr == nil && errors.Is(statErr, os.ErrNotExist) {
			var err error
			definition, business, err = teamSteps(payload, func(id int64) (Object, error) {
				detail, err := loadTeam(id)
				teamItem = obj(detail, "case")
				return detail, err
			})
			if err != nil {
				return nil, nil, err
			}
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	previous, err := s.readLocked(id, "web", "")
	if err == nil && principal != "web" && previous["principal"] != principal {
		return nil, nil, problem(404, "找不到图形测试运行")
	}
	if err == nil {
		if !samePlanLink(previous, caller) || previous["principal"] != principal || !maps.Equal(obj(previous, "board"), target) ||
			previous["stage"] != stage || initial && previous["boot_id"] != payload["boot_id"] || previous["case_id"] != selection || previous["revision"] != payload["revision"] ||
			has(payload, "case_code") && obj(previous, "team_case")["code"] != payload["case_code"] ||
			previous["visual_sha256"] != payload["visual_sha256"] || previous["preferred_browser"] != payload["preferred_browser"] ||
			previous["preferred_app"] != payload["preferred_app"] || previous["desktop_transport"] != payload["desktop_transport"] ||
			(previous["camera_test_card"] == true) != camera || !reflect.DeepEqual(publicProof(obj(previous, "external_lease")), publicProof(external)) ||
			bindAccount && previous["account_binding"] != digest([]byte(id+accountRevision)) {
			return nil, nil, problem(409, "运行编号已用于另一份图形测试")
		}
		return nil, publicRun(previous), nil
	}
	var issue *Error
	if !errors.As(err, &issue) || issue.Status != 404 {
		return nil, nil, err
	}
	if desktopErr != nil {
		return nil, nil, desktopErr
	}
	catalogue, e := s.catalogue()
	if e != nil {
		return nil, nil, e
	}
	cases := []Object{}
	stages := map[string]bool{}
	canSignIn, needsMedia := false, false
	for _, c := range rows(catalogue["cases"]) {
		// Supplemental probes run only via their reviewed team definition.
		if c["team_only"] == true || stationcases.DesktopProbe(str(c, "id")) != "" {
			continue
		}
		session := str(c, "session")
		if team && (!single || session != "login") {
			continue
		}
		if session != stage && (!combined || session != "login" && session != "desktop") {
			continue
		}
		if single && session == "login" {
			if c["login_action"] != "sign-in" {
				continue
			}
		} else if selection == nil && c["custom"] == true || selection != nil && c["id"] != selection {
			continue
		}
		cases = append(cases, c)
		stages[session] = true
		if session == "login" && c["login_action"] != loginActions[0] {
			canSignIn = true
		}
		if str(c, "fixture") != "" {
			needsMedia = true
		}
	}
	if team {
		if len(business) == 0 {
			return nil, nil, problem(409, "请核对原图形测试运行记录")
		}
		if err := checkVisualLink(caller, board, payload, teamItem, catalogue); err != nil {
			return nil, nil, err
		}
		if e := bindTeamEnvironment(stage, definition, business, rows(catalogue["cases"]), camera); e != nil {
			return nil, nil, e
		}
		for _, login := range cases {
			if find(business, str(login, "id")) != nil {
				return nil, nil, problem(409, "登录步骤与团队用例步骤编号重复")
			}
		}
		cases = append(cases, business...)
		for _, step := range business {
			stages[str(step, "session")] = true
			needsMedia = needsMedia || str(step, "fixture") != ""
		}
	}
	if !initial && !combined && !team && !stages[stage] || combined && (!stages["login"] || !stages["desktop"]) || catalogue["revision"] != payload["revision"] {
		return nil, nil, problem(409, "图形用例已变更，请重新读取目录")
	}
	if single && len(cases) != 1+max(1, len(business)) {
		return nil, nil, problem(409, "目录须包含唯一的正常登录步骤和所选桌面用例")
	}
	var account Object
	if stages["login"] || initial {
		rank := func(c Object) int {
			if c["session"] == "login" {
				return slices.Index(loginActions, str(c, "login_action"))
			}
			return len(loginActions)
		}
		slices.SortStableFunc(cases, func(a, b Object) int { return rank(a) - rank(b) })
		if combined && !canSignIn {
			return nil, nil, problem(409, "整组自测需要一个能够建立 GNOME 会话的登录用例")
		}
		var revision string
		serial := str(target, "serial")
		if !bindAccount && manager {
			accountRevision = testRevision(serial)
		}
		if initial && accountRevision != testRevision(serial) {
			return nil, nil, problem(409, "首次设置仅使用固定测试用户，请重新核对本板测试账号")
		}
		account, revision, err = s.loginAccount(serial, accountRevision)
		if err != nil {
			return nil, nil, err
		}
		if account == nil {
			return nil, nil, problem(409, "请先在图形用例页保存这块板的专用登录账号")
		}
		if bindAccount && accountRevision != revision {
			return nil, nil, problem(409, "专用测试账号已变化，请重新核对后再运行")
		}
		if single && cases[1]["camera_test_card"] == true && !camera {
			return nil, nil, problem(409, "请先确认相机已连接且只对准测试卡")
		}
		if (fromAgent || principal != "web") && account["allow_mcp"] != true {
			return nil, nil, problem(403, "板卡操作者尚未允许通过 MCP 启动此板的登录用例")
		}
		groupMedia := caller.Sequence != nil && caller.Sequence.Release != nil && stationcases.K1LoginRule(caller.Sequence.Release.Profile).Suite == "desktop"
		if account["source"] == "titanx" && str(catalogue, "media_test_user") != "" {
			catalogue["media_test_user"] = TestUser
		}
		if (groupMedia || combined && needsMedia) && account["username"] != catalogue["media_test_user"] {
			return nil, nil, problem(409, "专用登录账号须与工位媒体用例账号一致")
		}
	}
	var videoURL string
	if team && business[0]["team_only"] == true {
		if account["source"] != "titanx" || app != "" || camera || len(business) != 1 || stage != "team-login-desktop" {
			return nil, nil, problem(409, "请使用专用用户、原应用和已评审的单步桌面用例")
		}
		if name := str(business[0], "fixture"); name != "" && !s.desktopSample(name) {
			return nil, nil, problem(409, "桌面测试素材缺失或摘要不符，请核对安装")
		}
		if business[0]["desktop_probe"] == "firefox" {
			videoURL = s.videoURL()
			if videoURL == "" || catalogue["video_site_available"] != true || catalogue["video_url_sha256"] != digest([]byte(videoURL)) {
				return nil, nil, problem(409, "请先核对工位获准的 HTTPS 测试视频并重新预检")
			}
		}
	}
	var origin *loginOrigin
	if caller.Sequence != nil {
		if len(cases) == 0 || cases[0]["session"] != "login" {
			return nil, nil, problem(409, "缺少专用登录步骤，无法交接会话")
		}
		origin, err = s.loginOrigin(caller, target, stage, accountRevision, str(cases[0], "login_action"))
		if err != nil {
			return nil, nil, err
		}
	}
	if initial {
		prior, err := s.initialRunLocked(str(target, "serial"), str(payload, "boot_id"))
		if err != nil {
			return nil, nil, err
		}
		if prior != "" {
			return nil, nil, problem(409, "本次启动已有建号记录，请查询原运行")
		}
	}
	if caller.parent != "" && (!initial || s.active[caller.parent] != target["serial"]) {
		return nil, nil, problem(409, "原登录任务已结束")
	}
	// A login and its synchronous first-user run share one board slot.
	busy := map[string]bool{}
	for active, sn := range s.active {
		if active != caller.parent && sn == target["serial"] {
			return nil, nil, problem(409, "这块板已有图形用例正在运行")
		}
		busy[sn] = true
	}
	if caller.parent == "" && len(busy) >= 2 {
		return nil, nil, problem(429, "已有图形测试运行中，请稍后再试")
	}
	if e = os.MkdirAll(s.runs, 0700); e != nil {
		return nil, nil, e
	}
	dir := filepath.Join(s.runs, id)
	if e = os.Mkdir(dir, 0700); e != nil {
		if errors.Is(e, os.ErrExist) {
			return nil, nil, problem(409, "图形测试编号已登记，请先核对原运行")
		}
		return nil, nil, e
	}
	record := Object{"run_id": id, "principal": principal, "board": target, "stage": stage, "case_id": selection, "title": titles[stage], "revision": catalogue["revision"], "cases": cases, "results": []Object{}, "state": "running", "created": float64(time.Now().UnixNano()) / 1e9, "lease_released": nil, "camera_test_card": camera}
	if needsMedia {
		record["media_test_user"] = catalogue["media_test_user"]
	}
	if has(payload, "desktop_transport") {
		record["desktop_transport"] = payload["desktop_transport"]
	}
	if initial {
		// Preserve the real caller for retries. Only mark delegated runs after
		// checking the board scope and the fixed test profile.
		if principal != "web" {
			record["initial_maintainer"] = true
		}
		record["boot_id"] = payload["boot_id"]
		record["initial_user"] = Object{"state": "not_started", "boot_id": payload["boot_id"], "login_ready": false,
			"account_revision_confirmed": true, "account_confirmed": false, "administrator_confirmed": false, "wizard_closed": false, "session_state": "unknown", "submission_started": false}
	}
	if link := caller.Setup; link != nil {
		record["plan_task_id"], record["plan_step"] = link.Plan, link.Step
		record["chip"], record["project"], record["device_code"], record["release_check"] = "K1", "K3", link.Device, link.Profile
		if link.Boot != "" {
			record["previous_boot_id"] = link.Boot
		}
	}
	if link := caller.Sequence; link != nil {
		record["plan_task_id"], record["plan_step"] = link.Plan, link.Step
		if link.InitialUserRunID != "" {
			record["initial_user_run_id"] = link.InitialUserRunID
		}
		if b := link.Release; b != nil {
			record["chip"], record["project"], record["device_code"], record["release_check"] = "K1", "K3", b.Device, b.Profile
			if b.Boot != "" {
				record["previous_boot_id"] = b.Boot
			}
		}
		if link.Previous != "" {
			record["previous_run_id"] = link.Previous
		}
		if link.Handoff != "" {
			record["session_handoff"], record["session_handoff_confirmed"] = link.Handoff, false
		}
	}
	if !initial && !has(record, "session_handoff") && (has(record, "initial_user_run_id") || account["source"] == "titanx") {
		record["initial_user_desktop_exit"] = Object{"state": "unconfirmed", "empty_confirmed": false}
	}
	if bindAccount || account["source"] == "titanx" {
		record["account_binding"] = digest([]byte(id + accountRevision))
	}
	if single && !team {
		record["title"] = titles[stage] + " · " + str(cases[1], "title")
	}
	if team {
		record["team_case"], record["visual_sha256"] = definition, definition["visual_sha256"]
		if teamItem["project"] == "Debian" {
			record["project"], record["chip"] = "Debian", stationcases.BoardChip(str(board, "model"))
			record["device_code"] = teamItem["device_code"]
		}
		record["title"] = titles[stage] + " · " + str(definition, "name")
	}
	if app != "" {
		record[appKey] = app
	}
	if external != nil {
		record["external_lease"] = publicProof(external)
	}
	if videoURL != "" {
		record["video_url_sha256"] = digest([]byte(videoURL))
	}
	if e = saveJSON(filepath.Join(dir, "run.json"), record); e != nil {
		_ = os.Remove(dir)
		return nil, nil, e
	}
	s.active[id] = str(target, "serial")
	return &registration{service: s, board: board, record: record, account: account, external: external, origin: origin}, publicRun(maps.Clone(record)), nil
}
func (r *registration) checkpoint() error { return r.service.write(r.record) }
func (r *registration) finish() error {
	r.service.mu.Lock()
	defer r.service.mu.Unlock()
	id := str(r.record, "run_id")
	defer delete(r.service.active, id)
	if r.record["error"] != nil && r.record["current_case"] != nil {
		r.record["stopped_at"] = r.record["current_case"]
	}
	delete(r.record, "current_case")
	r.record["state"] = "completed"
	if r.record["error"] != nil || r.record["lease_released"] == false || r.record["lease_reusable"] == false {
		r.record["state"] = "failed"
	}
	if r.record["stage"] == "initial-user" {
		ready := initialUserComplete(r.record)
		obj(r.record, "initial_user")["login_ready"] = ready
		if !ready && r.record["state"] == "completed" {
			r.record["state"] = "failed"
			r.record["error"] = "未确认首次设置、桌面退出或预约归还，请核对原运行"
		}
	}
	return saveJSON(filepath.Join(r.service.runs, id, "run.json"), r.record)
}
func (r *registration) requirement(c Object) string {
	if str(c, "fixture") != "" && str(r.record, "media_test_user") != "" || c["camera_test_card"] == true && r.record["camera_test_card"] == true {
		return ""
	}
	return str(c, "requirement")
}

func AgentRequest(turnID string, args Object) Object {
	id := args["case_id"]
	if id == "" {
		id = nil
	}
	req := Object{"stage": args["stage"], "case_id": id, "revision": args["revision"]}
	req["run_id"] = digest(stationconfig.Canonical([]any{turnID, req}))[:32]
	return req
}

func validAdHoc(p Object) (Object, error) {
	invalid := problem(400, "设备助手请求无效")
	for _, k := range []string{"message", "assertion"} {
		v := str(p, k)
		if strings.TrimSpace(v) == "" || !fits(v, 2000) {
			return nil, invalid
		}
	}
	if p["desktop"] != "observe" && p["desktop"] != "interact" || !validProof(obj(p, "execution_lease")) {
		return nil, invalid
	}
	for _, k := range []string{"include_screenshot", "initial_setup", "share_serial", "allow_visual_cases", "allow_board_commands", "share_terminal", "stream_answer", "browser_execution"} {
		v, ok := p[k].(bool)
		if has(p, k) && (!ok || v && k != "include_screenshot" && k != "initial_setup") {
			return nil, invalid
		}
	}
	for _, k := range []string{"chat_id", "request_id"} {
		if p[k] != nil && !runPattern.MatchString(str(p, k)) {
			return nil, invalid
		}
	}
	if p["chat_id"] == nil && (p["request_id"] != nil || p["run_title"] != nil) {
		return nil, invalid
	}
	if p["run_title"] != nil {
		title := strings.TrimSpace(str(p, "run_title"))
		if title == "" || !fits(title, 80) {
			return nil, invalid
		}
	}
	return inputs(p["input_limits"], str(p, "desktop"))
}
