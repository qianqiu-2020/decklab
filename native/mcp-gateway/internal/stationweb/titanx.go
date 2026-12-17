//go:build decklab_registry_slice

package stationweb

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationcases"
	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/stationtitanx"
)

func titanXStation(base string, link *Link) stationtitanx.Station {
	s := stationtitanx.Station{Workbench: stationcases.Paths(base)}
	s.Devices = func(ctx context.Context) ([]object, error) {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if link == nil {
			return nil, unavailable
		}
		data, status, e := link.query(ctx, "/api/devices", url.Values{"desktop_access": {"1"}, "session_activity": {"1"}}, ownerHeaders())
		rows, ok := data["devices"].([]any)
		// A degraded directory omits leases and operations. It cannot prove
		// that replacing the running worker is safe.
		if e != nil || status != 200 || !ok || data["registry_degraded"] == true {
			return nil, unavailable
		}
		out := make([]object, 0, len(rows))
		for _, v := range rows {
			r, ok := v.(object)
			if !ok {
				return nil, unavailable
			}
			out = append(out, r)
		}
		return out, nil
	}
	s.Binding = func(ctx context.Context, item object) (object, error) {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		q := url.Values{"adb_binding": {"1"}}
		for _, k := range []string{"key", "serial", "connection_id"} {
			q.Set(k, str(item, k))
		}
		data, status, e := link.query(ctx, "/api/hardware", q, ownerHeaders())
		if e != nil || status != 200 {
			return nil, unavailable
		}
		binding, _ := data["adb_binding"].(object)
		return binding, nil
	}
	s.State = func(ctx context.Context) string {
		if runtime.GOOS == "windows" {
			raw, e := stationowner.ReadProcessReceipt(ctx, base)
			if e != nil {
				return "inactive"
			}
			receipt, e := decode(raw)
			if e == nil && one(str(receipt, "titanx_state"), "active", "activating", "failed") {
				return str(receipt, "titanx_state")
			}
			return "inactive"
		}
		ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		out, e := exec.CommandContext(ctx, "/usr/bin/systemctl", "show", "decklab-titanx.service", "-p", "ActiveState", "--value").Output()
		if e != nil {
			return "unknown"
		}
		return strings.TrimSpace(string(out))
	}
	return s
}
func titanXInstalledWorker(w stationcases.Workbench, version string) string {
	if runtime.GOOS == "windows" {
		executable, e := os.Executable()
		if e != nil {
			return ""
		}
		return stationtitanx.WindowsWorker(filepath.Dir(executable), version)
	}
	dir, e := os.Lstat(w.GUI)
	if e != nil || !dir.IsDir() {
		return ""
	}
	return stationtitanx.LinuxWorker("/")
}

// Only operations on an existing station binding may be delegated. Keep the
// settings document, platform credentials and connection changes owner-only.
func titanxBoardAction(body object) bool {
	allowed := []string{"action", "actor"}
	switch str(body, "action") {
	case "titanx-status":
	case "titanx-add-board":
		allowed = append(allowed, "revision", "node_id", "lab_id", "serial", "project", "slot", "com")
	case "titanx-maintain":
		if !one(str(body, "operation"), "pause", "resume") {
			return false
		}
		allowed = append(allowed, "revision", "operation", "slot", "serial")
	default:
		return false
	}
	for k := range body {
		if !one(k, allowed...) {
			return false
		}
	}
	return !has(body, "actor") || body["actor"] == "decklab-mcp"
}

func titanxBoardStatus(data object) object {
	out := object{}
	for _, k := range []string{
		"configured", "personal", "node_id", "lab_id", "slots", "first_com", "revision", "paused_slots",
		"applied_slots", "worker_state", "registered", "reported_slots", "board_states", "local_board_states",
		"reported_channels", "platform_state", "next_slot", "default_project", "available_boards",
	} {
		if v, ok := data[k]; ok {
			out[k] = v
		}
	}
	if has(data, "platform_error") {
		out["platform_error"] = "无法确认 TitanX 平台状态，请联系工位主用户核对接入"
	}
	return out
}

func (s *Server) titanxSettings(w http.ResponseWriter, r *http.Request, body object, owner bool) bool {
	action := str(body, "action")
	if !one(action, "titanx-status", "titanx-labs", "titanx-initialize", "titanx-add-board", "titanx-maintain") {
		return false
	}
	if s.cfg.Settings.Applying() {
		failure(w, 409, "正在应用配置，请稍候", "")
		return true
	}
	base := s.cfg.Settings.Environment()["BASE"]
	station := titanXStation(base, s.cfg.Backend)
	worker := titanXInstalledWorker(station.Workbench, s.cfg.Version)
	if base == "" || worker == "" {
		if action == "titanx-status" {
			if status := s.titanxInstallStatus(r); status != nil {
				if !owner {
					status["local_install"] = false
					delete(status, "error")
				}
				reply(w, 200, object{"component": status})
				return true
			}
		}
		failure(w, 409, "此入口需要在单机 DeckLab 上安装含 TitanX 组件的工位包", "")
		return true
	}
	if cfg, ok := body["configuration"].(object); action == "titanx-initialize" && ok && cfg["mode"] == "personal" && !stationtitanx.SupportsPersonal(worker) {
		failure(w, 409, "请先更新支持个人设备的 TitanX 组件", "")
		return true
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	station.RevokePersonal = func(ctx context.Context, node string) error {
		return station.RevokeWorker(ctx, s.cfg.Store, node)
	}
	data, e := station.Request(ctx, body)
	var invalid *stationtitanx.Error
	switch {
	case e == nil:
		if !owner {
			reply(w, 200, titanxBoardStatus(data))
			return true
		}
		if action == "titanx-status" && data["personal"] != true && !stationtitanx.SupportsPersonal(worker) {
			delete(data, "personal_setup")
			data["personal_supported"] = false
		}
		reply(w, 200, data)
	case errors.As(e, &invalid):
		failure(w, invalid.Status, invalid.Message, "")
	default:
		failure(w, 503, "读写 TitanX 工位失败，请刷新核对工位配置", "")
	}
	return true
}
