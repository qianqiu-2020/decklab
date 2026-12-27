//go:build decklab_registry_slice

package stationadmin

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"decklab/mcp-gateway/internal/hostsetup"
	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationdb"
	"decklab/mcp-gateway/internal/stationfleet"
	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/stationtask"
)

var errDepartureBusy = errors.New("工位或任务占用尚未结清，请保留数据并在工位完全停止后重试")
var errDepartureSettings = errors.New("请使用原工位账户核对数据目录及原登记，核实前请保留数据")

// Installer status 3 means the center acknowledged this departure. Never
// ask the operator to repeat the operation just to release the domain.
type domainPending struct{}

func (domainPending) Error() string {
	return "已退出中心，域名尚未确认即时释放。重装后可先用 HTTPS IP 地址，无需重复退出。"
}
func (domainPending) RegistryExitCode() int { return 3 }

// Match the launch directory first, then the optional relocated runtime
// BASE. Only saved settings are needed, never external board documents.
func (c command) leaveCenter(ctx context.Context) (object, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var defaults map[string]string
	if c.base == "" {
		base, err := launchBase()
		if err != nil {
			return nil, errDepartureSettings
		}
		defaults, err = hostsetup.PasswordDefaults(base)
		if err != nil {
			return nil, errDepartureSettings
		}
		c.base = base
		if defaults["BASE"] != "" {
			c.base = defaults["BASE"]
		}
	}
	launch, err := filepath.Abs(c.base)
	if err != nil {
		return nil, errDepartureSettings
	}
	settings := stationconfig.Path(launch)
	saved, err := stationconfig.Saved(settings)
	if err != nil {
		return nil, errDepartureSettings
	}
	base := launch
	env := stationconfig.ObjectAt(saved, "environment")
	if v, ok := env["BASE"].(string); ok {
		base = v
	}
	if !filepath.IsAbs(base) {
		return nil, errDepartureSettings
	}
	path := filepath.Join(base, "fleet-node.sqlite3")
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return object{"applied": false, "retired": false, "enrolled": false}, nil
	}
	if err != nil || !info.Mode().IsRegular() || !stationowner.OwnsSettings(path) || !stationowner.OwnsSettings(launch) {
		return nil, errDepartureSettings
	}
	root := os.Getenv("DECKLAB_STATIC")
	if root == "" {
		exe, err := os.Executable()
		if err != nil {
			return nil, errDepartureSettings
		}
		root = filepath.Dir(exe)
		if runtime.GOOS == "windows" {
			root = filepath.Join(root, "_internal")
		}
	}
	https := departureHTTPS(env, defaults)
	if !c.apply {
		return stationfleet.LeaveCenter(ctx, base, root, https, false)
	}
	web, err := lockPasswordReset(launch, &stationconfig.Snapshot{Saved: saved})
	if err != nil {
		return nil, errDepartureBusy
	}
	defer web.Close()
	collector, err := stationowner.Acquire(base)
	if err != nil {
		return nil, errDepartureBusy
	}
	defer collector.Close()
	current, err := stationconfig.Saved(settings)
	if err != nil || stationconfig.Digest(current) != stationconfig.Digest(saved) {
		return nil, errDepartureSettings
	}
	return leaveIfIdle(ctx, base, root, https, true, nil)
}

// The center needs to know if this name may still be in use by an
// external TLS endpoint. Do not pass unrelated service settings.
func departureHTTPS(env object, defaults map[string]string) map[string]string {
	https := map[string]string{}
	for _, key := range []string{"PUBLIC_ORIGIN", "HTTPS_CERT_MODE", "HTTPS_CERT"} {
		if v, ok := env[key].(string); ok {
			https[key] = v
		} else if v, ok := defaults[key]; ok {
			https[key] = v
		} else {
			https[key] = os.Getenv("DECKLAB_" + key)
		}
	}
	return https
}

// A preview is advisory. Recheck everything with both the collector and
// Web ownership locks held before applying.
func leaveIfIdle(ctx context.Context, base, root string, https map[string]string, apply bool, target *stationfleet.Departure) (object, error) {
	db, err := stationdb.ExistingRegistry(filepath.Join(base, "registry.sqlite3"), true)
	if err != nil {
		return nil, errDepartureBusy
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, errDepartureBusy
	}
	defer conn.Close()
	if idle, e := stationtask.IdleForRemoval(ctx, conn); e != nil || !idle {
		return nil, errDepartureBusy
	}
	return stationfleet.LeaveCenterBound(ctx, base, root, https, apply, target)
}
