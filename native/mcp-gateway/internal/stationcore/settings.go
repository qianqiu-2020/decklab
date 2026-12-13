//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"os"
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
	return opts.loadProposed(env, docs, true)
}

func (o *Options) loadProposed(env map[string]string, docs object, consoleOverride bool) error {
	lookup := func(name string) (string, bool) {
		key := strings.TrimPrefix(name, "DECKLAB_")
		if key == "PROFILES" || key == "CONSOLE_PASSWORD" && !consoleOverride {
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
	_, override := os.LookupEnv("DECKLAB_CONSOLE_PASSWORD")
	return o.loadProposed(env, o.Settings.Documents(), override || o.Settings.Saved("CONSOLE_PASSWORD"))
}

func (s *Station) serveSettings(w http.ResponseWriter, raw *http.Request, r request) bool {
	if r.path != "backend-settings" && r.path != "settings-activate" && r.path != "settings-health" {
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
		revision := svc.Revision()
		data := object{"revision": revision, "restarting": svc.Applying(), "wiring_revision": revision}
		if raw.Header.Get("X-DeckLab-Owner") == "1" {
			data["k3_usb_speed_supported"] = s.flashFeatures(r.ctx)["k3_usb_speed"]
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
		if !strings.EqualFold(strings.TrimSpace(media), "application/json") || len(raw.TransferEncoding) != 0 || raw.ContentLength <= 0 || r.path == "settings-activate" && raw.ContentLength > 4096 {
			respond(w, 400, nil, problem(400, "配置请求格式无效"))
			return true
		}
	}
	p := stationsettings.Policy{Role: "backend", Private: true, Prepare: s.prepareSettings}
	if r.path == "settings-activate" {
		r.data = object{"action": "activate", "revision": r.data["revision"]}
	} else {
		p.Prepare = func(ctx context.Context, plan *stationsettings.Plan) error {
			plan.Phase("checking-backend-config")
			if err := backendPreflight(ctx, plan); err != nil {
				return err
			}
			return s.prepareSettings(ctx, plan)
		}
	}
	status, data, after := svc.Request(r.ctx, r.data, p)
	if r.data == nil && status == 200 {
		data["k3_usb_speed_supported"] = s.flashFeatures(r.ctx)["k3_usb_speed"]
	}
	respond(w, status, data, nil)
	if after != nil {
		_ = http.NewResponseController(w).Flush()
		after()
	}
	return true
}

func backendPreflight(ctx context.Context, plan *stationsettings.Plan) error {
	env, old := plan.Environment, plan.Active
	token := env["BACKEND_TOKEN"]
	if env["BACKEND_URL"] != "" || len(token) < 32 || len(token) > 4096 || strings.ContainsFunc(token, func(r rune) bool { return r < 33 || r > 126 }) {
		return &stationsettings.Failure{Status: 400, Message: "后端连接配置无效"}
	}
	if _, err := tls.LoadX509KeyPair(env["BACKEND_CERT"], env["BACKEND_KEY"]); err != nil {
		return &stationsettings.Failure{Status: 400, Message: "后端证书或私钥无效"}
	}
	if env["BACKEND_BIND"] != old["BACKEND_BIND"] || env["BACKEND_PORT"] != old["BACKEND_PORT"] {
		port := env["BACKEND_PORT"]
		if port == old["BACKEND_PORT"] {
			port = "0"
		}
		var lc net.ListenConfig
		listener, e := lc.Listen(ctx, "tcp", net.JoinHostPort(env["BACKEND_BIND"], port))
		if e != nil {
			return &stationsettings.Failure{Status: 409, Message: "新监听地址不可用，当前服务保留"}
		}
		listener.Close()
	}
	return nil
}

func (s *Station) prepareSettings(ctx context.Context, plan *stationsettings.Plan) error {
	plan.Phase("checking-collector-idle")
	s.jobs.mu.Lock()
	defer s.jobs.mu.Unlock()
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
		a.shells.mu.Unlock()
		if pending != 0 {
			return &stationsettings.Failure{Status: 423, Message: "SSH 仍在建立连接", Blocker: "session-starting"}
		}
	}
	s.jobs.closing = true
	return nil
}

func (s *Station) settingsPath() string {
	if s.config.Settings != nil {
		return s.config.Settings.Path()
	}
	return stationconfig.Path(s.config.Base)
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
