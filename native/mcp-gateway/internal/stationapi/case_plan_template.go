package stationapi

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"decklab/mcp-gateway/internal/stationcases"
)

// A template is a read-only projection of the reviewed release catalogue,
// never an admission or a substitute for preview of the final, edited plan.
type releaseOptions struct {
	chip, suite, transport, layer string
	rounds                        int
	checks                        []string
	verify                        *CaseStep
	autoImage                     bool
}

var releaseSuites = map[string]string{
	"daily": "每日完整测试", "version": "发版完整测试",
	"board": "分层板端检查", "daily-batch": "每日八项", "system": "系统专项",
	"check": "系统与版本核对", "smoke": "基础冒烟", "reboot": "软件重启", "suspend": "挂起唤醒",
	"aging": "重启与挂起老化", "release": "冒烟与老化", "setup": "首次设置", "login": "专用账号登录",
	"desktop": "登录后桌面", "local-desktop": "本机桌面补充检查",
	"desktop-basics": "桌面基础", "applications": "桌面应用", "appearance": "桌面外观", "sound": "声音与本地播放",
	"video-site": "网页视频", "upgrade-desktop": "升级后桌面复查",
}

func parseReleaseOptions(m Object) (releaseOptions, error) {
	o := releaseOptions{chip: str(m, "chip"), suite: str(m, "suite"), layer: str(m, "layer"), transport: str(m, "desktop_transport")}
	invalid := errors.New("请核对 Debian 发版模板、芯片、测试阶段和选项")
	if m["id"] != "debian-release" || o.chip != "K1" && o.chip != "K3" || releaseSuites[o.suite] == "" {
		return o, invalid
	}
	for k := range m {
		switch k {
		case "id", "chip", "suite", "verify_case":
		case "auto_image":
			enabled, ok := m[k].(bool)
			if !ok || has(m, "verify_case") {
				return o, invalid
			}
			o.autoImage = enabled
		case "layer":
			if o.suite != "board" || !slices.Contains([]string{"kernel", "io", "system", "media", "desktop"}, o.layer) {
				return o, invalid
			}
		case "rounds":
			if !slices.Contains([]string{"release", "aging", "reboot", "suspend"}, o.suite) {
				return o, invalid
			}
		case "checks":
			if !stationcases.DesktopWorkflow(o.suite) && !slices.Contains([]string{"smoke", "setup", "login", "desktop", "local-desktop", "board"}, o.suite) || len(list(m, k)) < 1 || len(list(m, k)) > 28 {
				return o, invalid
			}
			for _, v := range list(m, k) {
				id, _ := v.(string)
				if id == "" || slices.Contains(o.checks, id) {
					return o, invalid
				}
				o.checks = append(o.checks, id)
			}
		case "desktop_transport":
			if o.transport != "usb" || !stationcases.DesktopWorkflow(o.suite) && !slices.Contains([]string{"setup", "login", "desktop", "local-desktop"}, o.suite) {
				return o, invalid
			}
		default:
			return o, invalid
		}
	}
	rounds, err := integer(m, "rounds", 500, 1, 500)
	if err != nil {
		return o, err
	}
	if o.suite == "board" && o.layer == "" || o.suite == "system" && o.chip != "K3" {
		return o, invalid
	}
	o.rounds = rounds
	if o.layered() {
		o.rounds = 1
	}
	if has(m, "verify_case") {
		c := obj(m, "verify_case")
		rev, ok := number64(c, "case_revision")
		if len(c) != 2 || !ok || rev < 1 || !stationcases.IsShellReference(str(c, "case_id")) {
			return o, errors.New("请提供核版用例的本机编号和版本")
		}
		o.verify = &CaseStep{Kind: "shell", CaseID: str(c, "case_id"), Revision: rev, Channels: []string{"adb"}}
	}
	return o, nil
}

func debianGate() CaseStep {
	return CaseStep{Kind: "check", Systems: []string{"debian"}, Channels: []string{"adb"}, Retries: 3, Wait: 180}
}

func (o releaseOptions) full() bool { return o.suite == "daily" || o.suite == "version" }

func (o releaseOptions) layered() bool {
	return o.full() || o.suite == "board" || o.suite == "daily-batch" || o.suite == "system"
}

func (o releaseOptions) selection(idx *stationcases.ReleaseIndex) ([]string, error) {
	smoke := []string{"SYS-08", "SYS-09", "SYS-11"}
	aging := []string{"RBT-01", "PWR-02"}
	var ids []string
	switch o.suite {
	case "check":
		return nil, nil
	case "smoke":
		ids = smoke
	case "release":
		ids = append(smoke, aging...)
	case "reboot":
		ids = aging[:1]
	case "suspend":
		ids = aging[1:]
	case "aging":
		ids = aging
	case "setup", "desktop", "login", "local-desktop":
		for _, row := range idx.Checks {
			if row.Mode == o.suite && row.DesktopSuite() == "" && row.Reference(o.chip) != nil || o.suite == "local-desktop" && row.Mode == "desktop" && row.Both == nil && row.K1 == nil && row.K3 == nil {
				ids = append(ids, row.ID)
			}
		}
		// Check rejection before signing in. Open Sound immediately before
		// the drag check so the original session can be handed over intact.
		before, after := "GUI-27", "GUI-25"
		if o.suite == "desktop" {
			before, after = "GUI-16", "GUI-11"
		}
		if i := slices.Index(ids, before); i >= 0 && slices.Contains(ids, after) {
			ids = slices.Delete(ids, i, i+1)
			j := slices.Index(ids, after)
			if o.suite == "desktop" {
				j++
			}
			ids = slices.Insert(ids, j, before)
		}
	default:
		ids = idx.DesktopSelection(o.suite)
		if len(ids) == 0 {
			return nil, errors.New("请安装包含已核对桌面专项的工位版本")
		}
		if len(o.checks) > 0 {
			if o.suite == "upgrade-desktop" && !slices.Equal(ids, o.checks) {
				return nil, errors.New("升级后桌面复查需要完整的四项原顺序")
			}
			selected := slices.DeleteFunc(ids, func(id string) bool { return !slices.Contains(o.checks, id) })
			if !slices.Equal(selected, o.checks) {
				return nil, errors.New("请按原顺序选择当前桌面专项的检查项")
			}
			return selected, nil
		}
	}
	if len(ids) == 0 {
		return nil, stationcases.ErrReleaseIndex
	}
	for _, id := range o.checks {
		if !slices.Contains(ids, id) {
			return nil, errors.New("所选检查不属于当前自动化阶段，或需要专用实物条件")
		}
	}
	if len(o.checks) > 0 {
		return o.checks, nil
	}
	return ids, nil
}

func (s *Session) releaseStep(ctx context.Context, a Attachment, o releaseOptions, row stationcases.ReleaseCheck, rev string, shared *sharedVisualReview) (CaseStep, string, error) {
	ref := row.Reference(o.chip)
	if ref == nil {
		if o.suite == "local-desktop" && row.Mode == "desktop" {
			return CaseStep{Kind: "visual", CaseID: row.ID, Stage: "login-desktop", Catalog: rev, DesktopTransport: o.transport}, "", nil
		}
		return CaseStep{}, "", stationcases.ErrReleaseIndex
	}
	step := CaseStep{Kind: "titanx", CaseID: ref.ID, CaseCode: ref.Code}
	switch ref.Target {
	case "pc":
		step.ScriptSHA, step.Rounds = ref.SHA, o.rounds
		if o.suite == "version" && row.Mode == "reboot" {
			step.Rounds = shared.index.Selection().Rounds["aging"]
		}
	case "board":
		step.BoardSHA, step.Rounds = ref.SHA, 1
	case "desktop":
		stage := map[string]string{"setup": "team-setup", "login": "team-login", "desktop": "team-login-desktop"}[row.Mode]
		step.Kind, step.CaseID, step.VisualSHA, step.Catalog, step.Stage, step.DesktopTransport = "visual", "TX-"+ref.ID, ref.SHA, rev, stage, o.transport
	default:
		return step, "", stationcases.ErrReleaseIndex
	}
	// Resolve by id AND code even on a cold station. Only a live approved
	// definition may supply a project, never a pending draft or cached list.
	item, err := s.readPlanTeam(ctx, a, step)
	if err != nil {
		return step, "", err
	}
	if item["personal"] != true || item["target"] != ref.Target || item["runnable"] != true ||
		ref.Target != "board" && item["reviewed"] != true ||
		ref.Target == "desktop" && (item["execution_mode"] != "ai_visual" || !stationcases.MatchesReleaseProfile(row.ID, step, item) || item["visual_sha256"] != ref.SHA || item["desktop_access"] != "allowed") ||
		ref.Target != "desktop" && (item["execution_mode"] != "script" || item["script_sha256"] != ref.SHA) {
		return step, "", errors.New("团队用例的授权、执行位置、评审或内容摘要与发版清单不一致")
	}
	if o.layered() {
		device := str(item, "device_code")
		if device == "" || shared.device != "" && shared.device != device {
			return step, "", errors.New("请核对所选用例绑定的同一个人设备")
		}
		shared.device = device
	}
	if step.Kind == "visual" {
		if err := shared.index.CheckDesktopStep(step, item, str(obj(a.Row, "info"), "model")); err != nil {
			return step, "", err
		}
	}
	project, err := row.Project(o.chip, item)
	if o.full() && (err != nil || project != fullProject(row.ID)) {
		return step, "", errors.New("请核对完整计划的原项目和实板绑定")
	}
	if err != nil && o.chip == "K1" && step.Kind == "visual" {
		if !shared.index.K1Selection(o.suite, o.checks) {
			return step, "", visualSelectionError(o.suite)
		}
		id, e := shared.member(a, step, item)
		if e != nil {
			return step, "", e
		}
		if id != row.ID {
			return step, "", visualSelectionError(o.suite)
		}
		return step, "K3", nil
	}
	if step.Kind == "titanx" {
		step.Project = project
	}
	return step, project, err
}

func (s *Session) ReleaseTemplate(ctx context.Context, a Attachment, opts Object, idx *stationcases.ReleaseIndex, revision string) (Object, error) {
	if !s.managesCases() || s.proof != nil {
		return nil, errOwner
	}
	if idx == nil || idx.ID != "debian-release" || !revisionHash.MatchString(revision) {
		return nil, stationcases.ErrReleaseIndex
	}
	o, err := parseReleaseOptions(opts)
	if err != nil {
		return nil, err
	}
	if !a.releaseBoard(o.chip) {
		return nil, errors.New("所选芯片与当前连接的实板型号不符，或尚未完成板卡识别")
	}
	if o.suite == "local-desktop" && idx.SupportsDesktopChecks() {
		o.suite = "desktop-basics"
	}
	if stationcases.DesktopWorkflow(o.suite) {
		o.transport = "usb"
	}
	var ids []string
	var groups []stationcases.ReleaseGroup
	if o.full() {
		idx, _, err = idx.ForSelection("daily-batch", "", str(obj(a.Row, "info"), "model"))
		if err != nil {
			return nil, err
		}
		video := false
		if o.suite == "version" {
			o.transport = "usb"
			cat, e := s.Visual(ctx, "list_visual_cases", nil)
			if e != nil || cat["revision"] != revision || !fullDesktop(cat) {
				return nil, errors.New("完整发版需要支持桌面专项、专用账号、USB 桌面和连续登录的工位")
			}
			video = cat["video_site_available"] == true
		}
		groups, err = idx.Selection().FullGroups(o.suite, o.chip, video)
		if err != nil {
			return nil, err
		}
		for _, g := range groups {
			ids = append(ids, g.Checks...)
		}
		// Only the scoped copy returned for the approved batch may
		// include the standalone Pinyin case in its coverage.
		if o.suite == "version" {
			idx.Checks = append(idx.Checks, stationcases.PinyinSupplement())
		}
	} else if o.layered() {
		idx, ids, err = idx.ForSelection(o.suite, o.layer, str(obj(a.Row, "info"), "model"))
		if err == nil && len(o.checks) > 0 {
			ids = slices.DeleteFunc(ids, func(id string) bool { return !slices.Contains(o.checks, id) })
			if !slices.Equal(ids, o.checks) {
				return nil, errors.New("请按分层目录中的原顺序选取同组板端用例")
			}
		}
	} else {
		ids, err = o.selection(idx)
	}
	if err != nil {
		return nil, err
	}
	plan := CasePlan{Name: "Debian " + o.chip + " · " + releaseSuites[o.suite]}
	plan.Steps = []CaseStep{debianGate()}
	var image *stationcases.PlanImage
	if o.autoImage {
		image, err = s.currentPlanImage(ctx, a)
		if err != nil {
			return nil, err
		}
		if image != nil {
			plan.Steps[0].ImageTaskID = image.TaskID
			o.verify = image.VerifyStep()
		}
	}
	verify := func() {
		if o.verify != nil && plan.Steps[len(plan.Steps)-1].Kind != "shell" {
			plan.Steps = append(plan.Steps, *o.verify)
		}
	}
	if o.verify != nil {
		if _, err := s.planReference(ctx, a, *o.verify); err != nil {
			return nil, fmt.Errorf("核版用例不可用，%w", err)
		}
	}
	verify()
	checks := map[string]stationcases.ReleaseCheck{}
	// The admitted plan is the only execution record. Coverage describes
	// prerequisites and exclusions, never observed results.
	coverage := Object{"catalogue_count": len(idx.Checks), "verify_case": o.verify != nil}
	if o.autoImage {
		coverage["image"] = image
	}
	if o.full() {
		coverage["groups"] = groups
	} else if v := idx.Selection(); v != nil {
		if o.suite == "board" {
			for _, l := range v.Layers {
				if l.Key == o.layer {
					coverage["layer"], coverage["group_id"] = l.Key, l.Group
					plan.Name = "Debian " + o.chip + " · " + l.Title
				}
			}
		} else if o.suite == "daily-batch" {
			coverage["group_id"] = v.Groups["smoke"]
		} else if group := v.Groups[o.suite]; group != 0 && o.suite != "smoke" {
			coverage["group_id"] = group
		}
	}
	excluded := map[string][]string{}
	for _, c := range idx.Checks {
		checks[c.ID] = c
		if slices.Contains(ids, c.ID) {
			continue
		}
		group := "release_client"
		switch {
		case c.ID == "MAN-10":
			group = "requires_previous_release"
		case c.Mode == "manual" && strings.HasPrefix(c.ID, "GUI-"):
			group = "requires_fixture"
		case c.ID == "MAN-04" || c.ID == "MAN-05" || c.ID == "MAN-06":
			group = "requires_environment"
		case c.ID == "MAN-03" || c.ID == "MAN-09":
			group = "partial_automation"
		case c.Mode == "manual":
			group = "manual_sampling"
		case c.Reference(o.chip) != nil || c.Mode == "desktop" || c.Mode == "batch":
			group = "other_phases"
		}
		excluded[group] = append(excluded[group], c.ID)
	}
	coverage["excluded"] = excluded
	selected := []Object{}
	shared := sharedVisualReview{index: idx}
	batchStart := map[string]int{}
	if o.suite == "daily-batch" {
		batchStart[ids[0]] = len(ids)
	}
	for _, g := range groups {
		if g.Batched() {
			batchStart[g.Checks[0]] = len(g.Checks)
		}
	}
	for _, id := range ids {
		row := checks[id]
		step, project, err := s.releaseStep(ctx, a, o, row, revision, &shared)
		if err != nil {
			return nil, fmt.Errorf("%s（%s）%w", row.Title, id, err)
		}
		if step.ScriptSHA != "" {
			verify()
		}
		plan.Steps = append(plan.Steps, step)
		info := Object{"id": id, "title": row.Title, "step": len(plan.Steps)}
		if row.DesktopProbe != "" {
			info["desktop_probe"] = row.DesktopProbe
		}
		if project != "" {
			info["project"] = project
		}
		if n := batchStart[id]; n > 0 {
			group := make([]int, n)
			for j := range group {
				group[j] = len(plan.Steps) + j
			}
			plan.TeamBatches = append(plan.TeamBatches, group)
		}
		if idx.DesktopBoard(id) {
			info["required_desktop"] = "gnome"
		}
		if id == "SYS-09" {
			info["requires"] = "memtester"
		}
		selected = append(selected, info)
		if step.ScriptSHA != "" {
			verify()
		}
	}
	verify()
	if len(shared.ids) > 0 {
		if !slices.Equal(shared.ids, o.checks) {
			return nil, visualSelectionError(o.suite)
		}
		if o.suite != "setup" {
			cat, e := s.Visual(ctx, "list_visual_cases", nil)
			if e != nil || cat["revision"] != revision {
				return nil, errLoginSelection
			}
			account, e := s.Visual(ctx, "get_visual_login_account", Object{"device": a.Key, "connection_id": a.Connection})
			if e != nil {
				return nil, e
			}
			for _, id := range shared.ids {
				if !validSharedProfile(id, o.suite, cat, account) {
					return nil, errLoginSelection
				}
			}
		}
	}
	coverage["selected"] = selected
	if _, err := ParseCasePlan(plan); err != nil {
		return nil, err
	}
	return Object{"key": a.Key, "serial": a.Serial, "connection_id": a.Connection, "template_id": idx.ID, "chip": o.chip, "suite": o.suite, "coverage": coverage, "plan": plan}, nil
}

// The directory is selected again by the server. Template input cannot
// supply a model, and a label or a device name is not identity evidence.
func (a Attachment) releaseBoard(chip string) bool {
	info := obj(a.Row, "info")
	return !a.RegistryDegraded() && a.Serial != "" && a.Connection != "" && a.Row["alive"] == true &&
		a.Row["management_mode"] != "port" && a.Row["key"] == a.Key && a.Row["serial"] == a.Serial &&
		a.Row["connection_id"] == a.Connection && (info["serial"] == nil || info["serial"] == a.Serial) &&
		stationcases.ReleaseBoard(str(info, "model"), chip)
}
