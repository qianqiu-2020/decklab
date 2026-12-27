//go:build decklab_registry_slice

package stationweb

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/stationsettings"
)

func (s *Server) prepareSettings(ctx context.Context, plan *stationsettings.Plan) (err error) {
	env, old := plan.Environment, plan.Active
	if env["PORT"] != old["PORT"] || env["BIND"] != old["BIND"] {
		plan.Phase("checking-web-listener")
		port := env["PORT"]
		if port == old["PORT"] {
			port = "0"
		}
		var lc net.ListenConfig
		l, e := lc.Listen(ctx, "tcp", net.JoinHostPort(env["BIND"], port))
		if e != nil {
			return &stationsettings.Failure{Status: 409, Message: "新监听地址不可用，当前服务保留"}
		}
		l.Close()
	}
	if env["HTTPS_CERT_MODE"] == "provided" || env["HTTPS_CERT_MODE"] == "auto" && env["HTTPS_CERT"] != "" {
		if _, e := tls.LoadX509KeyPair(env["HTTPS_CERT"], env["HTTPS_KEY"]); e != nil {
			return &stationsettings.Failure{Status: 400, Message: "无法加载 HTTPS 证书或私钥"}
		}
	}
	if plan.Collector || old["STATIC"] != env["STATIC"] {
		plan.Phase("checking-service-paths")
		if f, e := os.Stat(filepath.Join(env["STATIC"], "index.html")); e != nil || !f.Mode().IsRegular() {
			return &stationsettings.Failure{Status: 400, Message: "页面资源目录缺少 index.html"}
		}
		dirs := []string{env["BASE"]}
		if plan.Collector {
			dirs = append(dirs, filepath.Dir(env["SOCKET"]), filepath.Dir(env["HANDOFF"]))
		}
		for _, dir := range dirs {
			if !writableSettingsDir(dir) {
				return &stationsettings.Failure{Status: 400, Message: "新数据或通信目录不可写"}
			}
		}
	}
	if !plan.Collector {
		return nil
	}
	current, next := s.cfg.Backend, s.cfg.Backend
	if runtime.GOOS != "windows" && env["SOCKET"] != old["SOCKET"] {
		if _, e := os.Lstat(env["SOCKET"]); !os.IsNotExist(e) {
			return &stationsettings.Failure{Status: 409, Message: "新通信路径已被占用，当前服务保留"}
		}
		next, _ = Unix(env["SOCKET"])
	}
	plan.Phase("waiting-collector-ready")
	if !waitSettings(ctx, current, "", 5*time.Second) {
		return &stationsettings.Failure{Status: 503, Message: "采集器尚未就绪，请检查服务状态后重试"}
	}
	var held *LocalAgent
	if a := s.cfg.LocalAgent; a != nil && plan.ServicePathsChanged() {
		if env["BASE"] != old["BASE"] {
			lock, e := stationowner.Acquire(env["BASE"])
			if e != nil || lock.Close() != nil {
				return &stationsettings.Failure{Status: 409, Message: "新数据目录不可用或已被占用，当前服务保留"}
			}
		}
		if !a.hold(s) {
			if a.peer != nil {
				return &stationsettings.Failure{Status: 423, Message: "尚未确认设备助手和图形用例已空闲，请检查服务状态后重试", Blocker: "active-api"}
			}
			return &stationsettings.Failure{Status: 423, Message: "设备助手或图形用例仍在运行，请结束后再应用配置", Blocker: "active-api"}
		}
		held = a
		defer func() {
			if err != nil {
				a.release()
			}
		}()
	}
	plan.Phase("requesting-collector-restart")
	// The restart is submitted once. A lost reply is not safe to replay.
	request, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	body, _ := json.Marshal(object{"revision": plan.Revision})
	res, e := current.send(request, http.MethodPost, "/api/settings-activate", nil, ownerHeaders(), body)
	uncertain := &stationsettings.Failure{Status: 503, Message: "采集器连接中断，可能已开始应用；请先检查状态", Unknown: true}
	if e != nil {
		return uncertain
	}
	defer res.Body.Close()
	result, e := readObject(res.Body, 65536)
	if e != nil {
		return uncertain
	}
	if res.StatusCode >= 400 {
		f := &stationsettings.Failure{Status: res.StatusCode, Message: "采集器拒绝应用配置"}
		if res.StatusCode == 423 {
			f.Message = "存在任务或设备占用，请先处理"
			f.Blocker = str(result, "blocker")
			if taskID.MatchString(str(result, "blocking_task_id")) {
				f.TaskID = str(result, "blocking_task_id")
			}
		}
		return f
	}
	if res.StatusCode != 202 || result["ok"] != true || result["state"] != "restarting" {
		return uncertain
	}
	if !s.cfg.Settings.Combined {
		plan.Wait = func() error {
			if !waitSettings(context.Background(), next, plan.Revision, 30*time.Second) {
				if held != nil {
					held.release()
				}
				return &stationsettings.Failure{Status: 504, Message: "尚未核实采集器加载目标配置", Unknown: true}
			}
			return nil
		}
	}
	return nil
}

func writableSettingsDir(dir string) bool {
	if os.MkdirAll(dir, 0700) != nil {
		return false
	}
	f, e := os.CreateTemp(dir, ".settings-check-")
	if e != nil {
		return false
	}
	closeErr := f.Close()
	return os.Remove(f.Name()) == nil && closeErr == nil
}

func waitSettings(ctx context.Context, l *Link, revision string, timeout time.Duration) bool {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()
	for {
		health, code, e := l.query(ctx, "/api/settings-health", nil, ownerHeaders())
		if e == nil && code == 200 && health["restarting"] == false && (revision == "" || health["revision"] == revision) {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-ticker.C:
		}
	}
}
