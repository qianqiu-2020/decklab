// Package stationtray provides the Windows desktop entry point. It does not
// manage workers or hold station credentials.
package stationtray

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// The GUI entry point has the same default as the installed LAN shortcut.
// Only the supervisor resolves saved settings and the initial setup listener.
func arguments(args []string) ([]string, error) {
	fs := flag.NewFlagSet("decklab-tray", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	bind := fs.String("bind", "0.0.0.0", "")
	port := fs.String("port", "8898", "")
	background := fs.Bool("no-browser", false, "")
	err := fs.Parse(args)
	n, e := strconv.Atoi(*port)
	if err != nil || fs.NArg() != 0 || e != nil || n < 1 || n > 65535 || (*bind != "0.0.0.0" && *bind != "127.0.0.1") {
		return nil, errors.New("启动参数无效。请使用 --bind 127.0.0.1 或 0.0.0.0、--port 1-65535，或 --no-browser。")
	}
	out := []string{"station", "--tray", "--bind", *bind, "--port", strconv.Itoa(n)}
	if *background {
		out = append(out, "--no-browser")
	}
	return out, nil
}

func instance(root, base string) string {
	key := strings.ToLower(filepath.Clean(root) + "\x00" + filepath.Clean(base))
	hash := sha256.Sum256([]byte(key))
	return "DeckLab.Station." + hex.EncodeToString(hash[:16])
}

func regular(path string) bool {
	st, err := os.Lstat(path)
	return err == nil && st.Mode().IsRegular()
}

func iconPath(root string) string {
	f, err := os.Open(filepath.Join(root, "app-icon-name.txt"))
	if err != nil {
		return ""
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 128))
	name := strings.TrimSpace(string(raw))
	if err != nil || len(raw) == 128 || len(name) != len("app-icon-0123456789ab.ico") ||
		!strings.HasPrefix(name, "app-icon-") || !strings.HasSuffix(name, ".ico") {
		return ""
	}
	if _, err := hex.DecodeString(name[len("app-icon-") : len(name)-4]); err != nil {
		return ""
	}
	path := filepath.Join(root, name)
	if !regular(path) {
		return ""
	}
	return path
}

func statusText(state string) string {
	switch state {
	case "running":
		return "运行中"
	case "starting":
		return "正在启动"
	case "backend-restarting", "relocating":
		return "正在重启"
	case "web-exited":
		return "网页服务已退出"
	case "stopping":
		return "正在停止"
	case "stopped":
		return "已停止"
	case "stop-failed":
		return "停止未确认"
	default:
		return "状态暂不可用"
	}
}

func canStop(state string) bool {
	return state == "running" || state == "web-exited"
}
