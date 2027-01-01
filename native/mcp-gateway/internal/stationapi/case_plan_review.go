package stationapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"decklab/mcp-gateway/internal/stationcases"
	"decklab/mcp-gateway/internal/stationflash"
)

// Review contains public display information only. The version of a private
// desktop login is bound to the review without being stored in a task.
type PlanReview struct {
	Items                      []Object
	image                      *stationcases.PlanImage
	groups                     map[int]MixedStep
	wiring, login, initialBoot string
	autoSetup                  bool
}

func (p PlanReview) Fingerprint(plan CasePlan, a Attachment) string {
	parts := []any{plan.Review(a), p.Items, p.wiring, p.login}
	if p.initialBoot != "" {
		parts = append(parts, p.initialBoot)
	}
	data, _ := json.Marshal(parts)
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:])
}

func byID(rows []any, id string) Object {
	for _, v := range rows {
		m, _ := v.(Object)
		if fmt.Sprint(m["id"]) == id {
			return m
		}
	}
	return nil
}

func (s *Session) planReference(ctx context.Context, a Attachment, step CaseStep) (Object, error) {
	if step.Kind == "local" || step.Kind == "shell" || step.Kind == "pc" {
		library, err := s.Get(ctx, Attachment{}, "/api/board-test-cases", nil)
		if err != nil {
			return nil, errors.New("无法读取工位用例")
		}
		item := byID(list(library, "cases"), step.CaseID)
		revision, _ := number64(item, "revision")
		if item == nil || revision != step.Revision {
			return nil, errors.New("用例已删除或版本已变更")
		}
		if item["kind"] == "mixed" || (item["target"] == "pc") != (step.Kind == "pc") {
			return nil, errors.New("用例执行位置与预检不符")
		}
		if step.Kind == "shell" {
			commands := shellCommands(item)
			if len(commands) == 0 || len(commands) > 16 {
				return nil, errors.New("请先保存命令和预期结果")
			}
			for _, row := range commands {
				if n := len(str(row, "command")); n == 0 || n > 2048 {
					return nil, errors.New("通路可选的单条命令最多 2048 字节，请拆分或使用板卡任务")
				}
			}
		}
		return item, nil
	}
	item, err := s.readPlanTeam(ctx, a, step)
	if err != nil {
		return nil, err
	}
	if step.Kind == "titanx" {
		if step.Rounds > 100 && (item["personal"] != true || item["execution_mode"] != "script") {
			return nil, errors.New("只有个人工位的已发布脚本可运行超过 100 轮")
		}
		if step.Project != "" || item["projects"] != nil {
			project := step.Project
			if project == "" {
				project = str(item, "project")
			}
			options := list(item, "projects")
			available := false
			for _, raw := range options {
				option, _ := raw.(Object)
				if project != "" && option["code"] == project {
					available = true
					break
				}
			}
			if !available {
				return nil, errors.New("请从用例适用的 TitanX 项目中选择计划归属")
			}
			item["project"] = project
		}
	}
	if step.ScriptSHA != "" && (item["target"] != "pc" || item["script_sha256"] != step.ScriptSHA) ||
		step.BoardSHA != "" && (item["target"] != "board" || item["script_sha256"] != step.BoardSHA) ||
		item["personal"] == true && item["target"] == "board" && !revisionHash.MatchString(str(item, "script_sha256")) ||
		step.VisualSHA != "" && item["visual_sha256"] != step.VisualSHA ||
		item["target"] == "pc" && item["execution_mode"] == "script" && step.ScriptSHA == "" ||
		item["execution_mode"] == "ai_visual" && step.VisualSHA == "" {
		return nil, errors.New("请核对当前 TitanX 定义、执行位置和版本摘要")
	}
	return item, nil
}

func (s *Session) readPlanTeam(ctx context.Context, a Attachment, step CaseStep) (Object, error) {
	id := strings.TrimPrefix(step.CaseID, "TX-")
	q := Object{"view": "detail", "id": id}
	if step.CaseCode != "" {
		q["case_code"] = step.CaseCode
	}
	reply, e := s.Get(ctx, a, "/api/team-test-cases", q)
	item := obj(reply, "case")
	if e != nil || item == nil || fmt.Sprint(item["id"]) != id || step.CaseCode != "" && item["code"] != step.CaseCode {
		return nil, errors.New("无法核对 TitanX 用例，请检查 case_id、case_code 和用例访问权限")
	}
	project := step.Project
	if project == "" && step.Kind == "titanx" {
		project = str(item, "project")
	}
	if err := stationcases.CheckProjectBoard(item, str(obj(a.Row, "info"), "model")); err != nil {
		return nil, err
	}
	if item["projects_explicit"] == false && stationcases.RequiresDebian(item, project) {
		return nil, errors.New("Debian 用例需要已评审的显式项目归属")
	}
	if item["execution_mode"] == "ai_visual" && item["desktop_available"] == false {
		return nil, errors.New("此工位尚未安装桌面组件")
	}
	if step.DesktopTransport != "" && (reply["configured"] != true || reply["mapped"] != true || item["personal"] != true ||
		item["target"] != "desktop" || item["execution_mode"] != "ai_visual" || item["runnable"] != true ||
		item["desktop_access"] != "allowed" || item["desktop_usb_available"] != true) {
		return nil, errors.New("请核对团队图形用例、当前板卡的 USB 桌面支持和 AI 桌面授权")
	}
	if step.Kind == "titanx" && (item["runnable"] != true || reply["mapped"] == false ||
		item["target"] == "pc" && !stationcases.PCVersionAvailable(item)) {
		return nil, errors.New("请核对 TitanX 板卡接入、自动化和用例生效状态")
	}
	return item, nil
}

func shellCommands(item Object) []Object {
	var commands []Object
	for _, raw := range list(item, "commands") {
		cmd, _ := raw.(Object)
		commands = append(commands, cmd)
	}
	if len(commands) == 0 && str(item, "script") != "" {
		commands = []Object{{"command": item["script"]}}
	}
	return commands
}

func (p CasePlan) loginStage(i int) string {
	if i >= 0 && i < len(p.Steps) && p.Steps[i].Kind == "visual" && stationcases.LoginStage(p.Steps[i].Stage) {
		return p.Steps[i].Stage
	}
	return ""
}

func (s *Session) reviewFlash(ctx context.Context, a Attachment, c CaseStep, r *PlanReview) (Object, error) {
	hw, e := s.Get(ctx, a, "/api/hardware", nil)
	if e == nil {
		r.wiring, e = downloadRevision(hw)
	}
	if e != nil || hw["controlled_download_supported"] != true || !revisionHash.MatchString(r.wiring) {
		return nil, errors.New("当前板卡没有已核实的刷机控制接线")
	}
	lib, e := s.Get(ctx, Attachment{}, "/api/image-library", Object{"serial": a.Serial})
	row := Object{"name": "整包刷写", "target": "board", "target_storage": c.Storage, "verify": c.Verify, "skip_ec": c.SkipEC, "wiring_revision": r.wiring}
	for i, id := range []string{c.Artifact, c.Firmware} {
		if id == "" {
			continue
		}
		file := byID(list(lib, "artifacts"), id)
		if e != nil || file == nil || file["state"] != "ready" || !revisionHash.MatchString(str(file, "sha256")) ||
			str(file, "serial") != "" && file["serial"] != a.Serial || obj(file, "preparation_task")["state"] != "completed" {
			return nil, errors.New("请先在镜像库准备系统镜像和所选固件，并核对板卡范围")
		}
		if i == 1 {
			prep := obj(obj(obj(file, "preparation_task"), "result"), "preparation")
			if err := stationflash.CheckCompanion(str(obj(row, "image"), "sha256"), str(file, "sha256"), prep); err != nil {
				return nil, err
			}
		}
		row[[]string{"image", "firmware"}[i]] = fields(file, []string{"name", "id", "sha256", "size"})
	}
	return row, nil
}

// Preview reads definitions and current bindings. No task, shell probe,
// USB mode change or remote plan is created by a review.
func (s *Session) ReviewPlan(ctx context.Context, a Attachment, plan CasePlan) (PlanReview, error) {
	return s.ReviewPlanWithIndex(ctx, a, plan, nil)
}

func (s *Session) ReviewPlanWithIndex(ctx context.Context, a Attachment, plan CasePlan, idx *stationcases.ReleaseIndex) (PlanReview, error) {
	var r PlanReview
	if err := plan.validateUploads(); err != nil {
		return r, err
	}
	var visual, account Object
	var releaseDevice string
	selection := stationcases.StepPlan(plan)
	if err := selection.ValidateInitialUser(); err != nil {
		return r, err
	}
	if err := selection.ValidateBatches(); err != nil {
		return r, err
	}
	model := str(obj(a.Row, "info"), "model")
	if len(plan.Steps) > 0 && plan.Steps[0].ImageTaskID != "" {
		image, err := s.currentPlanImage(ctx, a)
		if err != nil {
			return r, err
		}
		if !image.Matches(plan.Steps) {
			return r, errPlanImageChanged
		}
		r.image = image
	}
	shared := sharedVisualReview{index: idx}
	batchDevice := ""
	calls := 0
	for i, step := range plan.Steps {
		var row, profile Object
		var handoff string
		var err error
		switch step.Kind {
		case "check":
			row = Object{"name": "核对操作系统", "target": "board"}
			if step.AfterFlash {
				if i == 0 || plan.Steps[i-1].Kind != "flash" || s.PlanImage == nil || !s.managesCases() || !a.releaseBoard(stationcases.BoardChip(model)) {
					return r, fmt.Errorf("第 %d 步，无法核对刷写后的系统，请检查工位支持和板卡型号", i+1)
				}
				row["name"] = "核对刚刷入的 Debian 系统"
			} else if step.ImageTaskID != "" {
				row["name"], row["image"] = "核对 Debian 系统", r.image
			}
		case "flash":
			row, err = s.reviewFlash(ctx, a, step, &r)
		case "visual":
			if visual == nil {
				visual, err = s.Visual(ctx, "list_visual_cases", nil)
			}
			if err != nil || visual["revision"] != step.Catalog {
				return r, fmt.Errorf("第 %d 步的桌面用例目录已变化，请重新选择", i+1)
			}
			if visual["desktop_available"] == false {
				return r, errors.New("此工位尚未安装桌面组件")
			}
			if step.Stage == "login-desktop" && (step.DesktopTransport != "" || plan.loginStage(i-1) != "" || plan.loginStage(i+1) != "") && visual["local_login_sequence_supported"] != true {
				return r, fmt.Errorf("第 %d 步需要支持本机专用桌面交接的执行器", i+1)
			}
			if step.DesktopTransport != "" && (!s.managesCases() || visual["desktop_usb_supported"] != true) {
				return r, fmt.Errorf("第 %d 步需要支持 USB 桌面的执行器和板卡维护权限", i+1)
			}
			if strings.HasPrefix(step.Stage, "team-") {
				row, err = s.planReference(ctx, a, step)
				// case_code is optional on hand-written steps. Use the reviewed definition.
				if err == nil && stationcases.IsPinyin(step.CaseID, str(row, "code"), step.VisualSHA) && visual["pinyin_input_supported"] != true {
					return r, fmt.Errorf("第 %d 步需要支持拼音逐键核验的执行器", i+1)
				}
				if err == nil {
					err = idx.CheckDesktopStep(step, row, model)
				}
				if id := stationcases.VisualProfile(str(row, "prerequisite")); err == nil && id != "" {
					profile = byID(list(visual, "cases"), id)
					if probe := stationcases.DesktopProbe(id); probe != "" {
						if visual["desktop_checks_supported"] != true || profile["desktop_probe"] != probe || profile["session"] != "desktop" || str(profile, "fixture") != "" && profile["fixture_available"] != true {
							err = errors.New("请先核对工位版本、桌面专项和测试素材")
						} else if probe == "firefox" && visual["video_site_available"] != true {
							err = errors.New("请先由工位维护者指定获准的 HTTPS 测试视频")
						}
					}
				}
			} else {
				row = byID(list(visual, "cases"), step.CaseID)
				profile = row
				stage := step.Stage
				if stage == "login-desktop" {
					stage = "desktop"
				}
				if row["team_only"] == true || stationcases.DesktopProbe(step.CaseID) != "" || row == nil || row["session"] != stage {
					err = errors.New("所选用例与桌面阶段不符")
				} else if row["camera_test_card"] == true {
					err = errors.New("请通过单独运行确认摄像头测试卡")
				}
			}
			if err == nil && profile["fixture_available"] == false {
				err = fmt.Errorf("工位缺少可用的媒体样例 %s，请先核对安装", str(profile, "fixture"))
			}
			if err == nil && step.LoginRequired() && r.login == "" {
				if step.InitialUserRunID != "" {
					if visual["initial_user_supported"] != true || visual["session_handoff_supported"] != true || !s.managesCases() {
						return r, errors.New("当前工位不支持绑定建号运行，请升级后重试")
					}
					account, err = s.visualAccount(ctx, a, Object{"initial_user_run_id": step.InitialUserRunID})
					if err != nil {
						return r, errors.New("请核对本次首次建号的板卡、连接与专用登录账号")
					}
					r.initialBoot = str(account, "initial_user_boot_id")
				} else {
					account, err = s.Visual(ctx, "get_visual_login_account", Object{"device": a.Key, "connection_id": a.Connection})
					// Mixing an updated catalogue and an older account response
					// must never silently select a saved login (or vice versa).
					if err == nil && (has(visual, "test_user") || account["source"] == "titanx") {
						if str(visual, "test_user") == "" || visual["test_user"] != account["username"] ||
							account["source"] != "titanx" || account["can_start_login"] != true ||
							account["password_saved"] != true || visual["initial_user_supported"] != true {
							return r, errors.New("测试用户与工位目录不一致，请刷新后重新预检")
						}
						r.autoSetup = true
					}
				}
				r.login = str(account, "revision")
				if err != nil || !revisionHash.MatchString(r.login) {
					err = errors.New("请先核对该板卡的桌面登录账号")
				}
			}
			if err == nil && plan.loginStage(i) != "" && (plan.loginStage(i-1) != "" || plan.loginStage(i+1) != "") {
				if !s.managesCases() || visual["session_handoff_supported"] != true || account["can_start_login"] != true {
					return r, fmt.Errorf("第 %d 步需要支持专用会话交接的执行器、板卡维护权限和登录授权", i+1)
				}
				if step.Stage == "team-login" && (profile["session"] != "login" || profile["custom"] == true || str(profile, "login_action") == "") {
					return r, fmt.Errorf("第 %d 步缺少内置登录操作", i+1)
				}
				action := "sign-in"
				if step.Stage == "team-login" {
					action = str(profile, "login_action")
				}
				handoff = stationcases.LoginHandoff(action, plan.loginStage(i+1))
			}
			if err == nil && step.DesktopTransport != "" && step.LoginRequired() && account["can_start_login"] != true {
				err = errors.New("请核对本板的专用登录账号和调用者的登录授权")
			}
		default:
			row, err = s.planReference(ctx, a, step)
		}
		if err != nil {
			return r, fmt.Errorf("第 %d 步，%w", i+1, err)
		}
		if len(step.Systems) > 0 {
			calls++
		}
		switch step.Kind {
		case "check":
		case "flash":
			calls += 3
		case "pc":
			program, err := stationcases.CompilePC(str(row, "script"))
			if err != nil {
				return r, fmt.Errorf("第 %d 步，%w", i+1, err)
			}
			row["script_sha256"], row["script_channels"], row["execution_mode"] = program.Digest, program.Channels, "script"
			calls += program.Calls()
		case "shell":
			calls += len(shellCommands(row))
		default:
			calls++
		}
		if calls > maxPlanAttempts {
			return r, fmt.Errorf("计划至少需下发 %d 次，已超过 %d 次上限，请拆分", calls, maxPlanAttempts)
		}
		summary := fields(row, []string{"name", "title", "personal", "target", "code", "project", "required_system", "required_desktop", "execution_mode", "script_sha256", "visual_sha256", "revision", "image", "firmware", "wiring_revision", "target_storage", "verify", "skip_ec", "channels", "script_channels"})
		summary["kind"] = step.Kind
		if step.AfterFlash {
			summary["after_flash"], summary["chip"] = true, stationcases.BoardChip(model)
		}
		if step.Kind == "shell" && step.ImageTaskID != "" {
			summary["name"] = "核对启动介质、内核、软件包和固件"
		}
		if step.Kind == "titanx" {
			if row["target"] == "pc" && row["effective"] != nil {
				summary["effective"] = row["effective"]
			}
			chip := stationcases.BoardChip(model)
			batch, pos := selection.BatchAt(i)
			scoped := idx
			if batch > 0 {
				device := str(row, "device_code")
				if row["personal"] != true || row["projects_explicit"] != true || row["execution_mode"] != "script" ||
					row["target"] != "board" || device == "" || batchDevice != "" && batchDevice != device {
					return r, fmt.Errorf("第 %d 步，批次需要同一台个人设备、板端脚本和已明确绑定的项目", i+1)
				}
				scoped, err = idx.ForBatch(selection, batch, model)
				if err != nil {
					return r, fmt.Errorf("第 %d 步，请核对当前板型、系统检查、批次顺序和工位安装的脚本索引", i+1)
				}
				batchDevice, summary["device_code"] = device, device
				summary["team_batch"], summary["batch_index"], summary["total_rounds"] = batch, pos, step.Rounds
			}
			check := ""
			if stationcases.DebianCheck(plan.Steps, i) >= 0 {
				check, err = scoped.ScriptCheck(step, chip, row)
				if err != nil {
					return r, fmt.Errorf("第 %d 步，%w", i+1, err)
				}
			}
			if check != "" {
				device := str(row, "device_code")
				if !a.releaseBoard(chip) || !scoped.MatchesBoard(check, str(obj(a.Row, "info"), "model")) || device == "" || releaseDevice != "" && device != releaseDevice {
					return r, fmt.Errorf("第 %d 步，无法核对发版计划的当前板型或 TitanX 槽位", i+1)
				}
				releaseDevice, summary["device_code"] = device, device
				summary["release_check"], summary["chip"], summary["required_system"] = check, chip, "debian"
				if scoped.DesktopBoard(check) {
					summary["required_desktop"] = "gnome"
				}
				if medium := stationcases.ReleaseMedium(check, chip); medium != "" {
					summary["required_medium"] = medium
				}
			} else if stationcases.OtherChip(str(row, "project"), chip) {
				return r, fmt.Errorf("第 %d 步，项目与当前芯片不符，未核对到适用的发版脚本", i+1)
			}
		}
		if step.CaseID != "" {
			summary["case_id"] = step.CaseID
		}
		switch step.Kind {
		case "local", "shell":
			summary["target"] = "board"
		case "visual":
			summary["target"], summary["stage"] = "desktop", step.Stage
			if step.Stage == "team-setup" && str(profile, "id") != "" {
				summary["setup_profile"] = profile["id"]
			}
			// A Debian project name alone does not identify the physical chip.
			// Keep the slot in the reviewed rows and compare the worker's own
			// observation without invoking the legacy K1/K3 sharing exception.
			if row["project"] == "Debian" {
				device := str(row, "device_code")
				if device == "" || releaseDevice != "" && releaseDevice != device {
					return r, fmt.Errorf("第 %d 步，请核对 Debian 图形用例的个人设备", i+1)
				}
				releaseDevice = device
				summary["chip"], summary["device_code"] = stationcases.BoardChip(model), device
			}
			if strings.HasPrefix(step.Stage, "team-") && stationcases.VisualNeedsBinding(stationcases.BoardChip(model), row) {
				id, e := shared.member(a, step, row)
				if e != nil {
					return r, fmt.Errorf("第 %d 步，%w", i+1, e)
				}
				if !validSharedProfile(id, shared.suite, visual, account) || releaseDevice != "" && releaseDevice != shared.device {
					return r, visualSelectionError(shared.suite)
				}
				releaseDevice = shared.device
				summary["release_check"], summary["chip"], summary["device_code"] = id, "K1", shared.device
			}
			if profile["required_system"] == "debian" {
				summary["required_system"], summary["required_desktop"] = "debian", "gnome"
			}
			if handoff != "" {
				summary["session_handoff"] = handoff
			}
			if profile["team_only"] == true {
				if account["source"] != "titanx" || visual["desktop_checks_supported"] != true {
					return r, errors.New("需要支持原组桌面专项的工位和专用登录账号")
				}
				summary["desktop_profile"] = profile["id"]
			}
			if probe := str(profile, "desktop_probe"); probe != "" {
				summary["desktop_probe"] = probe
			}
			if profile["fixture_available"] == true {
				summary["fixture"] = profile["fixture"]
			}
			if step.DesktopTransport != "" {
				summary["desktop_transport"] = step.DesktopTransport
			}
			if step.InitialUserRunID != "" {
				summary["initial_user_run_id"] = step.InitialUserRunID
			}
		}
		if step.Kind == "shell" || len(step.Systems) > 0 {
			summary["routes"] = step.Lanes()
		}
		if err := plan.temporaryStep(i).review(row, summary); err != nil {
			return r, fmt.Errorf("第 %d 步，%w", i+1, err)
		}
		r.Items = append(r.Items, summary)
	}
	return r, shared.validate(plan, r)
}
