package stationapi

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationcases"
	"decklab/mcp-gateway/internal/stationflash"
)

// CasePlan is an ordered set of references, not another case library. The
// station never accepts a command, remote address, account or runner program
// in a plan. Each reference is resolved again at its own dispatch boundary.
type CasePlan struct {
	Name  string     `json:"name"`
	Steps []CaseStep `json:"steps"`
}

type CaseStep struct {
	Kind             string   `json:"kind"`
	CaseID           string   `json:"case_id,omitempty"`
	CaseCode         string   `json:"case_code,omitempty"`
	Revision         int64    `json:"case_revision,omitempty"`
	Rounds           int      `json:"rounds,omitempty"`
	Project          string   `json:"project,omitempty"`
	ScriptSHA        string   `json:"script_sha256,omitempty"`
	BoardSHA         string   `json:"board_script_sha256,omitempty"`
	VisualSHA        string   `json:"visual_sha256,omitempty"`
	Stage            string   `json:"stage,omitempty"`
	DesktopTransport string   `json:"desktop_transport,omitempty"`
	Catalog          string   `json:"catalogue_revision,omitempty"`
	Systems          []string `json:"systems,omitempty"`
	Channels         []string `json:"channels,omitempty"`
	Retries          int      `json:"retries,omitempty"`
	Wait             int      `json:"wait_seconds,omitempty"`
	Artifact         string   `json:"artifact_id,omitempty"`
	Firmware         string   `json:"firmware_artifact_id,omitempty"`
	SkipEC           bool     `json:"skip_ec,omitempty"`
	Storage          string   `json:"target_storage,omitempty"`
	Verify           string   `json:"verify,omitempty"`
}

var (
	pcReference    = regexp.MustCompile(`^pc-[0-9a-f]{24}$`)
	shellReference = regexp.MustCompile(`^shell-[0-9a-f]{24}$`)
	planProject    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$`)
	teamReference  = regexp.MustCompile(`^[1-9][0-9]{0,14}$`)
	caseReference  = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,120}$`)
	systemID       = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,63}$`)
)

// JSON null must not silently remove a requested transport or EC exclusion.
func (s *CaseStep) UnmarshalJSON(raw []byte) error {
	type step CaseStep
	var in struct {
		step
		DesktopTransport json.RawMessage `json:"desktop_transport"`
		SkipEC           json.RawMessage `json:"skip_ec"`
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&in); err != nil {
		return err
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
	*s = CaseStep(in.step)
	return nil
}

func ParseCasePlan(input any) (CasePlan, error) {
	var plan CasePlan
	raw, e := json.Marshal(input)
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if e != nil || len(raw) > 24<<10 || d.Decode(&plan) != nil || !planLabel(plan.Name, 80) || len(plan.Steps) < 1 || len(plan.Steps) > 32 {
		return CasePlan{}, errors.New("请提供计划名称和 1 至 32 个步骤，仅引用已保存的用例或镜像")
	}
	for i, step := range plan.Steps {
		if err := step.validate(); err != nil {
			return CasePlan{}, fmt.Errorf("第 %d 步，%w", i+1, err)
		}
	}
	return plan, nil
}

func planLabel(s string, n int) bool {
	return s != "" && strings.TrimSpace(s) == s && utf8.RuneCountInString(s) <= n && !strings.ContainsFunc(s, unicode.IsControl)
}

func (step CaseStep) validate() error {
	team, visual, flash := step.Kind == "titanx", step.Kind == "visual", step.Kind == "flash"
	shell, local, check := step.Kind == "shell", step.Kind == "local", step.Kind == "check"
	if step.DesktopTransport != "" && (!visual || step.DesktopTransport != "usb" || !stationcases.USBDesktopStage(step.Stage)) {
		return errors.New("仅团队首次设置、专用登录和登录后桌面步骤可指定 USB 桌面")
	}
	if step.CaseCode != "" && (!stationcases.ValidCaseCode(step.CaseCode) ||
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
		if !teamReference.MatchString(step.CaseID) || step.Project != "" && !planProject.MatchString(step.Project) ||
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
		if len(step.Systems) > 0 || !stationflash.IsPhysicalDisk(step.Storage) || step.Verify == "" {
			return errors.New("刷写需要明确指定物理盘和校验方式")
		}
		if _, e := stationflash.Intent(step.flashFields()); e != nil {
			return errors.New("请检查已准备的镜像编号和校验方式")
		}
	default:
		return errors.New("未知步骤类型")
	}
	return nil
}

func (step CaseStep) flashFields() Object {
	m := Object{"mode": "full", "artifact_id": step.Artifact, "target_storage": step.Storage, "verify": step.Verify, "reset_after": true}
	if step.Firmware != "" {
		m["firmware_artifact_id"] = step.Firmware
	}
	if step.SkipEC {
		m["skip_ec"] = true
	}
	return m
}

func (plan CasePlan) Review(a Attachment) string {
	b, _ := json.Marshal([]any{a.Key, a.Serial, a.Connection, plan})
	digest := sha256.Sum256(b)
	return hex.EncodeToString(digest[:])
}

func (plan CasePlan) WritesDisk() bool {
	return slices.ContainsFunc(plan.Steps, func(s CaseStep) bool { return s.Kind == "flash" })
}

func (step CaseStep) lanes() []string {
	if len(step.Channels) > 0 {
		return step.Channels
	}
	return []string{"adb", "ssh", "serial"}
}
