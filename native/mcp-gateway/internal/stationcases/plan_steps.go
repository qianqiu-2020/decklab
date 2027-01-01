package stationcases

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// MaxPlanSteps covers a complete workstation run with verification checkpoints.
// Saved mixed cases and their expansion retain their separate 32-step budget.
const MaxPlanSteps = 96

// StepPlan is an ordered set of references, not another case library. The
// station never accepts a command, remote address, account or runner program
// in a plan. Each reference is resolved again at its own dispatch boundary.
type StepPlan struct {
	Name        string     `json:"name"`
	Steps       []PlanStep `json:"steps"`
	TeamBatches [][]int    `json:"team_batches,omitempty"`
}

// TemporaryUpload binds one non-overwriting upload to a reviewed, bounded
// prepare/test/cleanup group. Paths are derived from the original request.
type TemporaryUpload struct {
	RequestID string `json:"request_id"`
	SHA256    string `json:"sha256"`
	Size      int64  `json:"size"`
	BootID    string `json:"boot_id"`
}

type PlanStep struct {
	ImageTaskID      string           `json:"image_task_id,omitempty"`
	AfterFlash       bool             `json:"after_flash,omitempty"`
	Temporary        *TemporaryUpload `json:"temporary_upload,omitempty"`
	Kind             string           `json:"kind"`
	CaseID           string           `json:"case_id,omitempty"`
	CaseCode         string           `json:"case_code,omitempty"`
	Revision         int64            `json:"case_revision,omitempty"`
	Rounds           int              `json:"rounds,omitempty"`
	Project          string           `json:"project,omitempty"`
	ScriptSHA        string           `json:"script_sha256,omitempty"`
	BoardSHA         string           `json:"board_script_sha256,omitempty"`
	VisualSHA        string           `json:"visual_sha256,omitempty"`
	Stage            string           `json:"stage,omitempty"`
	InitialUserRunID string           `json:"initial_user_run_id,omitempty"`
	DesktopTransport string           `json:"desktop_transport,omitempty"`
	Catalog          string           `json:"catalogue_revision,omitempty"`
	Systems          []string         `json:"systems,omitempty"`
	Channels         []string         `json:"channels,omitempty"`
	Retries          int              `json:"retries,omitempty"`
	Wait             int              `json:"wait_seconds,omitempty"`
	Artifact         string           `json:"artifact_id,omitempty"`
	Firmware         string           `json:"firmware_artifact_id,omitempty"`
	SkipEC           bool             `json:"skip_ec,omitempty"`
	Storage          string           `json:"target_storage,omitempty"`
	Verify           string           `json:"verify,omitempty"`
}

var (
	pcReference    = regexp.MustCompile(`^pc-[0-9a-f]{24}$`)
	shellReference = regexp.MustCompile(`^shell-[0-9a-f]{24}$`)
	mixedReference = regexp.MustCompile(`^mixed-[0-9a-f]{24}$`)
	visualTeamCase = regexp.MustCompile(`^TX-[1-9][0-9]*$`)
	revisionHash   = regexp.MustCompile("^[0-9a-f]{64}$")
	teamReference  = regexp.MustCompile(`^[1-9][0-9]{0,14}$`)
	caseReference  = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,120}$`)
	systemID       = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,63}$`)
)

// JSON null must not silently remove a requested transport or EC exclusion.
func (s *PlanStep) UnmarshalJSON(raw []byte) error {
	type step PlanStep
	var in struct {
		step
		ImageTaskID      json.RawMessage `json:"image_task_id"`
		AfterFlash       json.RawMessage `json:"after_flash"`
		Temporary        json.RawMessage `json:"temporary_upload"`
		InitialUserRunID json.RawMessage `json:"initial_user_run_id"`
		DesktopTransport json.RawMessage `json:"desktop_transport"`
		SkipEC           json.RawMessage `json:"skip_ec"`
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&in); err != nil {
		return err
	}
	if in.ImageTaskID != nil && (json.Unmarshal(in.ImageTaskID, &in.step.ImageTaskID) != nil || !imageTaskID.MatchString(in.step.ImageTaskID)) {
		return errors.New("image_task_id must reference the original system write")
	}
	if in.AfterFlash != nil {
		if string(in.AfterFlash) != "true" {
			return errors.New("after_flash must be true when specified")
		}
		in.step.AfterFlash = true
	}
	if in.Temporary != nil {
		upload := json.NewDecoder(bytes.NewReader(in.Temporary))
		upload.DisallowUnknownFields()
		if upload.Decode(&in.step.Temporary) != nil || in.step.Temporary == nil {
			return errors.New("temporary_upload must be an object")
		}
	}
	if in.InitialUserRunID != nil && (json.Unmarshal(in.InitialUserRunID, &in.step.InitialUserRunID) != nil || !releaseRunID.MatchString(in.step.InitialUserRunID)) {
		return errors.New("initial_user_run_id must be the original first-user run ID")
	}
	if in.DesktopTransport != nil {
		if json.Unmarshal(in.DesktopTransport, &in.step.DesktopTransport) != nil || in.step.DesktopTransport == "" {
			return errors.New("desktop_transport must be usb when specified")
		}
	}
	if in.SkipEC != nil {
		if in.Kind != "flash" || string(in.SkipEC) != "true" && string(in.SkipEC) != "false" {
			return errors.New("skip_ec must be a boolean on a flash step")
		}
		in.step.SkipEC = string(in.SkipEC) == "true"
	}
	*s = PlanStep(in.step)
	return nil
}

func ParseStepPlan(input any) (StepPlan, error) {
	var plan StepPlan
	raw, e := json.Marshal(input)
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if e != nil || len(raw) > 24<<10 || d.Decode(&plan) != nil || !planLabel(plan.Name, 80) || len(plan.Steps) < 1 || len(plan.Steps) > MaxPlanSteps {
		return StepPlan{}, fmt.Errorf("请提供计划名称和 1 至 %d 个步骤，定义不超过 24 KiB，仅引用已保存的用例或镜像", MaxPlanSteps)
	}
	for i, step := range plan.Steps {
		if step.AfterFlash && (i == 0 || plan.Steps[i-1].Kind != "flash" || step.Kind != "check" || step.ImageTaskID != "" ||
			!slices.Equal(step.Systems, []string{"debian"}) || !slices.Equal(step.Channels, []string{"adb"})) {
			return StepPlan{}, fmt.Errorf("第 %d 步，刷后核对必须紧跟整包刷写，通过 ADB 检查 Debian", i+1)
		}
		if !step.validImageRef(i, plan.Steps[0].ImageTaskID) || plan.Steps[0].ImageTaskID != "" && (step.Kind == "flash" || step.Kind == "mixed") {
			return StepPlan{}, errors.New("镜像核对须从原板的 Debian ADB 检查开始，不可与刷写或混合用例组合")
		}
		if err := step.validate(); err != nil {
			return StepPlan{}, fmt.Errorf("第 %d 步，%w", i+1, err)
		}
	}
	if err := plan.ValidateInitialUser(); err != nil {
		return StepPlan{}, err
	}
	if err := plan.ValidateBatches(); err != nil {
		return StepPlan{}, err
	}
	return plan, nil
}

func planLabel(s string, n int) bool {
	return s != "" && strings.TrimSpace(s) == s && utf8.RuneCountInString(s) <= n && !strings.ContainsFunc(s, unicode.IsControl)
}

func (step PlanStep) validate() error {
	if step.Temporary != nil && step.Kind != "titanx" {
		return errors.New("临时上传只适用于单次团队板端脚本")
	}
	if step.Kind == "mixed" {
		if !mixedReference.MatchString(step.CaseID) || step.Revision < 1 || !reflect.DeepEqual(step, PlanStep{Kind: "mixed", CaseID: step.CaseID, Revision: step.Revision}) {
			return errors.New("混合用例只接受用例编号和已保存的版本")
		}
		return nil
	}
	team, visual, flash := step.Kind == "titanx", step.Kind == "visual", step.Kind == "flash"
	shell, local, check := step.Kind == "shell", step.Kind == "local", step.Kind == "check"
	if step.InitialUserRunID != "" && (!visual || !LoginStage(step.Stage) || step.DesktopTransport != "usb" || !releaseRunID.MatchString(step.InitialUserRunID)) {
		return errors.New("仅 USB 专用登录或登录后桌面步骤可绑定首次建号运行")
	}
	if step.DesktopTransport != "" && (!visual || step.DesktopTransport != "usb" || !USBDesktopStage(step.Stage)) {
		return errors.New("仅团队首次设置、专用登录及登录后桌面步骤可指定 USB 桌面")
	}
	if step.CaseCode != "" && (!ValidCaseCode(step.CaseCode) ||
		!team && !(visual && strings.HasPrefix(step.Stage, "team-"))) {
		return errors.New("case_code 仅用于引用匹配的 TitanX 用例")
	}
	if !team && (step.Project != "" || step.ScriptSHA != "" || step.BoardSHA != "") || !visual && (step.Stage != "" || step.Catalog != "") ||
		!visual && !team && step.VisualSHA != "" || !local && !shell && step.Kind != "pc" && step.Revision != 0 ||
		!flash && (step.Artifact != "" || step.Firmware != "" || step.SkipEC || step.Storage != "" || step.Verify != "") ||
		(flash || check) && step.CaseID != "" || step.Rounds < 0 || step.Rounds > 1000 || !local && !team && step.Rounds > 1 {
		return errors.New("执行方式和步骤参数不匹配")
	}
	for i, name := range step.Systems {
		if len(step.Systems) > 12 || !systemID.MatchString(name) || slices.Contains(step.Systems[:i], name) {
			return errors.New("请使用不重复的操作系统 ID")
		}
	}
	if step.Retries < 0 || step.Retries > 3 || step.Wait < 0 || step.Wait > 600 || !shell && !check && len(step.Systems) == 0 && (len(step.Channels) > 0 || step.Retries > 0 || step.Wait > 0) {
		return errors.New("仅可为独立命令或系统检查设置通路、重试和等待时间")
	}
	for i, c := range step.Channels {
		if c != "serial" && c != "adb" && c != "ssh" || slices.Contains(step.Channels[:i], c) {
			return errors.New("可选通路为串口、ADB、SSH，每种最多一次")
		}
	}
	switch {
	case check:
		if len(step.Systems) == 0 {
			return errors.New("请指定允许的系统 ID")
		}
	case step.Kind == "pc":
		if !pcReference.MatchString(step.CaseID) || step.Revision < 1 {
			return errors.New("请选择已保存在本机的上位机用例和版本")
		}
	case shell, local:
		if local && (step.CaseID == "rtc-wake" || step.CaseID == "reboot-aging") && step.Revision == 0 {
			return nil
		}
		if !shellReference.MatchString(step.CaseID) || step.Revision < 1 {
			return errors.New("请选择已保存的 Shell 用例和版本")
		}
	case team:
		if !teamReference.MatchString(step.CaseID) || step.Project != "" && !ValidProjectCode(step.Project) ||
			step.BoardSHA != "" && (!revisionHash.MatchString(step.BoardSHA) || step.ScriptSHA != "" || step.VisualSHA != "") ||
			step.ScriptSHA != "" && (!revisionHash.MatchString(step.ScriptSHA) || step.VisualSHA != "") ||
			step.VisualSHA != "" && (!revisionHash.MatchString(step.VisualSHA) || step.Rounds > 100) {
			return errors.New("请核对 TitanX 编号、版本摘要和轮数")
		}
	case visual:
		linked := strings.HasPrefix(step.Stage, "team-")
		allowed := []string{"desktop", "setup", "login", "login-desktop", "team-desktop", "team-setup", "team-login", "team-login-desktop"}
		if !slices.Contains(allowed, step.Stage) || !caseReference.MatchString(step.CaseID) || !revisionHash.MatchString(step.Catalog) ||
			linked && (!visualTeamCase.MatchString(step.CaseID) || !revisionHash.MatchString(step.VisualSHA)) ||
			!linked && (step.VisualSHA != "" || visualTeamCase.MatchString(step.CaseID)) {
			return errors.New("请核对 AI 用例、桌面阶段和定义版本")
		}
	case flash:
		// The API validates the physical disk and native flash intent.
		if len(step.Systems) != 0 {
			return errors.New("刷写步骤不能指定操作系统条件")
		}
	default:
		return errors.New("未知步骤类型")
	}
	return nil
}

// Mixed cases are versioned references to ordinary local steps. Never accept
// nested plans, inline commands, external scheduling or disk writes here.
func ParseMixedCase(name string, steps any) (StepPlan, error) {
	plan, err := ParseStepPlan(object{"name": name, "steps": steps})
	if err != nil {
		return StepPlan{}, err
	}
	if len(plan.Steps) > 32 {
		return StepPlan{}, errors.New("混合用例最多允许 32 步")
	}
	script, visual := false, false
	for i, step := range plan.Steps {
		switch {
		case step.Kind == "pc" || step.Kind == "shell" || step.Kind == "local" && step.Revision > 0:
			script = true
		case step.Kind == "visual" && !strings.HasPrefix(step.Stage, "team-"):
			visual = true
		default:
			return StepPlan{}, fmt.Errorf("混合用例第 %d 步只能引用已保存的本机脚本或 AI 步骤", i+1)
		}
	}
	if !script || !visual {
		return StepPlan{}, errors.New("混合用例至少需要一项脚本和一项 AI 步骤")
	}
	return plan, nil
}

func (step PlanStep) Lanes() []string {
	if len(step.Channels) > 0 {
		return step.Channels
	}
	return []string{"adb", "ssh", "serial"}
}

func IsShellReference(id string) bool     { return shellReference.MatchString(id) }
func ValidSystemID(id string) bool        { return systemID.MatchString(id) }
func IsTeamVisualID(id string) bool       { return visualTeamCase.MatchString(id) }
func (step PlanStep) LoginRequired() bool { return LoginStage(step.Stage) }
