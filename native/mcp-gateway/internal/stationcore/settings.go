//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"errors"
	"net/http"
	"os"
	"runtime"
	"strings"

	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationsettings"
)

func NewSettings(base, node string) *stationsettings.Service {
	svc := stationsettings.New(base, node)
	svc.ValidateProfiles = ValidateProfiles
	return svc
}

// Parse the proposed serial profiles and transfer limits with the same
// collector code as startup. Never write files or change the process env.
func ValidateProfiles(env map[string]string, docs object) error {
	var opts Options
	return opts.loadProposed(env, docs)
}

func (o *Options) loadProposed(env map[string]string, docs object) error {
	lookup := func(name string) (string, bool) {
		key := strings.TrimPrefix(name, "DECKLAB_")
		if key == "PROFILES" {
			return "", false
		}
		value, ok := env[key]
		return value, ok
	}
	if e := o.loadEnvironment(lookup); e != nil {
		return e
	}
	if profile := child(docs, "profiles"); profile != nil {
		book, e := parseProfiles(o.Profiles.named["default"], stationconfig.Canonical(profile))
		if e != nil {
			return e
		}
		o.Profiles = book
	}
	if hardware := child(docs, "hardware"); hardware != nil {
		return validateWiring(hardware)
	}
	return nil
}

func (o *Options) LoadSettings() error {
	if o.Settings == nil {
		o.Settings = NewSettings(o.Base, "backend")
	}
	if o.Settings.Err() != nil {
		return errors.New("unable to read station settings")
	}
	env := o.Settings.Environment()
	if o.Settings.Saved("BASE") {
		o.Base = env["BASE"]
	}
	if o.Directory == "" || o.Settings.Saved("BY_PATH") {
		o.Directory = env["BY_PATH"]
	}
	if o.Handoff == "" || o.Settings.Saved("HANDOFF") {
		o.Handoff = env["HANDOFF"]
	}
	// These process-level overrides are never read from Web settings. An
	// explicitly empty audit variable disables the fresh-install default.
	if value, set := os.LookupEnv("DECKLAB_TERMINAL_AUDIT_PER_BOARD"); set {
		enabled := value == "1"
		o.AuditPolicy.Override = &enabled
	}
	if worker := os.Getenv("DECKLAB_TERMINAL_GO_WORKER"); worker != "" {
		o.TerminalWorker = worker
	}
	return o.loadProposed(env, o.Settings.Documents())
}

func (s *Station) serveSettings(w http.ResponseWriter, raw *http.Request, r request) bool {
	if r.path != "settings-activate" && r.path != "settings-health" {
		return false
	}
	svc := s.config.Settings
	if svc == nil || svc.Err() != nil {
		respond(w, 503, nil, problem(503, "工位配置不可用"))
		return true
	}
	if r.actor != "web" || r.member != nil || r.share != "" || r.connection != "" || r.scoped || raw.Header.Get("X-DeckLab-Grant-Generation") != "" {
		respond(w, 403, nil, problem(403, "仅允许工位管理服务访问"))
		return true
	}
	if r.path == "settings-health" && r.data == nil {
		if raw.Header.Get("X-DeckLab-Owner") == "1" && r.q.Get("check_update") == "1" {
			s.updatePreflight(w, r)
			return true
		}
		revision := svc.Revision()
		data := object{"revision": revision, "restarting": svc.Applying(), "wiring_revision": revision}
		if raw.Header.Get("X-DeckLab-Owner") == "1" {
			data["k3_usb_speed_supported"] = s.flashFeatures(r.ctx)["k3_usb_speed"]
			data["image_rapidgzip_supported"] = s.config.LocalImport != nil && stationflash.SupportsRapidGzip(s.config.FlashProgram)
			if s.config.LocalImport != nil && stationflash.SupportsImportPipeline(s.config.FlashProgram) {
				data["image_import_pipeline_supported"] = true
			}
			if live := s.wiring.Load(); live != nil {
				data["wiring_revision"] = svc.WiringRevision(*live)
			}
		}
		respond(w, 200, data, nil)
		return true
	}
	if r.path == "settings-health" || r.path == "settings-activate" && r.data == nil {
		respond(w, 405, nil, problem(405, "method not allowed"))
		return true
	}
	if r.data != nil {
		media, _, _ := strings.Cut(raw.Header.Get("Content-Type"), ";")
		if !strings.EqualFold(strings.TrimSpace(media), "application/json") || len(raw.TransferEncoding) != 0 || raw.ContentLength <= 0 || raw.ContentLength > 4096 {
			respond(w, 400, nil, problem(400, "配置请求格式无效"))
			return true
		}
	}
	p := stationsettings.Policy{Private: true, Prepare: s.prepareSettings}
	r.data = object{"action": "activate", "revision": r.data["revision"]}
	status, data, after := svc.Request(r.ctx, r.data, p)
	respond(w, status, data, nil)
	if after != nil {
		_ = http.NewResponseController(w).Flush()
		after()
	}
	return true
}

func (s *Station) prepareSettings(ctx context.Context, plan *stationsettings.Plan) error {
	plan.Phase("checking-collector-idle")
	// Moving the data directory or socket replaces local workers too. Keep
	// open desktop and terminal sessions under the same guard as an update.
	return s.prepareRestart(ctx, runtime.GOOS == "darwin" && plan.ServicePathsChanged())
}

func (s *Station) prepareRestart(ctx context.Context, update bool) error {
	s.jobs.mu.Lock()
	defer s.jobs.mu.Unlock()
	if err := s.checkRestartIdle(ctx, update); err != nil {
		return err
	}
	s.jobs.closing = true
	return nil
}

// The caller holds jobs.mu. Only the final lease closes admission. A read-only
// preflight can report a blocker without interrupting a running operation.
func (s *Station) checkRestartIdle(ctx context.Context, update bool) error {
	busy := &stationsettings.Failure{Status: 423, Message: "后台任务仍在运行，请结束后再应用配置", Blocker: "active-tasks"}
	if s.jobs.closing || len(s.jobs.active) != 0 {
		return busy
	}
	activity, e := s.registry.SettingsActivity(ctx)
	if e != nil {
		return &stationsettings.Failure{Status: 503, Message: "暂时无法核实工位任务及占用状态，请稍后重试"}
	}
	if activity.ActiveTasks {
		return busy
	}
	if activity.ResourceHolds {
		return &stationsettings.Failure{Status: 423, Message: "存在设备操作占用或恢复保留，请先处理", Blocker: "board-holds", TaskID: activity.BlockingTaskID}
	}
	if activity.BoardInputLeases {
		return &stationsettings.Failure{Status: 423, Message: "存在板卡输入占用或待恢复租约，请先处理", Blocker: "board-holds"}
	}
	if update {
		s.desktops.mu.Lock()
		open := len(s.desktops.boards) != 0
		s.desktops.mu.Unlock()
		if open {
			return &stationsettings.Failure{Status: 423, Message: "远程桌面仍在使用，请在会话结束后再更新", Blocker: "desktop-session"}
		}
	}
	rows, _ := s.views()
	for _, v := range rows {
		a := v.a
		if a == nil {
			continue
		}
		if a.transfer.Load() != nil {
			return &stationsettings.Failure{Status: 423, Message: "文件传输仍在运行", Blocker: "file-transfer"}
		}
		if a.operation.Load() != nil || a.input.owner() != nil {
			return &stationsettings.Failure{Status: 423, Message: "串口有进行中的操作或输入占用，请先释放", Blocker: "serial-occupied"}
		}
		a.shells.mu.Lock()
		pending := a.shells.pending
		open := len(a.shells.active) != 0
		a.shells.mu.Unlock()
		if update && (pending != 0 || open) {
			return &stationsettings.Failure{Status: 423, Message: "SSH 或 ADB 终端仍在使用，请在会话结束后再更新", Blocker: "terminal-session"}
		}
		if pending != 0 {
			return &stationsettings.Failure{Status: 423, Message: "SSH 仍在建立连接", Blocker: "session-starting"}
		}
	}
	return nil
}

func (s *Station) settingsPath() string {
	if s.config.Settings != nil {
		return s.config.Settings.Path()
	}
	return stationconfig.Path(s.config.Base)
}

// Read the preference once for a new local import. Running jobs keep their decoder.
func (s *Station) useRapidGzip() bool {
	if s.config.Settings != nil {
		saved, e := stationconfig.Saved(s.settingsPath())
		if e != nil {
			return false
		}
		if v, ok := child(saved, "environment")["IMAGE_RAPIDGZIP"].(string); ok {
			return v == "1"
		}
	}
	return s.config.RapidGzip
}

// USB speed preferences take effect without restarting the active collector.
// A failed read leaves the last startup policy in force.
func (s *Station) useUSB2(device object) bool {
	speed, ports := s.config.K3USBSpeed, s.config.USB2Ports
	if s.config.Settings != nil {
		if saved, e := stationconfig.Saved(s.settingsPath()); e == nil {
			env := child(saved, "environment")
			if v, ok := env["FLASH_K3_USB_SPEED"].(string); ok {
				speed = v
			}
			if v, ok := env["FLASH_USB2_PORTS"].(string); ok {
				ports = v
			}
		}
	}
	return stationflash.UseUSB2(device, speed, ports)
}
