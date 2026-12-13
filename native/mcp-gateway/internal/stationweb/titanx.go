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
		data, status, e := link.query(ctx, "/api/devices", nil, ownerHeaders())
		rows, ok := data["devices"].([]any)
		if e != nil || status != 200 || !ok {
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
func titanXInstalled(w stationcases.Workbench, version string) bool {
	if runtime.GOOS == "windows" {
		executable, e := os.Executable()
		return e == nil && stationtitanx.WindowsWorker(filepath.Dir(executable), version) != ""
	}
	dir, e := os.Lstat(w.GUI)
	return e == nil && dir.IsDir() && stationtitanx.LinuxWorker("/") != ""
}
func (s *Server) titanxSettings(w http.ResponseWriter, r *http.Request, body object, remote bool) bool {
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
	if remote || base == "" || !titanXInstalled(station.Workbench, s.cfg.Version) {
		if action == "titanx-status" && !remote {
			if status := s.titanxInstallStatus(r); status != nil {
				reply(w, 200, object{"component": status})
				return true
			}
		}
		failure(w, 409, "此入口需要在单机 DeckLab 上安装含 TitanX 组件的工位包", "")
		return true
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	data, e := station.Request(ctx, body)
	var invalid *stationtitanx.Error
	switch {
	case e == nil:
		reply(w, 200, data)
	case errors.As(e, &invalid):
		failure(w, invalid.Status, invalid.Message, "")
	default:
		failure(w, 503, "读写 TitanX 工位失败，请刷新核对工位配置", "")
	}
	return true
}
